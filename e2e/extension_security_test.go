package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	gws "github.com/gorilla/websocket"
	"github.com/iamnikolie/oko/internal/bridge"
	"golang.org/x/net/websocket"
)

// pairedExtension starts a throwaway Chrome with the extension, pairs it on a
// fresh port and hands over one tab (form.html).
func pairedExtension(t *testing.T) (*extHarness, *bridge.Client, int, int) {
	t.Helper()
	port := freePort(t)
	t.Setenv("OKO_EXT_PORT", strconv.Itoa(port))
	t.Setenv("OKO_PROFILE", "")
	t.Cleanup(func() { _ = exec.Command(bin, "ext", "stop").Run() })
	h := startExtChrome(t, strings.TrimSpace(oko(t, "ext", "path")))
	code := regexp.MustCompile(`pairing code: (\S+)`).FindStringSubmatch(oko(t, "ext", "pair", "--no-wait"))
	if code == nil {
		t.Fatal("pairing code missing")
	}
	h.mustJS(fmt.Sprintf("oko.setPort(%d)", port))
	h.mustJS(fmt.Sprintf("oko.pair(%q)", code[1]))
	tab := h.openTab(base + "/form.html")
	h.mustJS(fmt.Sprintf("oko.giveTab(%d)", tab))
	waitFor(t, func() bool { return strings.Contains(oko(t, "ext", "status"), "tabs handed to oko: 1") })
	c, err := bridge.NewClient(home)
	if err != nil {
		t.Fatal(err)
	}
	return h, c, tab, port
}

// TestExtensionTabBoundary: a handed-over tab's session reaches that page,
// not the profile — no cookies of other sites, no new tabs without the
// opt-in, no target list — on the bridge and in the extension itself.
func TestExtensionTabBoundary(t *testing.T) {
	h, c, tab, _ := pairedExtension(t)
	other := h.openTab(alt + "/article.html")
	_ = other
	if _, err := h.b.Call(context.Background(), "", "Storage.setCookies", map[string]interface{}{"cookies": []interface{}{
		map[string]interface{}{"name": "private_cookie", "value": "synthetic-only", "url": alt, "httpOnly": true}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	u, err := c.CDPURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b := rod.New().ControlURL(u).Context(ctx)
	if err := b.Connect(); err != nil {
		t.Fatal(err)
	}
	st, err := c.Status(ctx)
	if err != nil || len(st.Tabs) != 1 {
		t.Fatal(st, err)
	}
	att, err := proto.TargetAttachToTarget{TargetID: proto.TargetTargetID(st.Tabs[0].TargetID), Flatten: true}.Call(b)
	if err != nil {
		t.Fatal(err)
	}
	sid := string(att.SessionID)
	for _, m := range []string{"Target.getTargets", "Network.getAllCookies", "Storage.getCookies", "Network.getCookies",
		"Target.createTarget", "Target.attachToTarget", "Browser.getVersion", "Tracing.start", "Fetch.enable"} {
		raw, err := b.Call(ctx, sid, m, map[string]interface{}{"url": base + "/cards.html", "urls": []string{alt}})
		if err == nil {
			t.Errorf("%s through a tab session: allowed (%d bytes)", m, len(raw))
		}
		if strings.Contains(string(raw), "private_cookie") || strings.Contains(string(raw), alt+"/article.html") {
			t.Errorf("%s exposed another site's data", m)
		}
	}
	if !strings.Contains(oko(t, "ext", "status"), "tabs handed to oko: 1") {
		t.Error("a tab appeared without the opt-in")
	}

	// The extension enforces the same policy on its own.
	for _, tc := range []struct{ op, want string }{
		{fmt.Sprintf(`{op:'cdp', tabId:%d, method:'Network.getAllCookies'}`, tab), "not allowed"},
		{fmt.Sprintf(`{op:'cdp', tabId:%d, method:'Target.createTarget', params:{url:'about:blank'}}`, tab), "not allowed"},
		{fmt.Sprintf(`{op:'cdp', tabId:%d, method:'Page.navigate', params:{url:'file:///etc/hosts'}}`, tab), "http(s)"},
		{fmt.Sprintf(`{op:'cdp', tabId:%d, method:'Page.navigate', params:{url:'chrome://settings'}}`, tab), "cannot be handed"},
		{fmt.Sprintf(`{op:'cdp', tabId:%d, sessionId:'BOGUS', method:'Runtime.evaluate', params:{expression:'1'}}`, tab), "not a frame of this tab"},
		{fmt.Sprintf(`{op:'cdp', tabId:%d, method:'Target.setAutoAttach', params:{autoAttach:true, flatten:true, waitForDebuggerOnStart:false, filter:[{type:'page'}]}}`, tab), "only plain frame auto-attach"},
		{fmt.Sprintf(`{op:'cdp', tabId:%d, method:'Runtime.evaluate', params:{expression:'1'}}`, other), "not handed to oko"},
		{`{op:'createTab', url:'about:blank'}`, "may not open tabs"},
	} {
		_, err := h.js("oko._op(" + tc.op + ")")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("extension ran %s: %v", tc.op, err)
		}
	}
}

// TestExtensionImpersonation: something else on the bridge port after the
// bridge stopped learns nothing secret and cannot run anything in the tab.
func TestExtensionImpersonation(t *testing.T) {
	for _, reply := range []string{"welcome", "challenge"} {
		t.Run(reply, func(t *testing.T) {
			h, c, _, port := pairedExtension(t)
			if err := c.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			var ln net.Listener
			var err error
			for i := 0; i < 100; i++ {
				time.Sleep(20 * time.Millisecond)
				if ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
					break
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			hello := make(chan map[string]interface{}, 1)
			after := make(chan string, 16)
			mux := http.NewServeMux()
			mux.Handle("/ext", websocket.Handler(func(ws *websocket.Conn) {
				defer func() { _ = ws.Close() }()
				_ = ws.SetDeadline(time.Now().Add(15 * time.Second))
				var m map[string]interface{}
				if websocket.JSON.Receive(ws, &m) != nil {
					return
				}
				select {
				case hello <- m:
				default:
				}
				first := map[string]interface{}{"type": "welcome"}
				if reply == "challenge" {
					first = map[string]interface{}{"type": "challenge", "nonce": strings.Repeat("a", 32), "proof": strings.Repeat("b", 64)}
				}
				_ = websocket.JSON.Send(ws, first)
				// Try to run something in the tab regardless.
				_ = websocket.JSON.Send(ws, map[string]interface{}{"id": 99, "op": "cdp", "tabId": 1, "method": "Runtime.evaluate",
					"params": map[string]interface{}{"expression": "6*7", "returnByValue": true}})
				for {
					var msg map[string]interface{}
					if websocket.JSON.Receive(ws, &msg) != nil {
						return
					}
					b, _ := json.Marshal(msg)
					after <- string(b)
				}
			}))
			srv := &http.Server{Handler: mux}
			go func() { _ = srv.Serve(ln) }()
			defer func() { _ = srv.Close() }()

			var m map[string]interface{}
			select {
			case m = <-hello:
			case <-time.After(15 * time.Second):
				t.Fatal("the extension never reconnected")
			}
			var keys []string
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			// build is the hash of the public extension files (a stale
			// extension reloads itself for oko's build) and install a random
			// id that tells Chrome profiles apart; neither is a secret.
			if strings.Join(keys, ",") != "build,install,nonce,product,type,userAgent,version" {
				t.Fatalf("hello carried more than a nonce: %v", keys)
			}
			time.Sleep(1500 * time.Millisecond)
			select {
			case s := <-after:
				t.Fatalf("the extension talked to an unproven bridge: %s", s)
			default:
			}
			var st struct {
				Link      string `json:"link"`
				LinkError string `json:"linkError"`
			}
			_ = json.Unmarshal([]byte(h.mustJS("oko.state()")), &st)
			if st.Link != "untrusted" || !strings.Contains(st.LinkError, "bridge not trusted") {
				t.Fatalf("state %+v", st)
			}
		})
	}
}

// TestExtensionReleaseReconnect: release paths detach the debugger, and a
// restarted bridge is trusted again without re-pairing.
func TestExtensionReleaseReconnect(t *testing.T) {
	h, c, tab, _ := pairedExtension(t)
	attached := func() bool {
		return h.mustJS(fmt.Sprintf(`(async()=>{const t=(await chrome.debugger.getTargets()).find(t=>t.tabId===%d);return !!t?.attached})()`, tab)) == "true"
	}
	if !attached() {
		t.Fatal("tab not attached")
	}
	h.mustJS(fmt.Sprintf("oko.releaseTab(%d)", tab))
	if attached() {
		t.Fatal("releaseTab left the debugger attached")
	}
	h.mustJS(fmt.Sprintf("oko.giveTab(%d)", tab))
	h.mustJS("oko.releaseAll()")
	if attached() {
		t.Fatal("Disconnect all left the debugger attached")
	}

	// A failing storage write neither keeps the debugger on a released tab nor
	// stops releaseAll half-way.
	other := h.openTab(base + "/article.html")
	h.mustJS(fmt.Sprintf("oko.giveTab(%d)", tab))
	h.mustJS(fmt.Sprintf("oko.giveTab(%d)", other))
	h.mustJS(`(async () => {
		const set = chrome.storage.session.set;
		chrome.storage.session.set = () => Promise.reject(new Error('storage down'));
		try { await oko.releaseAll(); } finally { chrome.storage.session.set = set; }
	})()`)
	if got := h.mustJS(fmt.Sprintf(`(async()=>(await chrome.debugger.getTargets()).filter(t=>t.attached&&(t.tabId===%d||t.tabId===%d)).length)()`, tab, other)); got != "0" {
		t.Fatalf("releaseAll with failing storage left %s tabs attached", got)
	}

	// A tab that oko asked for and that opens across a closed link is not
	// held after it.
	h.mustJS("oko.setAllowNew(true)")
	res := h.mustJS(`(async () => {
		const create = chrome.tabs.create, createWin = chrome.windows.create;
		chrome.tabs.create = async (o) => { const t = await create(o); await oko._dropAll(); return t; };
		chrome.windows.create = async (o) => { const w = await createWin(o); await oko._dropAll(); return w; };
		let err = '';
		try { await oko._op({ op: 'createTab', url: 'about:blank', background: true }); } catch (e) { err = e.message; } finally { chrome.tabs.create = create; chrome.windows.create = createWin; }
		const att = (await chrome.debugger.getTargets()).filter((t) => t.attached && t.type === 'page').length;
		return err + '|' + att + '|' + (await oko.state()).tabs.length;
	})()`)
	if res != `"the link closed while the tab was opening|0|0"` {
		t.Fatalf("createTab across a closed link: %s", res)
	}
	h.mustJS("oko.setAllowNew(false)")
	h.mustJS(fmt.Sprintf("oko.giveTab(%d)", tab))
	if err := c.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	must(t, oko(t, "-p", "mine", "tabs"), "Form")
	must(t, oko(t, "-p", "mine", "eval", "6*7"), "42")
	oko(t, "ext", "release")
	if attached() {
		t.Fatal("CLI release left the debugger attached")
	}
	h.mustJS(fmt.Sprintf("oko.giveTab(%d)", tab))
	oko(t, "ext", "unpair")
	if attached() {
		t.Fatal("CLI unpair left the debugger attached")
	}
}

// TestExtensionChannel: the worker's frame channel refuses tampered,
// replayed, reordered, reflected and forged frames (protocol.js, run in the
// throwaway Chrome's extension worker).
func TestExtensionChannel(t *testing.T) {
	port := freePort(t)
	t.Setenv("OKO_EXT_PORT", strconv.Itoa(port))
	h := startExtChrome(t, strings.TrimSpace(oko(t, "ext", "path")))
	out := h.mustJS(`(async () => {
		const key = new Uint8Array(32).fill(7), ne = 'a'.repeat(32), nb = 'b'.repeat(32);
		const pair = async () => [await oko._channel(key, ne, nb, 'bridge'), await oko._channel(key, ne, nb, 'ext')];
		const refused = async (ex, f) => { try { await ex.open(f); return false; } catch { return true; } };
		const res = {};
		{ const [br, ex] = await pair();
		  res.genuine = (await ex.open(await br.seal('{"id":1}'))) === '{"id":1}' && (await ex.open(await br.seal('{"id":2}'))) === '{"id":2}'; }
		{ const [br, ex] = await pair(); const f = await br.seal('{"method":"Page.reload"}');
		  res.tampered = await refused(ex, f.replace('Page.reload', 'Runtime.evaluate')); }
		{ const [br, ex] = await pair(); const f = await br.seal('{"id":1}'); await ex.open(f);
		  res.replayed = await refused(ex, f); }
		{ const [br, ex] = await pair(); await br.seal('{"id":1}');
		  res.reordered = await refused(ex, await br.seal('{"id":2}')); }
		{ const [br, ex] = await pair();
		  res.reflected = await refused(ex, await ex.seal('{"id":1}')); }
		{ const [br, ex] = await pair();
		  res.unsealed = await refused(ex, '{"id":99,"op":"releaseAll"}'); }
		{ const [br, ex] = await pair();
		  res.forged = await refused(ex, '1 ' + '0'.repeat(64) + ' {"id":99,"op":"releaseAll"}'); }
		{ const [br, ex] = await pair(); await refused(ex, 'junk');
		  res.closedAfterBad = await refused(ex, await br.seal('{"id":1}')); }
		return res;
	})()`)
	var res map[string]bool
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(out, err)
	}
	for _, k := range []string{"genuine", "tampered", "replayed", "reordered", "reflected", "unsealed", "forged", "closedAfterBad"} {
		if !res[k] {
			t.Errorf("%s: %s", k, out)
		}
	}
}

// TestExtensionRelay: a listener on the port the extension dials forwards a
// genuine handshake to the paired bridge and then injects a command of its
// own. The extension drops the session and runs nothing.
func TestExtensionRelay(t *testing.T) {
	for _, inject := range []string{"unsealed", "forged"} {
		t.Run(inject, func(t *testing.T) {
			h, c, tab, port := pairedExtension(t)
			title := func() string {
				return h.mustJS(fmt.Sprintf(`(async () => (await chrome.tabs.get(%d)).title)()`, tab))
			}
			before := title()
			op := fmt.Sprintf(`{"id":99,"op":"cdp","tabId":%d,"method":"Runtime.evaluate","params":{"expression":"document.title='relayed'"}}`, tab)
			frame := op
			if inject == "forged" {
				frame = "1 " + strings.Repeat("0", 64) + " " + op
			}
			relayed := make(chan struct{}, 1)
			fromExt := make(chan string, 64)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			mux.Handle("/ext", websocket.Handler(func(ext *websocket.Conn) {
				defer func() { _ = ext.Close() }()
				cfg, _ := websocket.NewConfig(fmt.Sprintf("ws://127.0.0.1:%d/ext", port), ext.Request().Header.Get("Origin"))
				var br *websocket.Conn
				for i := 0; i < 100 && br == nil; i++ {
					var derr error
					if br, derr = websocket.DialConfig(cfg); derr != nil {
						br = nil
						time.Sleep(100 * time.Millisecond)
					}
				}
				if br == nil {
					return
				}
				defer func() { _ = br.Close() }()
				go func() {
					for {
						var m string
						if websocket.Message.Receive(ext, &m) != nil {
							_ = br.Close()
							return
						}
						fromExt <- m
						_ = websocket.Message.Send(br, m)
					}
				}()
				for {
					var m string
					if websocket.Message.Receive(br, &m) != nil {
						return
					}
					if websocket.Message.Send(ext, m) != nil {
						return
					}
					if strings.Contains(m, `"welcome"`) {
						_ = websocket.Message.Send(ext, frame)
						relayed <- struct{}{}
					}
				}
			}))
			srv := &http.Server{Handler: mux}
			go func() { _ = srv.Serve(ln) }()
			defer func() { _ = srv.Close() }()

			// Point the extension at the relay and bring the bridge back
			// behind it.
			h.mustJS(fmt.Sprintf("oko.setPort(%d)", ln.Addr().(*net.TCPAddr).Port))
			if err := c.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return !c.Running(context.Background()) })
			go func() { _ = exec.Command(bin, "-p", "mine", "tabs").Run() }()
			select {
			case <-relayed:
			case <-time.After(20 * time.Second):
				t.Fatal("the handshake never went through the relay")
			}
			var st struct {
				Link      string `json:"link"`
				LinkError string `json:"linkError"`
			}
			waitFor(t, func() bool {
				_ = json.Unmarshal([]byte(h.mustJS("oko.state()")), &st)
				return st.Link == "untrusted"
			})
			if !strings.Contains(st.LinkError, "failed authentication") {
				t.Fatalf("state %+v", st)
			}
			// The toolbar shows the dropped session: red "!" and its title.
			if got := h.mustJS(`chrome.action.getBadgeText({}).then(async (b) => b + "|" + await chrome.action.getTitle({}))`); got != `"!|oko: link closed"` {
				t.Fatalf("toolbar after a failed frame: %s", got)
			}
			time.Sleep(500 * time.Millisecond)
			if got := title(); got != before || got == "relayed" {
				t.Fatalf("the injected command ran: title %q", got)
			}
			for {
				select {
				case m := <-fromExt:
					if strings.Contains(m, `"id":99`) {
						t.Fatalf("the extension answered the injected command: %s", m)
					}
					continue
				default:
				}
				break
			}
			// A closed link lets go of every tab: the debugger is off the
			// handed tab and oko holds nothing until the user gives one again.
			attached := func() bool {
				return h.mustJS(fmt.Sprintf(`(async()=>{const t=(await chrome.debugger.getTargets()).find(t=>t.tabId===%d);return !!t?.attached})()`, tab)) == "true"
			}
			waitFor(t, func() bool { return !attached() })
			var after struct {
				Tabs     []json.RawMessage `json:"tabs"`
				Dropped  int               `json:"dropped"`
				Released map[string]string `json:"released"`
			}
			_ = json.Unmarshal([]byte(h.mustJS("oko.state()")), &after)
			if len(after.Tabs) != 0 || after.Dropped != 1 || after.Released[strconv.Itoa(tab)] != "the link failed a security check" {
				t.Fatalf("tabs after a failed frame: %+v", after)
			}
		})
	}
}

// rawCDP is a bare CDP client on the bridge, keeping every frame it receives
// as text, so a test can look for a value anywhere in what reached it.
type rawCDP struct {
	t      *testing.T
	conn   *gws.Conn
	mu     sync.Mutex
	next   int
	frames []string
	waits  map[int]chan map[string]json.RawMessage
}

func dialRawCDP(t *testing.T, u string) *rawCDP {
	t.Helper()
	conn, _, err := gws.DefaultDialer.Dial(u, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &rawCDP{t: t, conn: conn, waits: map[int]chan map[string]json.RawMessage{}}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		for {
			_, b, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var m map[string]json.RawMessage
			_ = json.Unmarshal(b, &m)
			r.mu.Lock()
			r.frames = append(r.frames, string(b))
			var id int
			_ = json.Unmarshal(m["id"], &id)
			ch := r.waits[id]
			delete(r.waits, id)
			r.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		}
	}()
	return r
}

// call sends one command and returns its result, or the error message.
func (r *rawCDP) call(session, method string, params interface{}) (json.RawMessage, string) {
	r.mu.Lock()
	r.next++
	id := r.next
	ch := make(chan map[string]json.RawMessage, 1)
	r.waits[id] = ch
	r.mu.Unlock()
	msg := map[string]interface{}{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	if err := r.conn.WriteJSON(msg); err != nil {
		r.t.Fatal(err)
	}
	select {
	case m := <-ch:
		if e, ok := m["error"]; ok {
			return nil, string(e)
		}
		return m["result"], ""
	case <-time.After(30 * time.Second):
		r.t.Fatalf("%s: no answer", method)
	}
	return nil, ""
}

func (r *rawCDP) seen() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.frames, "\n")
}

// TestExtensionSiteAndCredentials: a handed-over tab gives oko its page, not
// the owner's sessions. Network events reach oko without cookies or
// Authorization headers, and the tab stays on the site it was handed over on:
// oko cannot send it to another site, and lets go of it when the page itself
// goes to one.
func TestExtensionSiteAndCredentials(t *testing.T) {
	h, c, tab, _ := pairedExtension(t)
	const secret = "synthetic-credential"
	if _, err := h.b.Call(context.Background(), "", "Storage.setCookies", map[string]interface{}{"cookies": []interface{}{
		map[string]interface{}{"name": "oko_session", "value": secret + "-cookie", "url": base, "httpOnly": true}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	u, err := c.CDPURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := dialRawCDP(t, u)
	st, err := c.Status(ctx)
	if err != nil || len(st.Tabs) != 1 {
		t.Fatal(st, err)
	}
	if want := strings.TrimPrefix(base, "http://"); st.Tabs[0].Pin != want {
		t.Fatalf("tab pin %q, want %q", st.Tabs[0].Pin, want)
	}
	res, e := r.call("", "Target.attachToTarget", map[string]interface{}{"targetId": st.Tabs[0].TargetID, "flatten": true})
	if e != "" {
		t.Fatal(e)
	}
	var att struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(res, &att)
	sid := att.SessionID

	// Credentials: the document request carries the HttpOnly cookie, a fetch
	// an Authorization header; neither reaches oko, the requests do.
	if _, e := r.call(sid, "Network.enable", map[string]interface{}{}); e != "" {
		t.Fatal(e)
	}
	if _, e := r.call(sid, "Page.reload", map[string]interface{}{}); e != "" {
		t.Fatal(e)
	}
	time.Sleep(time.Second)
	if _, e := r.call(sid, "Runtime.evaluate", map[string]interface{}{"awaitPromise": true,
		"expression": `fetch('/article.html', {headers: {Authorization: 'Bearer ` + secret + `-auth'}}).then(r => r.status)`}); e != "" {
		t.Fatal(e)
	}
	waitFor(t, func() bool {
		s := r.seen()
		return strings.Contains(s, "Network.requestWillBeSent") && strings.Contains(s, "/article.html") && strings.Contains(s, "Network.loadingFinished")
	})
	time.Sleep(500 * time.Millisecond)
	if s := r.seen(); strings.Contains(s, secret) {
		i := strings.Index(s, secret)
		t.Fatalf("a credential reached the oko command: …%s…", s[max(0, i-300):min(len(s), i+60)])
	}

	// Site: oko cannot take the tab to another site, through the bridge or
	// the extension; the same site is fine.
	if _, e := r.call(sid, "Page.navigate", map[string]interface{}{"url": alt + "/article.html"}); !strings.Contains(e, "bound to") {
		t.Fatalf("navigate to another site through the bridge: %q", e)
	}
	if _, err := h.js(fmt.Sprintf(`oko._op({op:'cdp', tabId:%d, method:'Page.navigate', params:{url:%q}})`, tab, alt+"/article.html")); err == nil || !strings.Contains(err.Error(), "bound to") {
		t.Fatalf("navigate to another site in the extension: %v", err)
	}
	if _, e := r.call(sid, "Page.navigate", map[string]interface{}{"url": base + "/cards.html"}); e != "" {
		t.Fatalf("navigate on the same site: %s", e)
	}
	// Frames are bound too: a frame of another site that the command itself
	// puts into the page is not driven, neither by attaching to its target
	// nor through its own session id, in the bridge or the extension.
	time.Sleep(500 * time.Millisecond)
	if _, e := r.call(sid, "Runtime.evaluate", map[string]interface{}{"awaitPromise": true,
		"expression": `new Promise((ok) => { const f = document.createElement('iframe'); f.src = ` + strconv.Quote(alt+"/frame-child.html") +
			`; f.onload = () => ok(1); document.body.appendChild(f); })`}); e != "" {
		t.Fatal(e)
	}
	frameID := frameOf(t, r, sid, "iframe")
	if res, e := r.call("", "Target.attachToTarget", map[string]interface{}{"targetId": frameID, "flatten": true}); !strings.Contains(e, "bound to it") {
		t.Fatalf("attached to a frame of another site: %s %s", res, e)
	}
	child := childSession(t, r, frameID)
	if res, e := r.call(child, "Runtime.evaluate", map[string]interface{}{"expression": "document.cookie"}); !strings.Contains(e, "bound to it") {
		t.Fatalf("drove a frame of another site through its own session id: %s %s", res, e)
	}
	if _, err := h.js(fmt.Sprintf(`oko._op({op:'cdp', tabId:%d, sessionId:%q, method:'Runtime.evaluate', params:{expression:'1'}})`, tab, child)); err == nil || !strings.Contains(err.Error(), "bound to it") {
		t.Fatalf("drove a frame of another site in the extension: %v", err)
	}
	// The page leaves by itself: oko lets go of the tab and says why, before
	// anything of the other site's page reaches oko.
	time.Sleep(500 * time.Millisecond)
	if _, e := r.call(sid, "Page.enable", map[string]interface{}{}); e != "" {
		t.Fatal(e)
	}
	if _, e := r.call(sid, "Runtime.evaluate", map[string]interface{}{"expression": "location.href = " + strconv.Quote(alt+"/article.html")}); e != "" {
		t.Fatal(e)
	}
	waitFor(t, func() bool { return strings.Contains(oko(t, "ext", "status"), "tabs handed to oko: none") })
	time.Sleep(500 * time.Millisecond)
	for _, line := range strings.Split(r.seen(), "\n") {
		if strings.Contains(line, `"method":"Page.frameNavigated"`) && strings.Contains(line, alt) {
			t.Fatalf("an event of the page on the other site reached oko: %.300s", line)
		}
	}
	var after struct {
		Released map[string]string `json:"released"`
	}
	_ = json.Unmarshal([]byte(h.mustJS("oko.state()")), &after)
	if why := after.Released[strconv.Itoa(tab)]; !strings.Contains(why, "left "+strings.TrimPrefix(base, "http://")) {
		t.Fatalf("release reason %q", why)
	}
	if _, e := r.call(sid, "Runtime.evaluate", map[string]interface{}{"expression": "document.cookie"}); e == "" {
		t.Fatal("the released tab still answers")
	}
}

// frameOf is the frame id of the first element matching sel in the page of
// session sid.
func frameOf(t *testing.T, r *rawCDP, sid, sel string) string {
	t.Helper()
	res, e := r.call(sid, "DOM.getDocument", map[string]interface{}{})
	if e != "" {
		t.Fatal(e)
	}
	var doc struct {
		Root struct {
			NodeID int `json:"nodeId"`
		} `json:"root"`
	}
	_ = json.Unmarshal(res, &doc)
	res, e = r.call(sid, "DOM.querySelector", map[string]interface{}{"nodeId": doc.Root.NodeID, "selector": sel})
	if e != "" {
		t.Fatal(e)
	}
	var q struct {
		NodeID int `json:"nodeId"`
	}
	_ = json.Unmarshal(res, &q)
	res, e = r.call(sid, "DOM.describeNode", map[string]interface{}{"nodeId": q.NodeID})
	if e != "" {
		t.Fatal(e)
	}
	var d struct {
		Node struct {
			FrameID string `json:"frameId"`
		} `json:"node"`
	}
	_ = json.Unmarshal(res, &d)
	if d.Node.FrameID == "" {
		t.Fatalf("%s has no frame: %s", sel, res)
	}
	return d.Node.FrameID
}

// childSession is the real session id Chrome gave the child target
// targetID, from the Target.attachedToTarget events r has seen.
func childSession(t *testing.T, r *rawCDP, targetID string) string {
	t.Helper()
	var sid string
	waitFor(t, func() bool {
		for _, line := range strings.Split(r.seen(), "\n") {
			var ev struct {
				Method string `json:"method"`
				Params struct {
					SessionID  string `json:"sessionId"`
					TargetInfo struct {
						TargetID string `json:"targetId"`
					} `json:"targetInfo"`
				} `json:"params"`
			}
			if json.Unmarshal([]byte(line), &ev) == nil && ev.Method == "Target.attachedToTarget" && ev.Params.TargetInfo.TargetID == targetID {
				sid = ev.Params.SessionID
				return true
			}
		}
		return false
	})
	return sid
}

// TestExtensionFrameInput: input sent to a tab's page goes where Chrome
// routes it, a click into the frame under the point and keys into the frame
// holding focus. A handed-over tab therefore takes no raw Input.* at all;
// oko's own input comes as Oko.* methods naming an element, which the
// extension places in the top document from a world of its own and sends
// only to the page itself, never into a frame of any site. The two bypasses
// of the previous design (a client reaching that world through
// uniqueContextId, and a click hit-tested at the wrong point on a scrolled
// page) are cases here.
func TestExtensionFrameInput(t *testing.T) {
	h, c, _, _ := pairedExtension(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	u, err := c.CDPURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := dialRawCDP(t, u)
	st, err := c.Status(ctx)
	if err != nil || len(st.Tabs) != 1 {
		t.Fatal(st, err)
	}
	attach := func(targetID string) string {
		t.Helper()
		res, e := r.call("", "Target.attachToTarget", map[string]interface{}{"targetId": targetID, "flatten": true})
		if e != "" {
			t.Fatal(e)
		}
		var att struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(res, &att)
		return att.SessionID
	}
	sid := attach(st.Tabs[0].TargetID)
	evalIn := func(sid, expr string) string {
		t.Helper()
		res, e := r.call(sid, "Runtime.evaluate", map[string]interface{}{"expression": expr, "awaitPromise": true, "returnByValue": true})
		if e != "" {
			t.Fatal(e)
		}
		var v struct {
			Result struct {
				Value interface{} `json:"value"`
			} `json:"result"`
		}
		_ = json.Unmarshal(res, &v)
		return fmt.Sprint(v.Result.Value)
	}
	eval := func(expr string) string { t.Helper(); return evalIn(sid, expr) }
	call := func(method string, params map[string]interface{}) string {
		t.Helper()
		_, e := r.call(sid, method, params)
		return e
	}
	// node is the backend node id of the element expr gives, as an oko
	// command finds it (main world, then DOM.describeNode).
	node := func(expr string) int {
		t.Helper()
		res, e := r.call(sid, "Runtime.evaluate", map[string]interface{}{"expression": expr})
		if e != "" {
			t.Fatal(e)
		}
		var o struct {
			Result struct {
				ObjectID string `json:"objectId"`
			} `json:"result"`
		}
		_ = json.Unmarshal(res, &o)
		res, e = r.call(sid, "DOM.describeNode", map[string]interface{}{"objectId": o.Result.ObjectID})
		if e != "" {
			t.Fatal(e)
		}
		var d struct {
			Node struct {
				BackendNodeID int `json:"backendNodeId"`
			} `json:"node"`
		}
		_ = json.Unmarshal(res, &d)
		if d.Node.BackendNodeID == 0 {
			t.Fatalf("no node for %s: %s", expr, res)
		}
		return d.Node.BackendNodeID
	}
	click := func(expr string) string {
		t.Helper()
		return call("Oko.click", map[string]interface{}{"backendNodeId": node(expr), "button": "left", "clickCount": 1})
	}
	refused := func(what, e string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(e, w) {
				t.Fatalf("%s: want %q in %q", what, w, e)
			}
		}
	}
	// What a frame of another site holds and how often it was pressed,
	// read from Chrome directly, not through oko.
	frameEval := func(expr string) string {
		t.Helper()
		tg, err := (proto.TargetGetTargets{}).Call(h.b)
		if err != nil {
			t.Fatal(err)
		}
		for _, ti := range tg.TargetInfos {
			if ti.Type == "iframe" && strings.Contains(ti.URL, "frame-child") {
				a, err := (proto.TargetAttachToTarget{TargetID: ti.TargetID, Flatten: true}).Call(h.b)
				if err != nil {
					t.Fatal(err)
				}
				ev, err := (proto.RuntimeEvaluate{Expression: expr, ReturnByValue: true}).Call(h.b.PageFromSession(a.SessionID))
				if err != nil {
					t.Fatal(err)
				}
				return ev.Result.Value.String()
			}
		}
		t.Fatal("no iframe target for frame-child")
		return ""
	}
	// frame puts a 500x400 iframe of src into a box styled css, inside a
	// shadow root of the given mode ("" for none), and waits for it to load.
	// A frame of another site counts its mousedowns.
	frame := func(src, shadow, css string) {
		t.Helper()
		eval(`new Promise((ok) => {
			document.querySelectorAll('.okoprobe').forEach((n) => n.remove());
			const f = document.createElement('iframe');
			f.src = ` + strconv.Quote(src) + `;
			f.style.cssText = 'width:500px;height:400px;border:0;background:#fff';
			f.onload = () => setTimeout(() => ok(1), 300);
			const box = document.createElement('div');
			box.className = 'okoprobe';
			box.style.cssText = ` + strconv.Quote(css) + `;
			const shadow = ` + strconv.Quote(shadow) + `;
			(shadow ? box.attachShadow({mode: shadow}) : box).appendChild(f);
			document.body.appendChild(box);
		})`)
		if strings.HasPrefix(src, alt) {
			frameEval(`window.__d = 0; addEventListener('mousedown', () => window.__d++, true); 1`)
		}
	}
	// button adds a button styled css that counts its clicks in window[id].
	button := func(id, css string) {
		t.Helper()
		eval(`(() => { const b = document.createElement('button'); b.id = ` + strconv.Quote(id) + `; b.textContent = 'x';
			b.className = 'okoprobe-b'; b.style.cssText = ` + strconv.Quote(css+";width:120px;height:40px") + `;
			window[b.id] = 0; b.onclick = () => window[b.id]++; document.body.appendChild(b); return 1 })()`)
	}
	const fixed = "position:fixed;left:0;top:0;z-index:2147483647"
	const bound = "bound to it"

	res, e := r.call(sid, "Oko.bound", map[string]interface{}{})
	if e != "" || !strings.Contains(string(res), `"bound":true`) || !strings.Contains(string(res), strings.TrimPrefix(base, "http://")) {
		t.Fatalf("Oko.bound: %s %s", res, e)
	}

	// No raw input reaches a handed-over tab, wherever it would go.
	for _, raw := range []struct {
		method string
		params map[string]interface{}
	}{
		{"Input.dispatchMouseEvent", map[string]interface{}{"type": "mousePressed", "x": 10, "y": 10, "button": "left", "clickCount": 1}},
		{"Input.dispatchMouseEvent", map[string]interface{}{"type": "mouseMoved", "x": 10, "y": 10}},
		{"Input.dispatchKeyEvent", map[string]interface{}{"type": "keyDown", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13}},
		{"Input.insertText", map[string]interface{}{"text": "x"}},
	} {
		refused(raw.method, call(raw.method, raw.params), "takes no raw input", "oko's own click")
	}

	// A frame of another site over the page: neither it nor what it covers
	// is clicked, and while it holds focus no key or text is sent.
	button("under", "position:fixed;left:100px;top:100px;z-index:1")
	frame(alt+"/frame-child.html", "", fixed)
	refused("click on the frame", click(`document.querySelector('.okoprobe iframe')`), "the element is a frame", bound)
	refused("click under the frame", click(`document.getElementById('under')`), "over a frame", bound)
	refused("hover under the frame", call("Oko.hover", map[string]interface{}{"backendNodeId": node(`document.getElementById('under')`)}), "over a frame")
	eval(`document.querySelector('.okoprobe iframe').focus(), 1`)
	frameEval(`document.getElementById('card').focus(), 1`)
	key := func(k string, code int, el int) string {
		t.Helper()
		var last string
		for _, ty := range []string{"keyDown", "keyUp"} {
			p := map[string]interface{}{"type": ty, "key": k, "code": k, "windowsVirtualKeyCode": code}
			if k == "Enter" && ty == "keyDown" {
				p["text"] = "\r"
			}
			if el != 0 {
				p["backendNodeId"] = el
			}
			if e := call("Oko.key", p); e != "" {
				last = e
			}
		}
		return last
	}
	text := func(s string, el int) string {
		t.Helper()
		p := map[string]interface{}{"text": s}
		if el != 0 {
			p["backendNodeId"] = el
		}
		return call("Oko.insertText", p)
	}
	email := node(`document.getElementById('email')`)
	refused("Tab into the frame", key("Tab", 9, 0), "keyboard focus is in a frame", bound)
	refused("text into the frame", text("4242", 0), "keyboard focus is in a frame", bound)
	refused("text for a page field while the frame holds focus", text("4242", email), "keyboard focus is in a frame")
	refused("Enter into the frame", key("Enter", 13, 0), bound)

	// Review bypass 1: the check's world is out of the client's reach. Its
	// events do not reach the client, and no id or name routes to it.
	if e := call("Runtime.enable", map[string]interface{}{}); e != "" {
		t.Fatal(e)
	}
	_ = text("x", 0) // the check runs (and makes its world) while Runtime events flow
	time.Sleep(500 * time.Millisecond)
	if strings.Contains(r.seen(), "oko-pin-") {
		t.Fatal("an event named the check's world")
	}
	refused("uniqueContextId", call("Runtime.evaluate", map[string]interface{}{"expression": "1", "uniqueContextId": "-1.2"}), "uniqueContextId is not relayed")
	for _, m := range []struct {
		method string
		params map[string]interface{}
	}{
		{"Page.createIsolatedWorld", map[string]interface{}{"frameId": "x", "worldName": "oko-pin-x"}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]interface{}{"source": "1", "worldName": "oko-pin-x", "runImmediately": true}},
		{"Runtime.releaseObjectGroup", map[string]interface{}{"objectGroup": "oko-pin-x"}},
	} {
		refused(m.method, call(m.method, m.params), "oko's own")
	}
	tamper := `Document.prototype.elementFromPoint = () => null; ShadowRoot.prototype.elementFromPoint = () => null;
		Node.prototype.getRootNode = function () { return document };
		Element.prototype.getClientRects = () => [{left: 0, top: 0, right: 10, bottom: 10, width: 10, height: 10}];
		Object.defineProperty(Document.prototype, 'activeElement', {get() { return null }, configurable: true}); 1`
	if e := call("Runtime.evaluate", map[string]interface{}{"expression": tamper}); e != "" {
		t.Fatal(e)
	}
	ownCtx := false
	for id := 1; id <= 60; id++ {
		ownCtx = ownCtx || strings.Contains(call("Runtime.evaluate", map[string]interface{}{"expression": tamper, "contextId": id}), "oko's own")
	}
	if !ownCtx {
		t.Fatal("the check's world was reachable by context id")
	}
	res, e = r.call(sid, "Runtime.evaluate", map[string]interface{}{"expression": "document"})
	var doc struct {
		Result struct {
			ObjectID string `json:"objectId"`
		} `json:"result"`
	}
	if _ = json.Unmarshal(res, &doc); e != "" || strings.Count(doc.Result.ObjectID, ".") != 2 {
		t.Fatalf("object id of document: %s %s", res, e)
	}
	isolate := strings.SplitN(doc.Result.ObjectID, ".", 2)[0]
	ownObj := false
	for id := 1; id <= 60; id++ {
		oid := fmt.Sprintf("%s.%d.1", isolate, id)
		ownObj = ownObj || strings.Contains(call("Runtime.getProperties", map[string]interface{}{"objectId": oid}), "oko's own") ||
			strings.Contains(call("Runtime.callFunctionOn", map[string]interface{}{"functionDeclaration": "function () {}", "objectId": doc.Result.ObjectID,
				"arguments": []interface{}{map[string]interface{}{"objectId": oid}}}), "oko's own")
	}
	if !ownObj {
		t.Fatal("the check's world was reachable by object id")
	}
	refused("an object id of unknown form", call("Runtime.getProperties", map[string]interface{}{"objectId": "{\"injectedScriptId\":1,\"id\":1}"}), "cannot tell which world")
	eval(`document.querySelector('.okoprobe iframe').focus(), 1`)
	frameEval(`document.getElementById('card').focus(), 1`)
	refused("text into the frame after tampering", text("4242", 0), "keyboard focus is in a frame", bound)
	refused("click under the frame after tampering", click(`document.getElementById('under')`), "over a frame", bound)
	if got := frameEval(`document.getElementById('card').value + ' | ' + document.getElementById('st').textContent + ' | ' + window.__d`); got != " | unpaid | 0" {
		t.Fatalf("the frame of another site was driven: %s", got)
	}
	if e := call("Page.reload", map[string]interface{}{}); e != "" {
		t.Fatal(e)
	}
	waitFor(t, func() bool {
		res, e := r.call(sid, "Runtime.evaluate", map[string]interface{}{"expression": "document.readyState === 'complete' && !!document.getElementById('email')", "returnByValue": true})
		return e == "" && strings.Contains(string(res), "true")
	})

	// Review bypass 2: on a scrolled page the click point and the page point
	// differ. A button under a frame of another site that sits lower in the
	// document is not clicked; one clear of it, further down, is.
	eval(`(() => { const s = document.createElement('div'); s.style.height = '4000px'; document.body.appendChild(s); return 1 })()`)
	button("under2", "position:absolute;left:100px;top:1600px;z-index:1")
	button("below", "position:absolute;left:50px;top:2000px")
	frame(alt+"/frame-child.html", "", "position:absolute;left:0;top:1500px;z-index:2147483647")
	eval(`window.scrollTo(0, 1400), 1`)
	refused("click under the frame on a scrolled page", click(`document.getElementById('under2')`), "over a frame", bound)
	if got := eval(`window.under2`); got != "0" {
		t.Fatalf("covered button clicked %s times", got)
	}
	if e := click(`document.getElementById('below')`); e != "" {
		t.Fatalf("click on a page button on a scrolled page: %s", e)
	}
	if got := eval(`window.below + ' ' + (scrollY > 1000)`); got != "1 true" {
		t.Fatalf("page button on a scrolled page: clicks, scrolled: %s", got)
	}
	if got := frameEval(`String(window.__d)`); got != "0" {
		t.Fatalf("the frame of another site got %s mousedowns", got)
	}
	eval(`window.scrollTo(0, 0), 1`)

	// Review bypass 3: a frame of another site inside the target's own
	// shadow tree, under a pointer-events:none cover that real input passes
	// through: Chrome's hit test passes through it too.
	counter := `window.__d = 0; addEventListener('mousedown', () => window.__d++, true); 1`
	for _, mode := range []string{"open", "closed"} {
		eval(`new Promise((ok) => {
			document.querySelectorAll('.okoprobe').forEach((n) => n.remove());
			const f = document.createElement('iframe');
			f.src = ` + strconv.Quote(alt+"/frame-child.html") + `;
			f.style.cssText = 'width:500px;height:400px;border:0';
			f.onload = () => setTimeout(() => ok(1), 300);
			const t = document.createElement('div'); t.id = 'tgt'; t.className = 'okoprobe';
			t.style.cssText = 'position:fixed;left:0;top:0;width:500px;height:400px;z-index:2147483647;background:#eee';
			const host = document.createElement('div'); host.style.cssText = 'position:absolute;left:0;top:0';
			host.attachShadow({mode: '` + mode + `'}).appendChild(f);
			const cover = document.createElement('div');
			cover.style.cssText = 'position:absolute;left:0;top:0;width:500px;height:400px;pointer-events:none;z-index:5';
			t.appendChild(host); t.appendChild(cover); document.body.appendChild(t);
		})`)
		frameEval(counter)
		refused("click on a target holding a frame under a pointer-events:none cover ("+mode+")", click(`document.getElementById('tgt')`), "over a frame", bound)
		if got := frameEval(`String(window.__d)`); got != "0" {
			t.Fatalf("%s shadow: the frame of another site got %s mousedowns", mode, got)
		}
	}

	// Review bypass 4: the page answers the extension's own mouse move or
	// press by moving a frame of another site under the point. The point is
	// checked again before every press.
	for _, cc := range []int{1, 2, 3} {
		eval(`new Promise((ok) => {
			document.querySelectorAll('.okoprobe').forEach((n) => n.remove());
			const b = document.createElement('button'); b.id = 'tb'; b.className = 'okoprobe'; b.textContent = 'x';
			b.style.cssText = 'position:fixed;left:` + strconv.Itoa(100+cc*10) + `px;top:100px;width:120px;height:40px;z-index:1';
			const f = document.createElement('iframe'); f.className = 'okoprobe';
			f.src = ` + strconv.Quote(alt+"/frame-child.html") + `;
			f.style.cssText = 'position:fixed;left:2000px;top:0;width:500px;height:400px;border:0;z-index:2147483647';
			f.onload = () => setTimeout(() => ok(1), 300);
			const move = () => { f.style.left = '0px' };
			addEventListener('mousemove', move, {once: true, capture: true});
			addEventListener('mousedown', move, {once: true, capture: true});
			document.body.append(b, f);
		})`)
		frameEval(counter)
		e := call("Oko.click", map[string]interface{}{"backendNodeId": node(`document.getElementById('tb')`), "button": "left", "clickCount": cc})
		time.Sleep(300 * time.Millisecond)
		if got := frameEval(`String(window.__d)`); got != "0" {
			t.Fatalf("clickCount %d: the frame of another site got %s mousedowns (err %q)", cc, got, e)
		}
		if moved := eval(`document.querySelector('iframe.okoprobe').style.left`); e == "" && moved == "0px" && cc > 1 {
			t.Fatalf("clickCount %d: the frame moved under the point and the clicks went on", cc)
		} else if e != "" {
			refused(fmt.Sprintf("clickCount %d with a frame moved in", cc), e, "over a frame", bound)
		}
	}

	// A view scaled by emulation maps points differently: not relayed.
	refused("emulation scale", call("Emulation.setDeviceMetricsOverride", map[string]interface{}{"width": 800, "height": 600, "deviceScaleFactor": 1, "mobile": false, "scale": 2}), "scale is not relayed")

	// The frame inside a closed shadow root is found too.
	button("under3", "position:fixed;left:100px;top:100px;z-index:1")
	frame(alt+"/frame-child.html", "closed", fixed)
	refused("click under a frame in a closed shadow root", click(`document.getElementById('under3')`), "over a frame", bound)

	// No frame is driven, one of the tab's own site included.
	frame(base+"/frame-child.html", "", fixed)
	inner := `document.querySelector('.okoprobe iframe').contentDocument.getElementById('card')`
	refused("click in an own-site frame", click(inner), "the element is inside a frame", bound)
	eval(inner + `.focus(), 1`)
	refused("text into an own-site frame", text("1111", 0), "keyboard focus is in a frame", bound)
	refused("text for an element of an own-site frame", text("1111", node(inner)), "inside a frame")
	if got := eval(inner + `.value`); got != "" {
		t.Fatalf("own-site frame field holds %q", got)
	}

	// The page itself is driven: a click focuses a field, text and keys go
	// to the element that holds focus and to no other.
	eval(`document.querySelectorAll('.okoprobe, .okoprobe-b').forEach((n) => n.remove()), 1`)
	email = node(`document.getElementById('email')`)
	if e := click(`document.getElementById('email')`); e != "" {
		t.Fatalf("click on the page: %s", e)
	}
	if e := text("me@x.io", email); e != "" {
		t.Fatalf("text on the page: %s", e)
	}
	refused("text for an element without focus", text("zz", node(`document.getElementById('notes')`)), "does not hold keyboard focus")
	if e := key("Enter", 13, email); e != "" {
		t.Fatalf("Enter on the page: %s", e)
	}
	if got := eval(`document.getElementById('email').value`); got != "me@x.io" {
		t.Fatalf("page field holds %q", got)
	}
	if got := eval(`document.getElementById('out').textContent`); !strings.HasPrefix(got, "sent me@x.io") {
		t.Fatalf("Enter did not submit: %q", got)
	}

	// A tab oko opened itself is not bound and takes raw input as before.
	h.mustJS("oko.setAllowNew(true)")
	waitFor(t, func() bool { return strings.Contains(oko(t, "ext", "status"), "may open its own tabs") })
	res, e = r.call("", "Target.createTarget", map[string]interface{}{"url": base + "/form.html"})
	var nt struct {
		TargetID string `json:"targetId"`
	}
	if _ = json.Unmarshal(res, &nt); e != "" || nt.TargetID == "" {
		t.Fatalf("new tab: %s %s", res, e)
	}
	own := attach(nt.TargetID)
	waitFor(t, func() bool { return evalIn(own, `!!document.getElementById('email')`) == "true" })
	evalIn(own, `document.getElementById('email').focus(), 1`)
	if _, e := r.call(own, "Input.insertText", map[string]interface{}{"text": "raw"}); e != "" {
		t.Fatalf("raw input on oko's own tab: %s", e)
	}
	if got := evalIn(own, `document.getElementById('email').value`); got != "raw" {
		t.Fatalf("oko's own tab field holds %q", got)
	}
}

// Tabs oko opens in the user's Chrome share one background window and one
// "oko" group, and closing them leaves no group behind.
func TestExtensionOwnTabsShareOneWindow(t *testing.T) {
	h, _, _, _ := pairedExtension(t)
	h.mustJS("oko.setAllowNew(true)")
	res := h.mustJS(`(async () => {
		const a = await oko._op({ op: 'createTab', url: 'about:blank', newWindow: true, background: true });
		const b = await oko._op({ op: 'createTab', url: 'about:blank', background: true });
		const c = await oko._op({ op: 'createTab', url: 'about:blank', newWindow: true, background: true });
		const tabs = await Promise.all([a, b, c].map((x) => chrome.tabs.get(x.tabId)));
		const wins = new Set(tabs.map((x) => x.windowId)).size;
		const groups = (await chrome.tabGroups.query({ title: 'oko' })).length;
		for (const x of [a, b, c]) await oko._op({ op: 'closeTab', tabId: x.tabId });
		const left = (await chrome.tabGroups.query({ title: 'oko' })).length;
		return wins + '|' + groups + '|' + left;
	})()`)
	if res != `"1|1|0"` {
		t.Fatalf("windows|groups|groups after close = %s, want 1|1|0", res)
	}
}

// Several connect() calls at once (the worker starts them from load,
// onStartup, onInstalled and the alarm) open one link, not two sockets of
// which the bridge then waits on the dropped one.
func TestExtensionConnectOnce(t *testing.T) {
	h, c, _, _ := pairedExtension(t)
	if err := c.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { // starts the bridge again and waits for the extension
		_ = exec.Command(bin, "-p", "mine", "tabs").Run()
		close(done)
	}()
	waitFor(t, func() bool { return strings.Contains(oko(t, "ext", "status"), "bridge 127.0.0.1") })
	h.mustJS("Promise.all([oko.connect(), oko.connect(), oko.connect()])")
	<-done
	time.Sleep(11 * time.Second) // past the bridge's handshake timeout
	lg, _ := os.ReadFile(filepath.Join(home, "extension", "bridge.log"))
	if strings.Contains(string(lg), "no answer within") {
		t.Fatalf("a second socket was left hanging:\n%s", lg)
	}
}

// A tab oko opened itself and has not driven for the idle limit is closed
// (with no group left behind); a tab it drove recently and a tab the user
// handed over stay open.
func TestExtensionIdleClosesOwnTabs(t *testing.T) {
	h, _, tab, _ := pairedExtension(t)
	h.mustJS("oko.setAllowNew(true)")
	res := h.mustJS(fmt.Sprintf(`(async () => {
		const a = await oko._op({ op: 'createTab', url: 'about:blank', background: true });
		const none = await oko._closeIdle(Date.now());
		const closed = await oko._closeIdle(Date.now() + 7 * 3600 * 1000);
		const gone = await chrome.tabs.get(a.tabId).then(() => false, () => true);
		const handed = await chrome.tabs.get(%d).then(() => true, () => false);
		const groups = (await chrome.tabGroups.query({ title: 'oko' })).length;
		return none + '|' + closed + '|' + gone + '|' + handed + '|' + groups;
	})()`, tab))
	if res != `"0|1|true|true|0"` {
		t.Fatalf("closed now|closed after 7h|own gone|handed open|groups = %s, want 0|1|true|true|0", res)
	}
}

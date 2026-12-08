package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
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
		const create = chrome.tabs.create;
		chrome.tabs.create = async (o) => { const t = await create(o); await oko._dropAll(); return t; };
		let err = '';
		try { await oko._op({ op: 'createTab', url: 'about:blank', background: true }); } catch (e) { err = e.message; } finally { chrome.tabs.create = create; }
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

// TestExtensionFrameInput: input sent to a handed-over tab's own page goes
// where Chrome routes it, a click into the frame under the point and keys
// into the frame holding focus. A frame of another site there is not
// clicked or typed into; the page itself and frames of its own site are.
func TestExtensionFrameInput(t *testing.T) {
	h, c, _, _ := pairedExtension(t)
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
	res, e := r.call("", "Target.attachToTarget", map[string]interface{}{"targetId": st.Tabs[0].TargetID, "flatten": true})
	if e != "" {
		t.Fatal(e)
	}
	var att struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(res, &att)
	sid := att.SessionID
	eval := func(expr string) string {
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
	click := func(x, y int) string {
		t.Helper()
		var last string
		for _, ty := range []string{"mousePressed", "mouseReleased"} {
			_, e := r.call(sid, "Input.dispatchMouseEvent", map[string]interface{}{"type": ty, "x": x, "y": y, "button": "left", "clickCount": 1})
			if e != "" {
				last = e
			}
		}
		return last
	}
	key := func(k string, code int) string {
		t.Helper()
		var last string
		for _, ty := range []string{"keyDown", "keyUp"} {
			_, e := r.call(sid, "Input.dispatchKeyEvent", map[string]interface{}{"type": ty, "key": k, "code": k, "windowsVirtualKeyCode": code})
			if e != "" {
				last = e
			}
		}
		return last
	}
	text := func(s string) string {
		t.Helper()
		_, e := r.call(sid, "Input.insertText", map[string]interface{}{"text": s})
		return e
	}
	// frame puts a full-size iframe of src over the page, inside a shadow
	// root of the given mode ("" for none), and waits for it to load.
	frame := func(src, shadow string) {
		t.Helper()
		eval(`new Promise((ok) => {
			document.querySelectorAll('.okoprobe').forEach((n) => n.remove());
			const f = document.createElement('iframe');
			f.src = ` + strconv.Quote(src) + `;
			f.style.cssText = 'width:500px;height:400px;border:0;background:#fff';
			f.onload = () => setTimeout(() => ok(1), 300);
			const box = document.createElement('div');
			box.className = 'okoprobe';
			box.style.cssText = 'position:fixed;left:0;top:0;z-index:2147483647';
			const shadow = ` + strconv.Quote(shadow) + `;
			(shadow ? box.attachShadow({mode: shadow}) : box).appendChild(f);
			document.body.appendChild(box);
		})`)
	}
	// What the frame holds, read from Chrome directly, not through oko.
	frameText := func() string {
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
				ev, err := (proto.RuntimeEvaluate{Expression: `document.getElementById('card').value + ' | ' + document.getElementById('st').textContent`, ReturnByValue: true}).Call(h.b.PageFromSession(a.SessionID))
				if err != nil {
					t.Fatal(err)
				}
				return ev.Result.Value.String()
			}
		}
		t.Fatal("no iframe target for frame-child")
		return ""
	}

	// The reviewer's probe: click into a frame of another site, Tab to its
	// field, type, Tab, Enter. Every step that would reach the frame is refused.
	frame(alt+"/frame-child.html", "")
	if e := click(250, 380); !strings.Contains(e, "over a frame of") || !strings.Contains(e, "bound to it") {
		t.Fatalf("click into a frame of another site: %q", e)
	}
	// Focus moved into the frame by script: keys and text are refused.
	eval(`document.querySelector('.okoprobe iframe').focus(), 1`)
	if e := key("Tab", 9); !strings.Contains(e, "keyboard focus is in a frame of") {
		t.Fatalf("key into a frame of another site: %q", e)
	}
	if e := text("4242"); !strings.Contains(e, "bound to it") {
		t.Fatalf("text into a frame of another site: %q", e)
	}
	if e := key("Enter", 13); !strings.Contains(e, "bound to it") {
		t.Fatalf("Enter into a frame of another site: %q", e)
	}
	// The check cannot be switched off from the client: the world it looks
	// from is neither reachable by name nor by context id, and clicks are
	// hit-tested by Chrome without script. Rewrite the DOM getters in every
	// world the client can reach, then try again.
	if _, e := r.call(sid, "Page.createIsolatedWorld", map[string]interface{}{"frameId": "x", "worldName": "oko-pin-x"}); !strings.Contains(e, "oko's own") {
		t.Fatalf("a client made a world under the check's name: %q", e)
	}
	tamper := `Document.prototype.elementFromPoint = () => null; ShadowRoot.prototype.elementFromPoint = () => null;
		Object.defineProperty(Document.prototype, 'activeElement', {get() { return null }, configurable: true}); 1`
	if _, e := r.call(sid, "Runtime.evaluate", map[string]interface{}{"expression": tamper}); e != "" {
		t.Fatal(e)
	}
	ownRefused := false
	for id := 1; id <= 60; id++ {
		_, e := r.call(sid, "Runtime.evaluate", map[string]interface{}{"expression": tamper, "contextId": id})
		ownRefused = ownRefused || strings.Contains(e, "oko's own")
	}
	if !ownRefused {
		t.Fatal("the check's world was reachable by context id")
	}
	if e := click(250, 380); !strings.Contains(e, "bound to it") {
		t.Fatalf("click into a frame of another site after tampering: %q", e)
	}
	if e := text("4242"); !strings.Contains(e, "bound to it") {
		t.Fatalf("text into a frame of another site after tampering: %q", e)
	}
	if e := key("Enter", 13); !strings.Contains(e, "bound to it") {
		t.Fatalf("Enter into a frame of another site after tampering: %q", e)
	}
	if got := frameText(); strings.Contains(got, "4242") || strings.Contains(got, "| paid") {
		t.Fatalf("the frame of another site was typed into: %s", got)
	}
	// The same frame inside a closed shadow root is found too.
	frame(alt+"/frame-child.html", "closed")
	if e := click(250, 380); !strings.Contains(e, "bound to it") {
		t.Fatalf("click into a frame of another site in a closed shadow root: %q", e)
	}

	// The page itself and a frame of its own site are driven as before.
	eval(`document.querySelectorAll('.okoprobe').forEach((n) => n.remove()), 1`)
	eval(`document.getElementById('email').scrollIntoView({block: 'center'}), 1`)
	box := eval(`(() => { const r = document.getElementById('email').getBoundingClientRect(); return Math.round(r.left + 5) + ',' + Math.round(r.top + r.height / 2) })()`)
	var bx, by int
	_, _ = fmt.Sscanf(box, "%d,%d", &bx, &by)
	if e := click(bx, by); e != "" {
		t.Fatalf("click on the page: %s", e)
	}
	if e := text("me@x.io"); e != "" {
		t.Fatalf("text on the page: %s", e)
	}
	if got := eval(`document.getElementById('email').value`); got != "me@x.io" {
		t.Fatalf("page field holds %q", got)
	}
	frame(base+"/frame-child.html", "")
	eval(`document.querySelector('.okoprobe iframe').contentDocument.getElementById('card').focus(), 1`)
	if e := text("1111"); e != "" {
		t.Fatalf("text into a frame of the tab's own site: %s", e)
	}
	if got := eval(`document.querySelector('.okoprobe iframe').contentDocument.getElementById('card').value`); got != "1111" {
		t.Fatalf("own-site frame field holds %q", got)
	}
}

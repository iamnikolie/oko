package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/cdp"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/extension"
	"github.com/iamnikolie/oko/internal/bridge"
)

// TestExtensionLargeMessage: Chrome splits a big websocket message into
// fragments; the bridge must read the whole message before it checks the
// frame, or the link closes on every large answer (a screenshot, a big DOM).
func TestExtensionLargeMessage(t *testing.T) {
	pairedExtension(t)
	must(t, oko(t, "-p", "mine", "eval", "'x'.repeat(3000000).length"), "3000000")
	big, err := exec.Command(bin, "-p", "mine", "eval", "'z'.repeat(2000000)").CombinedOutput()
	lg, _ := os.ReadFile(filepath.Join(home, "extension", "bridge.log"))
	if strings.Contains(string(lg), "failed authentication") {
		t.Fatalf("the link broke on a large message:\n%s", lg)
	}
	if n := strings.Count(string(big), "z"); err != nil || n < 2000000 {
		t.Fatalf("large answer: %v, %d bytes of z: %.300s", err, n, big)
	}
	must(t, oko(t, "ext", "status"), "extension connected")
}

type extState struct {
	Link, LinkError, LinkCause, Build, BridgeBuild, BuildNote string
}

func (h *extHarness) state() extState {
	h.t.Helper()
	var st extState
	if err := json.Unmarshal([]byte(h.mustJS("oko.state()")), &st); err != nil {
		h.t.Fatal(err)
	}
	return st
}

// TestExtensionSelfUpdate: an extension that runs an older build than the oko
// it talks to reloads itself once its folder holds oko's build, and says what
// to do when the folder is not oko's.
func TestExtensionSelfUpdate(t *testing.T) {
	port := freePort(t)
	t.Setenv("OKO_EXT_PORT", fmt.Sprint(port))
	t.Setenv("OKO_PROFILE", "")
	t.Cleanup(func() { _ = exec.Command(bin, "ext", "stop").Run() })
	dir := strings.TrimSpace(oko(t, "ext", "path"))
	want := extension.Build()
	buildJS := filepath.Join(dir, "build.js")
	if b, _ := os.ReadFile(buildJS); !strings.Contains(string(b), want) {
		t.Fatalf("build.js does not carry the build %s: %s", want, b)
	}
	// The copy Chrome loads is an older build.
	if err := os.WriteFile(buildJS, []byte("export const BUILD = 'old0000000000000';\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := startExtChrome(t, dir)
	code := strings.Fields(strings.SplitN(oko(t, "ext", "pair", "--no-wait"), "pairing code: ", 2)[1])[0]
	// 'oko ext pair' brought the folder to oko's build; make it old again,
	// as a folder oko does not write would be.
	if err := os.WriteFile(buildJS, []byte("export const BUILD = 'old0000000000000';\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustJS(fmt.Sprintf("oko.setPort(%d)", port))
	h.mustJS(fmt.Sprintf("oko.pair(%q)", code))
	tab := h.openTab(base + "/form.html")
	h.mustJS(fmt.Sprintf("oko.giveTab(%d)", tab))

	// The folder holds the old build too: no reload, a plain note instead.
	waitFor(t, func() bool { return h.state().BridgeBuild == want })
	if st := h.state(); st.Build != "old0000000000000" || !strings.Contains(st.BuildNote, "folder oko does not keep up to date") {
		t.Fatalf("stale folder: %+v", st)
	}
	must(t, oko(t, "ext", "status"), "build old0000000000000 (oko carries "+want)

	// A new bridge writes oko's build into the folder; the extension
	// reconnects (it holds a tab), sees it there and reloads itself.
	oko(t, "ext", "stop") // also gives the tab back: no quick reconnect
	c, err := bridge.NewClient(home)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "ext", "pair", "--no-wait").CombinedOutput(); err != nil {
		t.Fatalf("restart bridge: %v %s", err, out)
	}
	if b, _ := os.ReadFile(buildJS); !strings.Contains(string(b), want) {
		t.Fatalf("the bridge did not bring the folder to its build: %s", b)
	}
	h.mustJS("oko.connect()") // what the 30 s alarm does
	deadline := time.Now().Add(30 * time.Second)
	for {
		st, err := c.Status(t.Context())
		if err == nil && st.Connected && st.ExtBuild == want {
			break
		}
		if time.Now().After(deadline) {
			lg, _ := os.ReadFile(filepath.Join(home, "extension", "bridge.log"))
			if tg, err := (proto.TargetGetTargets{}).Call(h.b); err == nil {
				for _, ti := range tg.TargetInfos {
					if strings.Contains(ti.URL, h.id) {
						t.Logf("TARGET %s %s", ti.Type, ti.URL)
					}
				}
			}
			t.Fatalf("the extension did not reload into build %s: %+v %v\n%s", want, st, err, lg)
		}
		time.Sleep(200 * time.Millisecond)
	}
	mustNot(t, oko(t, "ext", "status"), "oko carries")
}

// TestExtensionPairingReplaced: when the bridge holds another pairing (oko was
// paired again, e.g. from another Chrome profile), the extension says so and
// does not knock every 30 s; opening the popup tries again at once.
func TestExtensionPairingReplaced(t *testing.T) {
	h, _, _, _ := pairedExtension(t)
	// This profile keeps a key the bridge no longer holds.
	h.mustJS(`chrome.storage.local.set({key: '00'.repeat(32)})`)
	oko(t, "ext", "stop")
	oko(t, "ext", "pair", "--no-wait") // starts the bridge again
	h.mustJS(`oko.connect(true)`)
	waitFor(t, func() bool { return h.state().Link == "untrusted" })
	st := h.state()
	if st.LinkCause != "key" || !strings.Contains(st.LinkError, "another pairing") {
		t.Fatalf("replaced pairing: %+v", st)
	}
	lg := filepath.Join(home, "extension", "bridge.log")
	before, _ := os.ReadFile(lg)
	if !strings.Contains(string(before), "the extension hung up: it holds another pairing") {
		t.Fatalf("bridge log does not say why:\n%s", before)
	}
	h.mustJS(`oko.connect()`) // what the 30 s alarm does
	time.Sleep(time.Second)
	if after, _ := os.ReadFile(lg); len(after) != len(before) {
		t.Fatalf("the alarm knocked again:\n%s", after[len(before):])
	}
	if st := h.state(); st.Link != "untrusted" || st.LinkCause != "key" {
		t.Fatalf("after the alarm: %+v", st)
	}

	// The popup shows the plain explanation, not the security alarm.
	h.openTab("chrome-extension://" + h.id + "/popup.html")
	var shown string
	var perr error
	for i := 0; i < 50 && !strings.HasPrefix(shown, `"false|true|`); i++ {
		time.Sleep(100 * time.Millisecond)
		shown, perr = h.pageJS("/popup.html", `[document.getElementById('replaced').hidden, document.getElementById('untrusted').hidden, document.getElementById('replaced').innerText].join('|')`)
	}
	if !strings.HasPrefix(shown, `"false|true|`) || !strings.Contains(shown, "pairing with oko no longer works") {
		st, _ := h.pageJS("/popup.html", `document.body.innerText`)
		t.Fatalf("popup: %s %v\n%s", shown, perr, st)
	}
}

// TestExtensionWorkerDown: Chrome reads background.js from the folder each
// time it starts the worker, so a half-written file (as an in-place rewrite
// of the folder left one) keeps the worker down and the popup finds no one to
// talk to. The popup then says so in plain words and restarts oko with one
// click.
func TestExtensionWorkerDown(t *testing.T) {
	dir := strings.TrimSpace(oko(t, "ext", "path"))
	h := startExtChrome(t, dir)
	bg := filepath.Join(dir, "background.js")
	full, err := os.ReadFile(bg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bg, full[:len(full)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(bg, full, 0o600) })
	workers := func() int {
		n := 0
		tg, _ := (proto.TargetGetTargets{}).Call(h.b)
		for _, ti := range tg.TargetInfos {
			if ti.Type == "service_worker" && strings.Contains(ti.URL, h.id) {
				n++
			}
		}
		return n
	}
	tg, _ := (proto.TargetGetTargets{}).Call(h.b)
	for _, ti := range tg.TargetInfos {
		if ti.Type == "service_worker" && strings.Contains(ti.URL, h.id) {
			_, _ = (proto.TargetCloseTarget{TargetID: ti.TargetID}).Call(h.b)
		}
	}
	if _, err := h.b.Page(proto.TargetCreateTarget{URL: "chrome-extension://" + h.id + "/popup.html"}); err != nil {
		t.Fatal(err)
	}
	var shown string
	for i := 0; i < 100 && !strings.Contains(shown, "Restart oko"); i++ {
		time.Sleep(200 * time.Millisecond)
		shown, _ = h.pageJS("/popup.html", "document.body.innerText")
	}
	if !strings.Contains(shown, "background part is not running") || !strings.Contains(shown, "Restart oko") {
		t.Fatalf("popup with a dead worker: %s", shown)
	}
	if strings.Contains(shown, "Receiving end") || strings.Contains(shown, "Could not establish") {
		t.Fatalf("popup shows Chrome's raw error: %s", shown)
	}

	// The file is whole again; one click brings oko back.
	if err := os.WriteFile(bg, full, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pageJS("/popup.html", "(document.getElementById('notice-btn').click(), 1)"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return workers() > 0 })
	// The worker that came back is oko, not just a target.
	h.attachWorker()
	if st := h.state(); st.Build == "" {
		t.Fatalf("the restarted worker: %+v", st)
	}
}

// TestExtensionBridgeReplace: a bridge of another oko build is replaced by
// the next command only while no command is attached to it; a busy one is
// kept and its command keeps its link.
func TestExtensionBridgeReplace(t *testing.T) {
	port := freePort(t)
	t.Setenv("OKO_EXT_PORT", fmt.Sprint(port))
	t.Setenv("OKO_PROFILE", "")
	t.Cleanup(func() { _ = exec.Command(bin, "ext", "stop").Run() })
	old := filepath.Join(t.TempDir(), "oko-old")
	const oldBuild = "0ld0ld0ld0ld0ld0"
	if out, err := exec.Command("go", "build", "-o", old,
		"-ldflags", "-X github.com/iamnikolie/oko/extension.buildOverride="+oldBuild, "..").CombinedOutput(); err != nil {
		t.Fatalf("build the old oko: %v %s", err, out)
	}
	c, err := bridge.NewClient(home)
	if err != nil {
		t.Fatal(err)
	}
	status := func() bridge.Status {
		t.Helper()
		st, err := c.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// ensure runs a command that starts or replaces the bridge first (and
	// then fails: this profile is not paired) without starting a Chrome.
	ensure := func(oko string) []byte {
		out, _ := exec.Command(oko, "ext", "unpair", "-p", "replacetest").CombinedOutput()
		return out
	}
	out := ensure(old)
	if _, err := c.Status(t.Context()); err != nil {
		lg, _ := os.ReadFile(filepath.Join(home, "extension", "bridge.log"))
		t.Fatalf("the old bridge did not start: %v\n%s\n%s", err, out, lg)
	}
	st := status()
	if st.Build != oldBuild {
		t.Fatalf("old bridge: %+v", st)
	}

	// A command is attached: the new oko keeps the old bridge.
	u, err := c.CDPURL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ws := new(cdp.WebSocket)
	if err := ws.Connect(t.Context(), u, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return status().Clients == 1 })
	ensure(bin)
	if st2 := status(); st2.PID != st.PID || st2.Build != oldBuild || st2.Clients != 1 {
		t.Fatalf("a busy bridge was replaced: %+v", st2)
	}
	cc := cdp.New().Start(ws)
	go func() {
		for range cc.Event() {
		}
	}()
	if _, err := cc.Call(t.Context(), "", "Target.getTargets", nil); err != nil {
		t.Fatalf("the attached command lost its link: %v", err)
	}

	// Idle: the next command replaces it with a bridge of its own build.
	_ = ws.Close()
	waitFor(t, func() bool { return status().Clients == 0 })
	ensure(bin)
	if st3 := status(); st3.PID == st.PID || st3.Build != extension.Build() {
		t.Fatalf("an idle bridge of another build was kept: %+v", st3)
	}
}

// TestExtensionTwoProfiles: the same unpacked extension in two Chrome
// profiles (here two Chromes with the same folder: same extension id) is
// paired for two oko profiles; both stay connected at once and -p picks
// which one a command drives.
func TestExtensionTwoProfiles(t *testing.T) {
	h1, _, tab1, port := pairedExtension(t) // oko -p mine, form.html
	logPath := filepath.Join(home, "extension", "bridge.log")
	before, _ := os.ReadFile(logPath)
	dir := strings.TrimSpace(oko(t, "ext", "path"))
	h2 := startExtChrome(t, dir)
	if h2.id != h1.id {
		t.Fatalf("not the same extension id: %s %s", h1.id, h2.id)
	}
	code := strings.Fields(strings.SplitN(oko(t, "ext", "pair", "-p", "work", "--no-wait"), "pairing code: ", 2)[1])[0]
	h2.mustJS(fmt.Sprintf("oko.setPort(%d)", port))
	h2.mustJS(fmt.Sprintf("oko.pair(%q)", code))
	tab2 := h2.openTab(base + "/article.html")
	h2.mustJS(fmt.Sprintf("oko.giveTab(%d)", tab2))
	_ = tab1
	waitFor(t, func() bool { return strings.Contains(oko(t, "-p", "work", "ext", "status"), "tabs handed to oko: 1") })

	st := oko(t, "ext", "status")
	must(t, st, "* oko -p mine: connected", "oko -p work: connected")
	mustNot(t, oko(t, "-p", "mine", "tabs"), "Article")
	must(t, oko(t, "-p", "mine", "tabs"), "Form")
	must(t, oko(t, "-p", "work", "tabs"), "Article")
	mustNot(t, oko(t, "-p", "work", "tabs"), "Form")
	must(t, oko(t, "-p", "mine", "eval", "document.title"), "Form")
	must(t, oko(t, "-p", "work", "read"), "#")
	must(t, oko(t, "-p", "mine", "eval", "document.title"), "Form")
	if s1, s2 := h1.state(), h2.state(); s1.Link != "on" || s2.Link != "on" {
		t.Fatalf("links: mine %+v, work %+v", s1, s2)
	}
	if p := h2.mustJS("oko.state().then(s => s.profile)"); p != `"work"` {
		t.Fatalf("the second Chrome profile does not know it is oko -p work: %s", p)
	}

	// Down on one profile leaves the other driving.
	oko(t, "-p", "work", "down")
	must(t, oko(t, "-p", "mine", "eval", "document.title"), "Form")
	lg, _ := os.ReadFile(logPath)
	if mine := string(lg[len(before):]); strings.Contains(mine, "hung up") || strings.Contains(mine, "refused") {
		t.Fatalf("one profile knocked the other off:\n%s", mine)
	}
}

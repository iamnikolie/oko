package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/cdp"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
)

type session struct {
	qaPage *rod.Page
	ctx    context.Context
	prof   *chrome.Profile
	b      *rod.Browser
	// me is the caller: its current tab and the tabs it owns.
	me *chrome.Session
	// owners maps tab id to the owning session key (lazy, see owner).
	owners map[string]string
	// strict makes acting on another session's tab an error instead of a
	// warning; set by commands that navigate or close the tab.
	strict bool
	// looked is set once the command resolved the caller's current tab, so
	// its URL is recorded for the next command's drift check.
	looked bool
	// writes is set by commands that act on the page (input, eval, upload):
	// they refuse a tab that moved to another origin since the caller looked.
	writes bool
	// seenTab is the tab this command resolved (also under --tab); its URL is
	// recorded as what the caller last saw.
	seenTab proto.TargetTargetID
	// seen maps tab id to the URL this session last saw there (lazy, see
	// lastURL).
	seen map[string]string
	// launched is set when this command started the browser: its startup
	// about:blank tab is free for the taking.
	launched bool

	mu    sync.Mutex
	notes []string // dialogs answered during the command
	// boundTabs caches bound (see bound.go) per tab.
	boundTabs map[proto.TargetTargetID]bool
}

var errNotRunning = errors.New("browser not running (start it with 'oko up')")

// connect attaches to the profile's browser, starting it when launch is set
// and nothing answers.
func connect(ctx context.Context, launch bool) (*session, error) {
	p, err := chrome.Load(profileName)
	if err != nil {
		return nil, err
	}
	if p.State.Extension {
		return connectExtension(ctx, p)
	}
	ws, err := p.Endpoint(ctx)
	if err != nil && p.LockHolder() != 0 {
		// The profile's Chrome is alive but did not answer; it may still be
		// starting or busy. Never launch a second one on the same profile.
		for i := 0; i < 25 && err != nil; i++ {
			time.Sleep(200 * time.Millisecond)
			ws, err = p.Endpoint(ctx)
		}
		if err != nil {
			return nil, fmt.Errorf("chrome for profile %s is running (pid %d) but its debugging port does not answer: %v; 'oko down' restarts it", p.Name, p.LockHolder(), err)
		}
	}
	launched := false
	if err != nil {
		if !launch {
			return nil, errNotRunning
		}
		launched = true
		if _, err := os.Stat(p.UserDataDir()); err != nil && p.Name != "default" {
			fmt.Fprintf(stderr, "oko: profile %s is new: an empty browser with no logins (yours: %s)\n", p.Name, strings.Join(otherProfiles(p.Name), ", "))
		}
		ws, err = p.Launch(ctx, p.State.Headless || qaActive != nil)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(stderr, "oko: started chrome (profile %s, port %d)\n", p.Name, p.State.Port)
	}
	b := rod.New().ControlURL(ws).NoDefaultDevice().Context(ctx)
	if err := b.Connect(); err != nil {
		return nil, fmt.Errorf("attach to chrome on port %d: %w", p.State.Port, err)
	}
	return &session{ctx: ctx, prof: p, b: b, me: p.Session(sessionKey()), launched: launched}, nil
}

func otherProfiles(name string) []string {
	out := []string{}
	for _, n := range chrome.Profiles() {
		if n != name {
			out = append(out, n)
		}
	}
	return out
}

// useProfile takes the current profile's command lease (see chrome.Profile.Use).
func useProfile(ctx context.Context) (func(), error) {
	p, err := chrome.Load(profileName)
	if err != nil {
		return nil, err
	}
	return p.Use(ctx)
}

// run is the common wrapper: timeout, attach (auto-start), run fn.
func run(fn func(s *session) error) error {
	return runGrace(0, fn)
}

// runGrace is run with the browser connection kept open grace past --timeout,
// for commands that enforce --timeout themselves and still need the browser
// to report what happened by then. Errors still name --timeout.
func runGrace(grace time.Duration, fn func(s *session) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout+grace)
	defer cancel()
	// The lease keeps the idle reaper off the browser until fn is done; taken
	// before attaching, it also waits out a reaper that is closing it.
	release, err := useProfile(ctx)
	if err != nil {
		return err
	}
	defer release()
	s, err := connect(ctx, true)
	if err != nil {
		return err
	}
	// The element picker and the idle reaper ride along with the browser.
	_ = ensureWatch(s.prof, false)
	used(s.prof)
	if qaActive != nil {
		err = qaActive.observe(s, fn)
	} else {
		err = fn(s)
	}
	// Idle time counts from the end of the command.
	s.prof.Touch()
	s.flushNotes()
	s.record()
	if s.prof.State.Extension {
		// The bridge's refusals are sentences meant for the user; print them
		// without rod's {code message data} wrapping.
		var ce *cdp.Error
		if errors.As(err, &ce) {
			err = errors.New(ce.Message)
		}
	}
	// Only a failed command timed out: one that finished its work after the
	// deadline (e.g. record stop encoding a long GIF) succeeded.
	if err != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("timed out after %s (raise --timeout if the page is slow)", timeout)
	}
	return err
}

// tabs lists real page targets (no devtools, no extension pages).
func (s *session) tabs() ([]*proto.TargetTargetInfo, error) {
	res, err := proto.TargetGetTargets{}.Call(s.b)
	if err != nil {
		return nil, err
	}
	var out []*proto.TargetTargetInfo
	for _, t := range res.TargetInfos {
		if t.Type != proto.TargetTargetInfoTypePage {
			continue
		}
		if strings.HasPrefix(t.URL, "devtools://") || strings.HasPrefix(t.URL, "chrome-extension://") {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func shortID(id proto.TargetTargetID) string {
	s := strings.ToLower(string(id))
	if len(s) > 6 {
		return s[:6]
	}
	return s
}

// minTabPrefix is the shortest tab id prefix matchTab takes: an empty one
// (an unset variable in a script) or one character must not pick a tab.
const minTabPrefix = 4

func matchTab(ts []*proto.TargetTargetInfo, prefix string) (*proto.TargetTargetInfo, error) {
	prefix = strings.ToLower(prefix)
	if len(prefix) < minTabPrefix {
		return nil, fmt.Errorf("tab id %q is too short: give at least %d characters (see 'oko tabs')", prefix, minTabPrefix)
	}
	var hit []*proto.TargetTargetInfo
	for _, t := range ts {
		if strings.HasPrefix(strings.ToLower(string(t.TargetID)), prefix) {
			hit = append(hit, t)
		}
	}
	switch len(hit) {
	case 0:
		return nil, fmt.Errorf("no tab %q (see 'oko tabs')", prefix)
	case 1:
		return hit[0], nil
	}
	return nil, fmt.Errorf("tab prefix %q is ambiguous", prefix)
}

// matchTab is matchTab, and on an extension profile it says why a tab the
// prefix names is no longer handed to oko, when the bridge knows.
func (s *session) matchTab(ts []*proto.TargetTargetInfo, prefix string) (*proto.TargetTargetInfo, error) {
	t, err := matchTab(ts, prefix)
	if err == nil || len(prefix) < minTabPrefix || s.prof == nil || !s.prof.State.Extension {
		return t, err
	}
	if why := goneTab(s.prof.Name, prefix); why != "" {
		return nil, fmt.Errorf("tab %s is no longer handed to oko: %s", strings.ToLower(prefix), why)
	}
	return t, err
}

// goneTab is why the bridge of extension profile name let go of the tab
// whose id starts with prefix, or "".
func goneTab(name, prefix string) string {
	c, err := extClient(name)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := c.Status(ctx)
	if err != nil {
		return ""
	}
	prefix = strings.ToLower(prefix)
	for i := len(st.Gone) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.ToLower(st.Gone[i].TargetID), prefix) {
			return st.Gone[i].Reason
		}
	}
	return ""
}

// page resolves the tab to act on: --tab, else this session's current tab,
// else a tab nobody owns (the shared default session) or a fresh one.
func (s *session) page() (*rod.Page, error) {
	if s.qaPage != nil {
		return s.qaPage, nil
	}
	ts, err := s.tabs()
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, t := range ts {
		live[string(t.TargetID)] = true
	}
	s.me.Prune(live)
	s.pruneSeen(live)
	var t *proto.TargetTargetInfo
	if tabFlag != "" {
		if t, err = s.matchTab(ts, tabFlag); err != nil {
			return nil, err
		}
		if err := s.checkForeign(t.TargetID); err != nil {
			return nil, err
		}
		if err := s.checkDrift(t); err != nil {
			return nil, err
		}
	} else {
		if s.me.Tab != "" {
			t, _ = matchTab(ts, s.me.Tab)
			if t != nil {
				if err := s.checkForeign(t.TargetID); err != nil {
					return nil, err
				}
				if err := s.checkDrift(t); err != nil {
					return nil, err
				}
			}
		}
		if t == nil {
			// Others must see the choice before they make theirs.
			unlock, err := s.prof.TabLock(s.ctx)
			if err != nil {
				return nil, err
			}
			s.owners = nil
			if t = s.freeTab(ts); t != nil {
				err = s.claimWindow(t.TargetID)
			}
			unlock()
			if err != nil {
				return nil, err
			}
		}
		if t == nil && s.prof.State.Extension && len(ts) > 0 {
			return nil, fmt.Errorf("every tab handed to oko is held by another oko session (see 'oko -p %s tabs'); "+
				"use --tab <id>, or hand over another tab", s.prof.Name)
		}
		if t == nil {
			p, err := s.newWindow("about:blank")
			if err != nil {
				return nil, err
			}
			s.setCurrent(p.TargetID)
			s.watchDialogs(p)
			return p, nil
		}
		s.setCurrent(t.TargetID)
	}
	// rod enables the Page domain while attaching, which never returns on a
	// tab frozen by a dialog nobody answered; bound it and say why.
	type attached struct {
		p   *rod.Page
		err error
	}
	ch := make(chan attached, 1)
	go func() {
		p, err := s.b.PageFromTarget(t.TargetID)
		ch <- attached{p, err}
	}()
	var p *rod.Page
	select {
	case a := <-ch:
		if a.err != nil {
			return nil, a.err
		}
		p = a.p
	case <-time.After(attachWait()):
		// Either a JS dialog nobody answered, or a page too busy to respond
		// (huge DOM, long task). Both look the same from here.
		return nil, fmt.Errorf("tab %s did not respond within %s: the page is busy, its renderer crashed (Aw, Snap page), or a JS dialog opened outside oko blocks it; retry, check the window, or 'oko revive' to reopen it", shortID(t.TargetID), attachWait())
	}
	s.watchDialogs(p)
	return p, nil
}

// watchDialogs answers alert/confirm/prompt/beforeunload dialogs as they
// open, per --dialog, and records them for the command's output. A dialog
// left open freezes the tab for every later command, so none is left open.
func (s *session) watchDialogs(p *rod.Page) {
	events := s.b.Event()
	go func() {
		for msg := range events {
			if msg.SessionID != p.SessionID || msg.Method != "Page.javascriptDialogOpening" {
				continue
			}
			var e proto.PageJavascriptDialogOpening
			if !msg.Load(&e) {
				continue
			}
			accept := dialogAnswer(dialogPolicy, s.prof.State.Extension) == "accept" || e.Type == proto.PageDialogTypeAlert
			_ = proto.PageHandleJavaScriptDialog{Accept: accept, PromptText: dialogText}.Call(p)
			verb := "accepted"
			if !accept {
				verb = "dismissed"
			}
			s.mu.Lock()
			s.notes = append(s.notes, fmt.Sprintf("dialog %s %q → %s", e.Type, e.Message, verb))
			s.mu.Unlock()
		}
	}()
}

// flushNotes prints the notes the command did not report itself: on stdout
// next to text output, on stderr with --json so stdout stays one JSON value.
func (s *session) flushNotes() {
	w := stdout
	if jsonOutput {
		w = stderr
	}
	for _, n := range s.takeNotes() {
		fmt.Fprintln(w, n)
	}
}

// takeNotes returns the notes gathered so far and clears them.
func (s *session) takeNotes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.notes
	s.notes = nil
	return n
}

// attachWait bounds attaching to a tab: generous for heavy pages, but well
// inside the command timeout so the cause can still be reported.
func attachWait() time.Duration {
	w := timeout / 2
	if w > 20*time.Second {
		w = 20 * time.Second
	}
	if w < 5*time.Second {
		w = 5 * time.Second
	}
	return w
}

// freeTab picks a tab this session may take without asking: for the shared
// default session the first tab nobody owns (today's single-user behaviour);
// for a named session only an unowned blank tab, so it never lands on a page
// someone else is using.
func (s *session) freeTab(ts []*proto.TargetTargetInfo) *proto.TargetTargetInfo {
	for _, t := range ts {
		if s.owner(t.TargetID) != "" {
			continue
		}
		// On an extension profile every tab was handed over on purpose: any
		// session may take one nobody holds.
		if s.me.Key == "default" || s.prof.State.Extension || t.URL == "about:blank" || t.URL == "chrome://newtab/" {
			return t
		}
	}
	return nil
}

// startupTab returns the blank tab Chrome opened at launch when this command
// started the browser, so a first 'open --new' takes it instead of leaving it
// behind in a second window.
func (s *session) startupTab() *proto.TargetTargetInfo {
	if !s.launched {
		return nil
	}
	ts, err := s.tabs()
	if err != nil || len(ts) != 1 {
		return nil
	}
	if t := ts[0]; t.URL == "about:blank" && s.owner(t.TargetID) == "" {
		return t
	}
	return nil
}

// setCurrent makes the tab this session's current one (not with --tab) and
// claims it when nobody owns it.
func (s *session) setCurrent(id proto.TargetTargetID) {
	if tabFlag == "" {
		s.makeCurrent(id)
	}
}

// makeCurrent makes the tab this session's current one, even under --tab.
func (s *session) makeCurrent(id proto.TargetTargetID) {
	s.looked = true
	s.me.Tab = string(id)
	if s.owner(id) == "" {
		s.claim(id)
	}
}

// newPage opens a background tab owned by this session, for the command's own
// short use. The claim is saved before anyone else looks for a free tab.
func (s *session) newPage(url string, window bool) (*rod.Page, error) {
	return s.createPage(url, window, nil)
}

// newWindow is newPage for a tab that stays after the command, within the
// agent's share of windows (see checkWindows).
func (s *session) newWindow(url string) (*rod.Page, error) {
	return s.createPage(url, s.newTargetWindow(), s.checkWindows)
}

// hiddenPage is newPage without a window where Chrome can do that (and a
// window where it cannot). Such a tab loads and lays out pages but never
// paints, so it serves reading markup, not screenshots; it ends with the
// command's connection at the latest.
func (s *session) hiddenPage() (*rod.Page, error) {
	if s.prof.State.Extension {
		return s.newPage("about:blank", true)
	}
	unlock, err := s.prof.TabLock(s.ctx)
	if err != nil {
		return nil, err
	}
	var r proto.TargetCreateTargetResult
	raw, err := s.b.Call(s.ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "hidden": true, "background": true})
	if err == nil {
		err = json.Unmarshal(raw, &r)
	}
	if err == nil {
		s.underAgent()
		s.claim(r.TargetID)
		err = s.me.Save()
	}
	unlock()
	if err == nil {
		var p *rod.Page
		if p, err = s.b.PageFromTarget(r.TargetID); err == nil {
			return p, nil
		}
	}
	return s.newPage("about:blank", true)
}

func (s *session) createPage(url string, window bool, allowed func() error) (*rod.Page, error) {
	unlock, err := s.prof.TabLock(s.ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if allowed != nil {
		if err := allowed(); err != nil {
			return nil, err
		}
	}
	p, err := s.b.Page(proto.TargetCreateTarget{URL: url, NewWindow: window, Background: true})
	if err != nil {
		return nil, err
	}
	s.underAgent()
	s.claim(p.TargetID)
	return p, s.me.Save()
}

// claim records the tab as opened by this session.
func (s *session) claim(id proto.TargetTargetID) {
	s.me.Own(string(id))
	if s.owners != nil {
		s.owners[string(id)] = s.me.Key
	}
}

// owner returns the key of the other session owning the tab, or "" when the
// tab is this session's or nobody's.
func (s *session) owner(id proto.TargetTargetID) string {
	if s.me.Owns(string(id)) {
		return ""
	}
	if s.owners == nil {
		s.owners = s.prof.Owners()
	}
	if k := s.owners[string(id)]; k != s.me.Key {
		return k
	}
	return ""
}

// checkForeign guards a tab another session owns: an error for commands
// that navigate or close it (unless --force), a warning otherwise.
func (s *session) checkForeign(id proto.TargetTargetID) error {
	o := s.owner(id)
	if o == "" {
		return nil
	}
	if s.strict && !forceFlag {
		return fmt.Errorf("tab %s belongs to session %s; open your own with 'oko open <url> --new', or pass --force", shortID(id), shortSession(o))
	}
	fmt.Fprintf(stderr, "oko: note: tab %s belongs to session %s\n", shortID(id), shortSession(o))
	return nil
}

// ownerLabel names a tab's owner for listings: "you", another session's
// short key, or "-" for nobody.
func (s *session) ownerLabel(id proto.TargetTargetID) string {
	if s.me.Owns(string(id)) {
		return "you"
	}
	if o := s.owner(id); o != "" {
		return shortSession(o)
	}
	return "-"
}

func shortTab(id string) string { return shortID(proto.TargetTargetID(id)) }

func shortSession(k string) string {
	if len(k) > 8 {
		return k[:8]
	}
	return k
}

// record saves this session's state after a command: the URL the tabs it
// looked at ended at, for the next command's drift check.
func (s *session) record() {
	ids := map[string]bool{}
	if s.looked && s.me.Tab != "" {
		ids[s.me.Tab] = true
	}
	if s.seenTab != "" {
		ids[string(s.seenTab)] = true
	}
	if len(ids) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		seen := s.seenURLs()
		for id := range ids {
			if r, err := (proto.TargetGetTargetInfo{TargetID: proto.TargetTargetID(id)}).Call(s.b.Context(ctx)); err == nil {
				if id == s.me.Tab {
					s.me.URL = r.TargetInfo.URL
				}
				seen[id] = r.TargetInfo.URL
			}
		}
		s.saveSeen()
	}
	s.underAgent()
	_ = s.me.Save()
}

var refRe = regexp.MustCompile(`^@?((?:f(\d+))?e\d+)$`)

// element resolves a target: snapshot ref (e12 / @e12), text=…, or a CSS
// selector. It does not wait; use 'oko wait' for elements still to appear.
func element(p *rod.Page, target string) (*rod.Element, error) {
	if strings.TrimSpace(target) == "" {
		return nil, errors.New("empty target: give a ref (e12), text=…, or a CSS selector")
	}
	pn := p.Sleeper(rod.NotFoundSleeper)
	var el, owner *rod.Element
	var err error
	switch {
	case refRe.MatchString(target):
		m := refRe.FindStringSubmatch(target)
		ref := m[1]

		if m[2] != "" { // f3e12: element inside cross-origin frame 3
			n, _ := strconv.Atoi(m[2])
			fp, o, ferr := framePage(p, n)
			if ferr != nil {
				return nil, ferr
			}
			owner = o
			pn = fp.Sleeper(rod.NotFoundSleeper)
		}
		el, err = pn.ElementByJS(rod.Eval(chrome.ResolveRefJS, ref))
		if isNotFound(err) {
			return nil, goneErrorf("ref %s is not on the page any more (page changed); run 'oko snap' again", ref)
		}
	case strings.HasPrefix(target, "text="):
		el, err = pn.ElementByJS(rod.Eval(chrome.FindTextJS, strings.TrimPrefix(target, "text=")))
		if isNotFound(err) {
			return nil, goneErrorf("no visible element with text %q", strings.TrimPrefix(target, "text="))
		}
	default:
		el, err = pn.Element(target)
		if isNotFound(err) {
			return nil, goneErrorf("no element matches selector %q", target)
		}
	}
	if err != nil {
		return nil, err
	}
	out := el.Sleeper(rod.DefaultSleeper)
	if owner != nil {
		targetFrames[out] = owner
	}
	return out, nil
}

// targetGoneError reports that a target resolved to nothing on the page: no
// match, or a ref or frame that left it. Callers test for it with isTargetGone
// rather than by the wording.
type targetGoneError struct{ msg string }

func (e *targetGoneError) Error() string { return e.msg }

func goneErrorf(format string, a ...any) error {
	return &targetGoneError{fmt.Sprintf(format, a...)}
}

func isTargetGone(err error) bool {
	var g *targetGoneError
	return errors.As(err, &g)
}

func isNotFound(err error) bool {
	var nf *rod.ElementNotFoundError
	return errors.As(err, &nf)
}

// settle waits for the page to load and its DOM to go quiet. Navigation can
// destroy the context mid-wait, so it retries a few times.
func settle(p *rod.Page) {
	for i := 0; i < 4; i++ {
		if _, err := p.Timeout(5*time.Second).Eval(chrome.SettleJS, 250, 3000); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func evalJSON(p *rod.Page, js string, args ...interface{}) ([]byte, error) {
	res, err := p.Eval(js, args...)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res.Value)
}

func printJSON(v interface{}) error {
	jsonWritten = true
	// Round-trip through a generic value: types with their own MarshalJSON
	// (rod's gson) escape <, > and & regardless of the encoder setting.
	if b, err := json.Marshal(v); err == nil {
		var g interface{}
		if json.Unmarshal(b, &g) == nil {
			v = g
		}
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

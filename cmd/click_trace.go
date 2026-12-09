package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

var (
	clickTrace    bool
	clickWaitText string
	clickWaitGone string
	clickWaitURL  string
)

type clickExpectationSpec struct {
	kind  string // "", "text", "gone", "url"
	value string
}

func resolveClickExpectation(text, gone, url string) (clickExpectationSpec, error) {
	var specs []clickExpectationSpec
	if text != "" {
		specs = append(specs, clickExpectationSpec{kind: "text", value: text})
	}
	if gone != "" {
		specs = append(specs, clickExpectationSpec{kind: "gone", value: gone})
	}
	if url != "" {
		specs = append(specs, clickExpectationSpec{kind: "url", value: url})
	}
	if len(specs) > 1 {
		return clickExpectationSpec{}, errors.New("specify at most one of --wait-text, --wait-gone, or --wait-url")
	}
	if len(specs) == 1 {
		return specs[0], nil
	}
	return clickExpectationSpec{}, nil
}

type clickTraceRequest struct {
	Method string `json:"method"`
	URL    string `json:"url"`
	Type   string `json:"type,omitempty"`
	State  string `json:"state"` // "completed", "failed", "pending"
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
	MS     int    `json:"ms,omitempty"`
}

type clickTraceReport struct {
	Note          string              `json:"note"`
	Requests      []clickTraceRequest `json:"requests"`
	ConsoleErrors []consoleLine       `json:"console_errors"`
}

type clickExpectationReport struct {
	Kind   string `json:"kind"`
	Value  string `json:"value"`
	Status string `json:"status"` // "ok", "timeout", "skipped"
	Detail string `json:"detail,omitempty"`
}

type clickOutcomeReport struct {
	Action      string                  `json:"action,omitempty"`
	Dispatch    string                  `json:"dispatch"` // "unsent", "sent", "unknown"
	Navigated   bool                    `json:"navigated,omitempty"`
	URL         string                  `json:"url,omitempty"`
	Title       string                  `json:"title,omitempty"`
	NewTab      string                  `json:"new_tab,omitempty"`
	Expectation *clickExpectationReport `json:"expectation,omitempty"`
	Signals     *signals                `json:"signals,omitempty"`
	Changes     []string                `json:"changes,omitempty"`
	ChangeNote  string                  `json:"change_note,omitempty"`
	Trace       *clickTraceReport       `json:"trace,omitempty"`
	Dialogs     []string                `json:"dialogs,omitempty"`
	Error       string                  `json:"error,omitempty"`
}

// clickTextWatchJS observes DOM mutations after arming so transient text that
// appears inside a click handler and disappears before settle is still caught.
// Only rendered text counts: an added element's innerText (hidden descendants
// excluded) or a text node whose parent is shown. When the text is already on
// the page before the click (a stale "Saved" toast), only a fresh appearance
// counts, not the old one still standing.
const clickTextWatchJS = `function (needle) {
  const want = String(needle || '').toLowerCase();
  if (window.__okoWaitTextObs) {
    try { window.__okoWaitTextObs.disconnect(); } catch (e) {}
  }
  const has = (s) => typeof s === 'string' && s.toLowerCase().includes(want);
  const bodyHas = () => !!document.body && has(document.body.innerText || '');
  const shown = (el) => {
    if (!el || !el.isConnected) return false;
    if (el.checkVisibility) return el.checkVisibility({ visibilityProperty: true });
    const cs = getComputedStyle(el);
    return cs.display !== 'none' && cs.visibility !== 'hidden';
  };
  const rendered = (n) => {
    if (!n) return '';
    if (n.nodeType === 1) return shown(n) ? (n.innerText || '') : '';
    if (n.nodeType === 3) return shown(n.parentElement) ? (n.nodeValue || '') : '';
    return '';
  };
  const pre = bodyHas();
  window.__okoWaitTextPre = pre;
  window.__okoWaitTextHit = false;
  const obs = new MutationObserver((ms) => {
    if (window.__okoWaitTextHit) return;
    for (const m of ms) {
      if (m.type === 'characterData' && has(rendered(m.target))) {
        window.__okoWaitTextHit = true;
        return;
      }
      if (m.type === 'childList') {
        for (const n of m.addedNodes) {
          if (has(rendered(n))) {
            window.__okoWaitTextHit = true;
            return;
          }
        }
      }
    }
    if (!pre && bodyHas()) window.__okoWaitTextHit = true;
  });
  obs.observe(document, { subtree: true, childList: true, characterData: true, attributes: !pre });
  window.__okoWaitTextObs = obs;
}`

// clickTextUnwatchJS disconnects the watcher so it does not outlive the command.
const clickTextUnwatchJS = `() => {
  const o = window.__okoWaitTextObs;
  if (o) { o.disconnect(); window.__okoWaitTextObs = null; }
}`

// clickTextSeenJS is the --wait-text check: a hit seen by the watcher, or,
// unless the text stood on the page before the click, the text on the page now.
const clickTextSeenJS = `(t) => window.__okoWaitTextHit === true ||
  (window.__okoWaitTextPre !== true && !!document.body && document.body.innerText.toLowerCase().includes(String(t).toLowerCase()))`

// clickTracer collects fetch/XHR/document requests and new console errors/exceptions on
// one tab session starting only after arm() is called (excluding history).
type clickTracer struct {
	b       *rod.Browser
	p       *rod.Page
	sid     proto.TargetSessionID
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.Mutex
	armed   bool
	armTS   float64 // Chrome Date.now() ms when armed; drops any replayed history
	order   []proto.NetworkRequestID
	reqs    map[proto.NetworkRequestID]*tracedReq
	console []consoleLine
}

type tracedReq struct {
	req     clickTraceRequest
	started time.Time
}

func startClickTracer(s *session, p *rod.Page) (*clickTracer, error) {
	ctx, cancel := context.WithCancel(context.Background())
	t := &clickTracer{
		b:      s.b,
		p:      p,
		sid:    p.SessionID,
		cancel: cancel,
		done:   make(chan struct{}),
		reqs:   map[proto.NetworkRequestID]*tracedReq{},
	}
	events := s.b.Context(ctx).Event()
	go func() {
		defer close(t.done)
		for msg := range events {
			if msg.SessionID != t.sid {
				continue
			}
			t.handleEvent(msg.Method, msg.Load)
		}
	}()
	// Enable domains before arming so any replayed console/log history arrives
	// before armed flips to true.
	if err := (proto.NetworkEnable{}).Call(p); err != nil {
		cancel()
		return nil, err
	}
	if err := (proto.RuntimeEnable{}).Call(p); err != nil {
		cancel()
		return nil, err
	}
	_ = proto.LogEnable{}.Call(p)
	// Round-trip barrier on the same CDP session flushes replayed history events
	// already queued by Runtime.enable / Log.enable before we arm.
	res, err := p.Eval(`() => Date.now()`)
	if err == nil && res != nil {
		t.armTS = res.Value.Num()
	}
	time.Sleep(30 * time.Millisecond)
	return t, nil
}

func (t *clickTracer) arm() {
	if res, err := t.p.Eval(`() => Date.now()`); err == nil && res != nil && res.Value.Num() > 0 {
		t.mu.Lock()
		t.armTS = res.Value.Num()
		t.armed = true
		t.mu.Unlock()
		return
	}
	t.mu.Lock()
	t.armed = true
	t.mu.Unlock()
}

func (t *clickTracer) stop() *clickTraceReport {
	// Brief yield so in-flight CDP events already delivered to the socket are processed.
	time.Sleep(25 * time.Millisecond)
	t.cancel()
	<-t.done
	t.mu.Lock()
	defer t.mu.Unlock()
	reqs := make([]clickTraceRequest, 0, len(t.order))
	for _, id := range t.order {
		reqs = append(reqs, t.reqs[id].req)
	}
	errs := make([]consoleLine, len(t.console))
	copy(errs, t.console)
	return &clickTraceReport{
		Note:          "activity observed during action (temporal overlap; requests are not guaranteed to be caused by the click)",
		Requests:      reqs,
		ConsoleErrors: errs,
	}
}

// isTraced keeps what a click's outcome hangs on: fetch/XHR calls and
// document loads (a form POST answered with 422, a navigation), not assets.
func isTraced(rt proto.NetworkResourceType) bool {
	return rt == proto.NetworkResourceTypeFetch || rt == proto.NetworkResourceTypeXHR || rt == proto.NetworkResourceTypeDocument
}

func (t *clickTracer) handleEvent(method string, load func(proto.Event) bool) {
	t.mu.Lock()
	armed := t.armed
	armTS := t.armTS
	t.mu.Unlock()
	if !armed {
		return
	}
	switch method {
	case "Network.requestWillBeSent":
		var e proto.NetworkRequestWillBeSent
		if !load(&e) || e.Request == nil || !isTraced(e.Type) {
			return
		}
		t.mu.Lock()
		if _, ok := t.reqs[e.RequestID]; !ok {
			t.order = append(t.order, e.RequestID)
			t.reqs[e.RequestID] = &tracedReq{
				req: clickTraceRequest{
					Method: e.Request.Method,
					URL:    e.Request.URL,
					Type:   strings.ToLower(string(e.Type)),
					State:  "pending",
				},
				started: time.Now(),
			}
		} else {
			// Redirect on the same RequestID: update URL/method, stay pending.
			t.reqs[e.RequestID].req.URL = e.Request.URL
			t.reqs[e.RequestID].req.Method = e.Request.Method
		}
		t.mu.Unlock()
	case "Network.responseReceived":
		var e proto.NetworkResponseReceived
		if !load(&e) || e.Response == nil {
			return
		}
		t.mu.Lock()
		// A response to a request sent before arming has no tracked start
		// (no method, not this click's): leave it out.
		if tr := t.reqs[e.RequestID]; tr != nil {
			tr.req.Status = e.Response.Status
			if e.Type != "" {
				tr.req.Type = strings.ToLower(string(e.Type))
			}
		}
		t.mu.Unlock()
	case "Network.loadingFinished":
		var e proto.NetworkLoadingFinished
		if !load(&e) {
			return
		}
		t.mu.Lock()
		if tr := t.reqs[e.RequestID]; tr != nil {
			tr.req.State = "completed"
			tr.req.MS = int(time.Since(tr.started).Milliseconds())
		}
		t.mu.Unlock()
	case "Network.loadingFailed":
		var e proto.NetworkLoadingFailed
		if !load(&e) {
			return
		}
		t.mu.Lock()
		if tr := t.reqs[e.RequestID]; tr != nil {
			tr.req.State = "failed"
			tr.req.Error = e.ErrorText
			if e.Canceled {
				tr.req.Error = "canceled"
			}
			tr.req.MS = int(time.Since(tr.started).Milliseconds())
		}
		t.mu.Unlock()
	case "Runtime.consoleAPICalled":
		var e proto.RuntimeConsoleAPICalled
		if !load(&e) || (e.Type != proto.RuntimeConsoleAPICalledTypeError && e.Type != proto.RuntimeConsoleAPICalledTypeAssert) {
			return
		}
		if armTS > 0 && float64(e.Timestamp) > 0 && float64(e.Timestamp) < armTS {
			return
		}
		var parts []string
		for _, a := range e.Args {
			parts = append(parts, remoteArg(t.p, a))
		}
		t.addConsole(consoleLine{Level: string(e.Type), Text: strings.Join(parts, " "), Where: frameWhere(e.StackTrace)})
	case "Runtime.exceptionThrown":
		var e proto.RuntimeExceptionThrown
		if !load(&e) || e.ExceptionDetails == nil {
			return
		}
		if armTS > 0 && float64(e.Timestamp) > 0 && float64(e.Timestamp) < armTS {
			return
		}
		d := e.ExceptionDetails
		text := d.Text
		if d.Exception != nil && d.Exception.Description != "" {
			text = d.Exception.Description
		}
		where := d.URL
		if where != "" {
			where = fmt.Sprintf("%s:%d", where, d.LineNumber+1)
		}
		t.addConsole(consoleLine{Level: "exception", Text: text, Where: where})
	case "Log.entryAdded":
		var e proto.LogEntryAdded
		if !load(&e) || e.Entry == nil {
			return
		}
		en := e.Entry
		if en.Level != proto.LogLogEntryLevelError || en.Source == proto.LogLogEntrySourceNetwork {
			return
		}
		if armTS > 0 && float64(en.Timestamp) > 0 && float64(en.Timestamp) < armTS {
			return
		}
		where := en.URL
		if en.LineNumber != nil && where != "" {
			where = fmt.Sprintf("%s:%d", where, *en.LineNumber+1)
		}
		t.addConsole(consoleLine{Level: string(en.Level), Text: en.Text, Where: where})
	}
}

func (t *clickTracer) addConsole(l consoleLine) {
	t.mu.Lock()
	t.console = append(t.console, l)
	t.mu.Unlock()
}

func clickObserved() bool {
	return clickTrace || clickWaitText != "" || clickWaitGone != "" || clickWaitURL != ""
}

// clickGrace keeps the browser connection open past --timeout so a click that
// ran out of time can still report what it saw. The command's own steps are
// bounded by the --timeout deadline, not by this.
const clickGrace = 4 * time.Second

// runObservedClick executes 'oko click' when --trace and/or one --wait-* flag
// is set. It sends at most one click, shares one --timeout deadline across
// target resolution, readiness, dispatch and waiting, and keeps a partial
// report on timeout.
func runObservedClick(target string) error {
	budget := timeout
	deadline := time.Now().Add(budget)

	expSpec, err := resolveClickExpectation(clickWaitText, clickWaitGone, clickWaitURL)
	if err != nil {
		rep := clickOutcomeReport{Dispatch: dispatchUnsent.String(), Error: err.Error()}
		emitClickOutcome(&rep, nil, false)
		return err
	}
	at, err := parseAt(clickAt_)
	if err != nil {
		rep := clickOutcomeReport{Dispatch: dispatchUnsent.String(), Error: err.Error()}
		emitClickOutcome(&rep, nil, false)
		return err
	}

	rep := clickOutcomeReport{Dispatch: dispatchUnsent.String()}
	if expSpec.kind != "" {
		rep.Expectation = &clickExpectationReport{Kind: expSpec.kind, Value: expSpec.value, Status: "skipped"}
	}

	return runGrace(clickGrace, func(s *session) error {
		// fail reports what is known so far and ends the command with err.
		fail := func(err error) error {
			rep.Error = err.Error()
			rep.Dialogs = s.takeNotes()
			emitClickOutcome(&rep, nil, false)
			return err
		}
		s.writes = true
		p, err := s.page()
		if err != nil {
			return fail(err)
		}
		before, _ := p.Info()
		tabsBefore, _ := s.tabs()

		if s.human() && s.inPageSelects(p) {
			_, _ = proto.RuntimeEvaluate{Expression: selectDocJS}.Call(p)
		}
		if !actSnap && !noDiff {
			_, _ = takeSnapshot(p, snapOpts{}, false)
			_, _ = p.Eval(chrome.LiveWatchJS)
		}

		// Resolve and ready the target before arming anything, so a failure
		// here is unambiguously dispatch=unsent.
		if _, err := remaining(deadline); err != nil {
			return fail(errBeforeDispatch(budget, err))
		}
		el, err := element(p, target)
		if err != nil {
			return fail(err)
		}
		plan, err := prepareClick(s, p, el, at, deadline)
		if err != nil {
			if !time.Now().Before(deadline) {
				err = errBeforeDispatch(budget, err)
			}
			return fail(err)
		}
		if _, err := remaining(deadline); err != nil {
			return fail(errBeforeDispatch(budget, err))
		}

		// Arm observers immediately before input so earlier history and
		// earlier transient text never count.
		var tracer *clickTracer
		if clickTrace {
			if tracer, err = startClickTracer(s, p); err != nil {
				return fail(err)
			}
			tracer.arm()
		}
		if expSpec.kind == "text" {
			_, _ = p.Eval(clickTextWatchJS, expSpec.value)
			defer func() { _, _ = p.Timeout(time.Second).Eval(clickTextUnwatchJS) }()
		}
		stopTrace := func() {
			if tracer != nil {
				rep.Trace = tracer.stop()
				tracer = nil
			}
		}

		// Dispatch at most ONE click.
		msg, how, err := plan.dispatch(s, p, deadline)
		rep.Dispatch = how.String()
		if how != dispatchUnsent {
			rep.Action = msg
		}
		if err != nil {
			stopTrace()
			if how == dispatchUnsent && !time.Now().Before(deadline) {
				err = errBeforeDispatch(budget, err)
			}
			if how == dispatchUnknown {
				capturePartialChanges(p, before, &rep)
			}
			return fail(err)
		}

		// The optional post-click expectation, bounded by the deadline. A
		// tab this click opened counts for --wait-url.
		var retErr error
		var matchedTab proto.TargetTargetID
		if expSpec.kind != "" {
			res := waitClickExpectation(s, p, expSpec, tabsBefore, deadline)
			rep.Expectation.Detail = res.detail
			matchedTab = res.tab
			if res.ok {
				rep.Expectation.Status = "ok"
			} else {
				rep.Expectation.Status = "timeout"
				retErr = fmt.Errorf("timed out after %s waiting for %s %q: %s", budget, expSpec.kind, expSpec.value, res.detail)
				rep.Error = retErr.Error()
			}
		}

		// Settle only within the deadline, and not after a failed wait.
		if retErr == nil {
			settleUntil(p, deadline)
		}

		// Follow the tab this click opened (as act() does).
		var snapPage *rod.Page
		if tabsAfter, err := s.tabs(); err == nil {
			if nt := openedTab(tabsBefore, tabsAfter, p.TargetID, matchedTab, s.prof.State.Extension); nt != nil {
				s.claim(nt.TargetID)
				s.setCurrent(nt.TargetID)
				rep.NewTab = shortID(nt.TargetID)
				rep.Title, rep.URL = nt.Title, nt.URL
				if np, err := s.b.PageFromTarget(nt.TargetID); err == nil {
					if rem := time.Until(deadline); rem > 0 {
						_ = np.Timeout(rem).WaitLoad()
						settleUntil(np, deadline)
					}
					if info, _ := np.Info(); info != nil {
						rep.Title, rep.URL = info.Title, info.URL
					}
					if actSnap {
						snapPage = np
					}
				}
			}
		}

		if rep.NewTab == "" {
			if after, err := p.Info(); err == nil && after != nil {
				rep.URL, rep.Title = after.URL, after.Title
				if before != nil && after.URL != before.URL {
					rep.Navigated = true
				}
			}
			if actSnap && retErr == nil {
				snapPage = p
			} else if !noDiff {
				capturePartialChanges(p, before, &rep)
			}
		}

		stopTrace()
		rep.Dialogs = s.takeNotes()
		emitClickOutcome(&rep, snapPage, actSnap)
		return retErr
	})
}

// openedTab picks the tab a click opened: the one an expectation matched,
// else a new tab whose opener is the clicked tab (Chrome reports the opener
// for target=_blank and window.open, noopener included). A tab something
// else opened meanwhile, such as another session, is not followed. The
// extension bridge reports no openers: with noOpeners the first new tab is
// taken, as before openers were checked.
func openedTab(before, after []*proto.TargetTargetInfo, opener, matched proto.TargetTargetID, noOpeners bool) *proto.TargetTargetInfo {
	known := map[proto.TargetTargetID]bool{}
	for _, t := range before {
		known[t.TargetID] = true
	}
	var byOpener, first *proto.TargetTargetInfo
	for _, t := range after {
		if known[t.TargetID] {
			continue
		}
		if matched != "" && t.TargetID == matched {
			return t
		}
		if first == nil {
			first = t
		}
		if byOpener == nil && t.OpenerID == opener {
			byOpener = t
		}
	}
	if byOpener == nil && noOpeners {
		return first
	}
	return byOpener
}

func settleUntil(p *rod.Page, deadline time.Time) {
	rem := time.Until(deadline)
	if rem <= 50*time.Millisecond {
		return
	}
	maxMs := int(rem.Milliseconds())
	if maxMs > 3000 {
		maxMs = 3000
	}
	for i := 0; i < 4 && time.Now().Before(deadline); i++ {
		if _, err := p.Timeout(time.Until(deadline)).Eval(chrome.SettleJS, 250, maxMs); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type clickExpectationResult struct {
	ok     bool
	detail string
	tab    proto.TargetTargetID // the opened tab that matched --wait-url
}

func waitClickExpectation(s *session, p *rod.Page, spec clickExpectationSpec, tabsBefore []*proto.TargetTargetInfo, deadline time.Time) clickExpectationResult {
	for {
		res := checkClickExpectation(s, p, spec, tabsBefore)
		if res.ok || !time.Now().Before(deadline) {
			return res
		}
		sleep := 100 * time.Millisecond
		if rem := time.Until(deadline); rem < sleep {
			sleep = rem
		}
		time.Sleep(sleep)
	}
}

func checkClickExpectation(s *session, p *rod.Page, spec clickExpectationSpec, tabsBefore []*proto.TargetTargetInfo) clickExpectationResult {
	switch spec.kind {
	case "text":
		res, err := p.Timeout(1500*time.Millisecond).Eval(clickTextSeenJS, spec.value)
		if err == nil && res.Value.Bool() {
			return clickExpectationResult{ok: true, detail: fmt.Sprintf("text %q appeared", spec.value)}
		}
		return clickExpectationResult{detail: fmt.Sprintf("text %q did not appear", spec.value)}

	case "url":
		info, err := p.Timeout(1500 * time.Millisecond).Info()
		if err == nil && info != nil && strings.Contains(info.URL, spec.value) {
			return clickExpectationResult{ok: true, detail: fmt.Sprintf("url matched %q (%s)", spec.value, info.URL)}
		}
		// A link with target=_blank or window.open lands in a tab opened by
		// this one; a tab some other caller opened meanwhile does not count.
		if tabs, err := s.tabs(); err == nil {
			known := map[proto.TargetTargetID]bool{}
			for _, t := range tabsBefore {
				known[t.TargetID] = true
			}
			for _, t := range tabs {
				if !known[t.TargetID] && t.OpenerID == p.TargetID && strings.Contains(t.URL, spec.value) {
					return clickExpectationResult{ok: true, detail: fmt.Sprintf("url matched %q in new tab (%s)", spec.value, t.URL), tab: t.TargetID}
				}
			}
		}
		return clickExpectationResult{detail: fmt.Sprintf("url does not contain %q", spec.value)}

	case "gone":
		el, err := element(p.Timeout(1500*time.Millisecond), spec.value)
		if err != nil {
			if isTargetGone(err) {
				return clickExpectationResult{ok: true, detail: spec.value + " gone"}
			}
			return clickExpectationResult{detail: spec.value + " state unclear during navigation"}
		}
		v, verr := el.Timeout(1500 * time.Millisecond).Visible()
		if verr != nil {
			// Detached between lookup and the visibility check.
			return clickExpectationResult{ok: true, detail: spec.value + " gone"}
		}
		if !v {
			return clickExpectationResult{ok: true, detail: spec.value + " hidden"}
		}
		return clickExpectationResult{detail: spec.value + " still visible"}
	}
	return clickExpectationResult{ok: true, detail: "ok"}
}

func capturePartialChanges(p *rod.Page, before *proto.TargetTargetInfo, rep *clickOutcomeReport) {
	// Use a short bounded page timeout so partial signals/changes are captured
	// even when overallDeadline has just expired.
	tp := p.Timeout(2 * time.Second)
	if rep.URL == "" {
		if after, err := tp.Info(); err == nil && after != nil {
			rep.URL, rep.Title = after.URL, after.Title
			if before != nil && after.URL != before.URL {
				rep.Navigated = true
			}
		}
	}
	r, err := takeSnapshot(tp, snapOpts{}, true)
	if err != nil {
		return
	}
	if r.Signals != nil && (len(r.Signals.Messages) > 0 || len(r.Signals.Invalid) > 0 || r.Signals.Loading > 0) {
		rep.Signals = r.Signals
	}
	switch {
	case rep.Navigated || r.Prev == nil:
		rep.ChangeNote = fmt.Sprintf("new page: %d elements ('oko snap' to see them)", countEls(r.Items))
	case r.Prev.Scope != r.Scope && r.Scope != "page":
		rep.ChangeNote = fmt.Sprintf("%s opened", r.Scope)
		rep.Changes = itemLines(r.Items)
	case r.Prev.Scope != r.Scope:
		rep.ChangeNote = fmt.Sprintf("%s closed; page has %d elements ('oko snap' to see them)", r.Prev.Scope, countEls(r.Items))
	default:
		lines := diffLines(r.Prev.Items, r.Items)
		if len(lines) == 0 {
			rep.ChangeNote = "no visible change"
		} else {
			rep.Changes = lines
		}
	}
}

func formatClickOutcome(rep *clickOutcomeReport) string {
	var b strings.Builder
	if rep.Action != "" {
		fmt.Fprintln(&b, rep.Action)
	}
	fmt.Fprintf(&b, "dispatch: %s\n", rep.Dispatch)
	if rep.Expectation != nil && rep.Expectation.Status != "skipped" {
		fmt.Fprintf(&b, "wait: %s (%s)\n", rep.Expectation.Status, rep.Expectation.Detail)
	}
	if rep.NewTab != "" {
		fmt.Fprintf(&b, "new tab %s (now current): %s\n%s\n", rep.NewTab, rep.Title, rep.URL)
	} else if rep.Navigated {
		fmt.Fprintf(&b, "→ %s\n  %s\n", rep.URL, rep.Title)
	}
	if l := rep.Signals.line(); l != "" {
		fmt.Fprintln(&b, "signals: "+l)
	}
	if rep.ChangeNote != "" && len(rep.Changes) > 0 {
		fmt.Fprintf(&b, "%s:\n", rep.ChangeNote)
		writeLimited(&b, rep.Changes)
	} else if rep.ChangeNote != "" {
		fmt.Fprintln(&b, rep.ChangeNote)
	} else if len(rep.Changes) > 0 {
		fmt.Fprintln(&b, "changes:")
		writeLimited(&b, rep.Changes)
	}
	for _, d := range rep.Dialogs {
		fmt.Fprintln(&b, d)
	}
	if rep.Trace != nil {
		fmt.Fprintln(&b, "trace (observed during action):")
		if len(rep.Trace.Requests) == 0 && len(rep.Trace.ConsoleErrors) == 0 {
			fmt.Fprintln(&b, "  (no fetch/xhr/document requests or new console errors)")
		}
		for _, rq := range rep.Trace.Requests {
			fmt.Fprintln(&b, "  "+formatTracedRequest(rq))
		}
		for _, ce := range rep.Trace.ConsoleErrors {
			fmt.Fprintln(&b, "  console "+renderConsole(ce))
		}
	}
	return b.String()
}

func formatTracedRequest(rq clickTraceRequest) string {
	method := rq.Method
	if method == "" {
		method = "REQ"
	}
	var status string
	switch rq.State {
	case "failed":
		if rq.Error != "" {
			status = "ERR " + rq.Error
		} else {
			status = "ERR"
		}
	case "pending":
		if rq.Status > 0 {
			status = fmt.Sprintf("%d (pending)", rq.Status)
		} else {
			status = "pending"
		}
	default:
		if rq.Status > 0 {
			status = fmt.Sprint(rq.Status)
		} else {
			status = "ok"
		}
	}
	s := fmt.Sprintf("%s %s  %s", method, trunc(oneLine(rq.URL), 140), status)
	if rq.MS > 0 {
		s += fmt.Sprintf("  %dms", rq.MS)
	}
	return s
}

func writeLimited(b *strings.Builder, lines []string) {
	for i, l := range lines {
		if i == maxDiffLines {
			fmt.Fprintf(b, "… %d more ('oko snap' for everything)\n", len(lines)-i)
			return
		}
		fmt.Fprintln(b, l)
	}
}

func emitClickOutcome(rep *clickOutcomeReport, snapPage *rod.Page, withSnap bool) {
	if jsonOutput {
		_ = printJSON(rep)
		return
	}
	fmt.Fprint(stdout, formatClickOutcome(rep))
	if withSnap && snapPage != nil {
		fmt.Fprintln(stdout)
		_ = snapshot(snapPage, snapOpts{max: snapMax})
	}
}

func registerClickTraceFlags(c *cobra.Command) {
	c.Flags().BoolVar(&clickTrace, "trace", false, "trace overlapping fetch/xhr/document requests and new console errors during the click (and optional wait)")
	c.Flags().StringVar(&clickWaitText, "wait-text", "", "after clicking, wait until page text contains this substring (case-insensitive, catches transient text)")
	c.Flags().StringVar(&clickWaitGone, "wait-gone", "", "after clicking, wait until this element (ref or selector) disappears or hides")
	c.Flags().StringVar(&clickWaitURL, "wait-url", "", "after clicking, wait until the page URL contains this substring")
}

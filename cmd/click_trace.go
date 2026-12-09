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
	Error       string                  `json:"error,omitempty"`
}

// clickTextWatchJS observes DOM mutations after arming so transient text that
// appears inside a click handler and disappears before settle is still caught.
// It is installed right before dispatch so earlier transient text never matches.
const clickTextWatchJS = `function (needle) {
  const want = String(needle || '').toLowerCase();
  window.__okoWaitTextHit = false;
  if (window.__okoWaitTextObs) {
    try { window.__okoWaitTextObs.disconnect(); } catch (e) {}
  }
  const has = (s) => typeof s === 'string' && s.toLowerCase().includes(want);
  const checkBody = () => {
    if (document.body && has(document.body.innerText || '')) {
      window.__okoWaitTextHit = true;
    }
  };
  const nodeVisible = (n) => {
    const el = n && n.nodeType === 1 ? n : (n && n.parentElement);
    if (!el || !el.isConnected) return true;
    const cs = getComputedStyle(el);
    return cs.display !== 'none' && cs.visibility !== 'hidden';
  };
  const obs = new MutationObserver((ms) => {
    if (window.__okoWaitTextHit) return;
    for (const m of ms) {
      if (m.type === 'characterData') {
        if ((has(m.target && m.target.nodeValue) || has(m.oldValue)) && nodeVisible(m.target)) {
          window.__okoWaitTextHit = true;
          return;
        }
      }
      if (m.addedNodes) {
        for (const n of m.addedNodes) {
          if (has(n.textContent) && nodeVisible(n)) {
            window.__okoWaitTextHit = true;
            return;
          }
        }
      }
    }
    checkBody();
  });
  obs.observe(document, { subtree: true, childList: true, characterData: true, characterDataOldValue: true, attributes: true });
  window.__okoWaitTextObs = obs;
}`

// clickTracer collects fetch/XHR activity and new console errors/exceptions on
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

func isFetchOrXHR(rt proto.NetworkResourceType) bool {
	return rt == proto.NetworkResourceTypeFetch || rt == proto.NetworkResourceTypeXHR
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
		if !load(&e) || e.Request == nil || !isFetchOrXHR(e.Type) {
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
		if tr := t.reqs[e.RequestID]; tr != nil {
			tr.req.Status = e.Response.Status
			if e.Type != "" {
				tr.req.Type = strings.ToLower(string(e.Type))
			}
		} else if isFetchOrXHR(e.Type) {
			t.order = append(t.order, e.RequestID)
			t.reqs[e.RequestID] = &tracedReq{
				req: clickTraceRequest{
					URL:    e.Response.URL,
					Type:   strings.ToLower(string(e.Type)),
					State:  "pending",
					Status: e.Response.Status,
				},
				started: time.Now(),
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

// runObservedClick executes 'oko click' when --trace and/or one --wait-* flag
// is set. It sends at most one click, shares one overall timeout across target
// resolution, dispatch, and waiting, and retains a partial report on timeout.
func runObservedClick(target string) error {
	start := time.Now()
	overallDeadline := start.Add(timeout)

	expSpec, err := resolveClickExpectation(clickWaitText, clickWaitGone, clickWaitURL)
	if err != nil {
		rep := clickOutcomeReport{Dispatch: "unsent", Error: err.Error()}
		emitClickOutcome(&rep, nil, false)
		return err
	}
	at, err := parseAt(clickAt_)
	if err != nil {
		rep := clickOutcomeReport{Dispatch: "unsent", Error: err.Error()}
		emitClickOutcome(&rep, nil, false)
		return err
	}

	// Give the outer browser connection a small post-deadline grace window so
	// that when overallDeadline expires we can still capture the partial
	// snapshot/signals/trace before exiting nonzero.
	savedTimeout := timeout
	timeout = savedTimeout + 4*time.Second
	defer func() { timeout = savedTimeout }()

	var rep clickOutcomeReport
	rep.Dispatch = "unsent"
	if expSpec.kind != "" {
		rep.Expectation = &clickExpectationReport{Kind: expSpec.kind, Value: expSpec.value, Status: "skipped"}
	}

	var retErr error
	runErr := run(func(s *session) error {
		s.writes = true
		p, err := s.page()
		if err != nil {
			rep.Error = err.Error()
			emitClickOutcome(&rep, nil, false)
			return err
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

		// Resolve target and readiness BEFORE arming and dispatch, bounded by
		// overallDeadline so any failure here is unambiguously dispatch=unsent.
		if time.Now().After(overallDeadline) {
			err := fmt.Errorf("timed out after %s before dispatch", savedTimeout)
			rep.Error = err.Error()
			emitClickOutcome(&rep, nil, false)
			return err
		}
		el, err := element(p, target)
		if err != nil {
			rep.Error = err.Error()
			emitClickOutcome(&rep, nil, false)
			return err
		}
		d := describe(el)
		btn, n := proto.InputMouseButtonLeft, 1
		if clickRight {
			btn = proto.InputMouseButtonRight
		}
		if clickDouble {
			n = 2
		}

		var pt *proto.Point
		if !clickJS {
			pt, err = interactableUntil(el, overallDeadline)
			if err != nil {
				rep.Error = err.Error()
				emitClickOutcome(&rep, nil, false)
				return err
			}
			if !s.human() && !s.bound(p) {
				if at != nil {
					x, y, w, h, err := elementBox(el)
					if err != nil {
						rep.Error = err.Error()
						emitClickOutcome(&rep, nil, false)
						return err
					}
					pt = &proto.Point{X: x + w*at[0], Y: y + h*at[1]}
					d += atNote(at)
				}
				if err := el.WaitEnabled(); err != nil {
					rep.Error = err.Error()
					emitClickOutcome(&rep, nil, false)
					return err
				}
			} else if s.bound(p) {
				if err := el.WaitEnabled(); err != nil {
					rep.Error = err.Error()
					emitClickOutcome(&rep, nil, false)
					return err
				}
			}
		}

		if time.Now().After(overallDeadline) {
			err := fmt.Errorf("timed out after %s before dispatch", savedTimeout)
			rep.Error = err.Error()
			emitClickOutcome(&rep, nil, false)
			return err
		}

		// Arm observers immediately before input dispatch so earlier history
		// and earlier transient text never count.
		var tracer *clickTracer
		if clickTrace {
			tracer, err = startClickTracer(s, p)
			if err != nil {
				rep.Error = err.Error()
				emitClickOutcome(&rep, nil, false)
				return err
			}
			tracer.arm()
		}
		if expSpec.kind == "text" {
			_, _ = p.Eval(clickTextWatchJS, expSpec.value)
		}

		// Dispatch at most ONE click.
		rem := time.Until(overallDeadline)
		if rem <= 0 {
			if tracer != nil {
				rep.Trace = tracer.stop()
			}
			err := fmt.Errorf("timed out after %s before dispatch", savedTimeout)
			rep.Error = err.Error()
			emitClickOutcome(&rep, nil, false)
			return err
		}
		var actionMsg string
		var dispatchErr error
		switch {
		case clickJS:
			_, dispatchErr = el.Timeout(rem).Eval(`function () { this.click() }`)
			actionMsg = "clicked (js) " + d
		case s.human():
			dispatchErr = s.humanClickAt(p.Timeout(rem), el, btn, n, at)
			actionMsg = "clicked " + d + atNote(at) + " (human)"
		case s.bound(p):
			dispatchErr = boundClick(p.Timeout(rem), el, btn, n, at)
			actionMsg = "clicked " + d + atNote(at)
		default:
			if moveErr := el.Page().Timeout(rem).Mouse.MoveTo(*pt); moveErr != nil {
				// Move failed before any click button press was sent.
				if tracer != nil {
					rep.Trace = tracer.stop()
				}
				rep.Error = moveErr.Error()
				emitClickOutcome(&rep, nil, false)
				return moveErr
			}
			dispatchErr = el.Page().Timeout(time.Until(overallDeadline)).Mouse.Click(btn, n)
			actionMsg = "clicked " + d
		}

		if dispatchErr != nil {
			// Input call itself failed or timed out: we cannot prove whether
			// the click reached the page.
			rep.Dispatch = "unknown"
			rep.Action = actionMsg
			rep.Error = dispatchErr.Error()
			if tracer != nil {
				rep.Trace = tracer.stop()
			}
			capturePartialChanges(p, before, &rep)
			emitClickOutcome(&rep, nil, false)
			return dispatchErr
		}

		rep.Dispatch = "sent"
		rep.Action = actionMsg

		// Optional post-click expectation wait, bounded by overallDeadline.
		if expSpec.kind != "" {
			ok, detail := waitClickExpectation(p, expSpec, overallDeadline)
			if ok {
				rep.Expectation.Status = "ok"
				rep.Expectation.Detail = detail
			} else {
				rep.Expectation.Status = "timeout"
				rep.Expectation.Detail = detail
				retErr = fmt.Errorf("timed out after %s waiting for %s %q: %s", savedTimeout, expSpec.kind, expSpec.value, detail)
				rep.Error = retErr.Error()
			}
		}

		// Settle the page only while within overallDeadline (and briefly when
		// expectation already passed), keeping trace-only timing identical to
		// normal click.
		if retErr == nil {
			settleUntil(p, overallDeadline)
		}

		// Follow a newly opened tab (same behaviour as act()).
		var snapPage *rod.Page
		if tabsAfter, err := s.tabs(); err == nil && len(tabsAfter) > len(tabsBefore) {
			known := map[proto.TargetTargetID]bool{}
			for _, t := range tabsBefore {
				known[t.TargetID] = true
			}
			for _, t := range tabsAfter {
				if !known[t.TargetID] {
					s.claim(t.TargetID)
					s.setCurrent(t.TargetID)
					rep.NewTab = shortID(t.TargetID)
					if np, err := s.b.PageFromTarget(t.TargetID); err == nil {
						if rem := time.Until(overallDeadline); rem > 0 {
							_ = np.Timeout(rem).WaitLoad()
							settleUntil(np, overallDeadline)
						}
						if info, _ := np.Info(); info != nil {
							rep.Title, rep.URL = info.Title, info.URL
						}
						if actSnap {
							snapPage = np
						}
					}
					break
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

		if tracer != nil {
			rep.Trace = tracer.stop()
		}

		emitClickOutcome(&rep, snapPage, actSnap)
		return retErr
	})
	return runErr
}

func interactableUntil(el *rod.Element, deadline time.Time) (*proto.Point, error) {
	capEnd := time.Now().Add(3 * time.Second)
	if deadline.Before(capEnd) {
		capEnd = deadline
	}
	for {
		scrollIntoView(el)
		pt, err := el.Interactable()
		if err == nil {
			return pt, nil
		}
		if !time.Now().Before(capEnd) {
			var cov *rod.CoveredError
			if errors.As(err, &cov) {
				return nil, fmt.Errorf("element is covered by %s (close the overlay, or use --js to click through)", describe(cov.Element))
			}
			return nil, fmt.Errorf("element is not clickable: %v (use --js to click through)", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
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

func waitClickExpectation(p *rod.Page, spec clickExpectationSpec, deadline time.Time) (bool, string) {
	var lastDetail string
	for {
		ok, detail := checkClickExpectation(p, spec)
		if ok {
			return true, detail
		}
		lastDetail = detail
		if !time.Now().Before(deadline) {
			return false, lastDetail
		}
		sleep := 100 * time.Millisecond
		if rem := time.Until(deadline); rem < sleep {
			sleep = rem
		}
		time.Sleep(sleep)
	}
}

func checkClickExpectation(p *rod.Page, spec clickExpectationSpec) (bool, string) {
	switch spec.kind {
	case "text":
		res, err := p.Timeout(1500*time.Millisecond).Eval(
			`(t) => Boolean(window.__okoWaitTextHit) || Boolean(document.body && document.body.innerText.toLowerCase().includes(t.toLowerCase()))`,
			spec.value,
		)
		if err != nil {
			return false, fmt.Sprintf("text %q not on page", spec.value)
		}
		if res.Value.Bool() {
			return true, fmt.Sprintf("text %q appeared", spec.value)
		}
		return false, fmt.Sprintf("text %q not on page", spec.value)

	case "url":
		info, err := p.Timeout(1500 * time.Millisecond).Info()
		if err == nil && info != nil && strings.Contains(info.URL, spec.value) {
			return true, fmt.Sprintf("url matched %q (%s)", spec.value, info.URL)
		}
		return false, fmt.Sprintf("url does not contain %q", spec.value)

	case "gone":
		el, err := element(p.Timeout(1500*time.Millisecond), spec.value)
		if err != nil {
			// Distinguish real not-found from mid-navigation context destruction.
			msg := err.Error()
			if strings.Contains(msg, "is not on the page") ||
				strings.Contains(msg, "no visible element") ||
				strings.Contains(msg, "no element matches") {
				return true, spec.value + " gone"
			}
			return false, spec.value + " state unclear during navigation"
		}
		v, verr := el.Timeout(1500 * time.Millisecond).Visible()
		if verr == nil && !v {
			return true, spec.value + " hidden"
		}
		if verr != nil {
			// Element detached between lookup and visibility check.
			return true, spec.value + " gone"
		}
		return false, spec.value + " still visible"
	}
	return true, "ok"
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
	if rep.Trace != nil {
		fmt.Fprintln(&b, "trace (observed during action):")
		if len(rep.Trace.Requests) == 0 && len(rep.Trace.ConsoleErrors) == 0 {
			fmt.Fprintln(&b, "  (no fetch/xhr requests or new console errors)")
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
	c.Flags().BoolVar(&clickTrace, "trace", false, "trace overlapping fetch/xhr requests and new console errors during the click (and optional wait)")
	c.Flags().StringVar(&clickWaitText, "wait-text", "", "after clicking, wait until page text contains this substring (case-insensitive, catches transient text)")
	c.Flags().StringVar(&clickWaitGone, "wait-gone", "", "after clicking, wait until this element (ref or selector) disappears or hides")
	c.Flags().StringVar(&clickWaitURL, "wait-url", "", "after clicking, wait until the page URL contains this substring")
}

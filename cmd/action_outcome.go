package cmd

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
)

// A submission has two distinct dispatches. Typing happens before arming
// observers so autocomplete results cannot satisfy an Enter expectation.
type actionRequest struct {
	name, target, text string
	submit             bool
	perform            func(*session, *rod.Page) (string, error)
}

// redactedError replaces a message but keeps the cause for errors.Is.
type redactedError struct {
	msg string
	err error
}

func (e redactedError) Error() string { return e.msg }
func (e redactedError) Unwrap() error { return e.err }

func (a actionRequest) typeText(s *session, p *rod.Page, el *rod.Element, rep *clickOutcomeReport) error {
	// Compare locally without putting the typed value in diagnostics.
	const fieldText = `function(){return this.isContentEditable ? this.innerText : this.value}`
	var original string
	if el != nil {
		kind, err := editableKind(el)
		if err != nil {
			return err
		}
		if kind != "text" && kind != "editable" {
			return errors.New("target does not accept text")
		}
		scrollIntoView(el)
		if _, err := el.Eval(`function(){
      let host=this;
      while (host.isContentEditable && host.parentElement?.isContentEditable) host=host.parentElement;
      host.focus();
    }`); err != nil {
			return err
		}
		if err := checkFocus(el); err != nil {
			return err
		}
		ok, err := el.Eval(`function(text){
    if (this.maxLength==null || this.maxLength<0) return true;
    const selected=(this.selectionEnd||0)-(this.selectionStart||0);
    return this.value.length-selected+text.length<=this.maxLength;
  }`, a.text)
		if err != nil {
			return err
		}
		if !ok.Value.Bool() {
			return errors.New("insertion would exceed maxlength")
		}
		if a.text != "" {
			before, err := el.Eval(fieldText)
			if err != nil {
				return err
			}
			original = before.Value.Str()
		}
	}
	rep.Input = "unknown"
	var err error
	if s.human() {
		err = s.humanType(p, el, a.text)
	} else {
		err = s.insertText(p, el, a.text)
	}
	if err != nil {
		return err
	}
	if el != nil && a.text != "" {
		after, err := el.Eval(fieldText)
		if err != nil {
			return err
		}
		if after.Value.Str() == original {
			if a.submit {
				return errors.New("field did not change after typing, Enter withheld")
			}
			return errors.New("field did not change after typing")
		}
	}
	rep.Input = "inserted"
	return nil
}

func (a actionRequest) dispatch(s *session, p *rod.Page, el *rod.Element, plan *clickPlan, deadline time.Time) (string, clickDispatch, error) {
	if _, err := remaining(deadline); err != nil {
		return "", dispatchUnsent, err
	}
	if plan != nil {
		return plan.dispatch(s, p, deadline)
	}
	if a.name == "fill" {
		msg, err := fill(s, p, el, a.text)
		if err != nil {
			return "", dispatchUnknown, err
		}
		return msg, dispatchSent, nil
	}
	if a.perform != nil {
		msg, err := a.perform(s, p)
		if err != nil {
			return msg, dispatchUnknown, err
		}
		return msg, dispatchSent, nil
	}
	msg := "pressed Enter"
	if a.name == "type" {
		msg = fmt.Sprintf("typed %q", trunc(a.text, 60))
	}
	if a.submit {
		if err := s.pressKeys(p.Timeout(time.Until(deadline)), el, nil, []input.Key{input.Enter}); err != nil {
			if errors.Is(err, errFocusChanged) {
				return "", dispatchUnsent, err
			}
			return msg, dispatchUnknown, err
		}
		if a.name == "type" {
			msg += " + Enter"
		}
	}
	return msg, dispatchSent, nil
}

func runAction(a actionRequest) error {
	budget := timeout
	deadline := time.Now().Add(budget)

	expSpec, err := resolveClickExpectation(clickWaitText, clickWaitGone, clickWaitURL)
	if err != nil {
		rep := clickOutcomeReport{Dispatch: dispatchUnsent.String(), Error: err.Error()}
		emitClickOutcome(&rep)
		return err
	}
	at, err := parseAt(clickAt_)
	if err != nil {
		rep := clickOutcomeReport{Dispatch: dispatchUnsent.String(), Error: err.Error()}
		emitClickOutcome(&rep)
		return err
	}

	opts := actionOptions{
		at: at, deadline: deadline, trace: clickTrace, expect: expSpec,
		structured: jsonOutput, snap: actSnap, diff: !actSnap && !noDiff,
	}
	rep := clickOutcomeReport{Dispatch: dispatchUnsent.String(), quiet: !clickObserved()}
	grace := time.Duration(0)
	if clickObserved() {
		grace = clickGrace
	}
	err = runGrace(grace, func(s *session) error {
		s.writes = true
		p, err := s.page()
		if err != nil {
			return err
		}
		return executeAction(s, p, a, opts, &rep)
	})
	if err != nil && rep.Error == "" {
		rep.Error = err.Error()
	}
	emitClickOutcome(&rep)
	return err
}

type actionOptions struct {
	confirm                                 func() error
	deadline                                time.Time
	element                                 *rod.Element
	at                                      *[2]float64
	expect                                  clickExpectationSpec
	trace, snap, diff, structured, sequence bool
}

func (opts actionOptions) gone() string {
	if opts.expect.kind == "gone" {
		return opts.expect.value
	}
	return ""
}

// executeAction operates on an already attached page. Only the caller
// renders results. Replay and batch keep one page and one overall deadline.
func executeAction(s *session, p *rod.Page, a actionRequest, opts actionOptions, rep *clickOutcomeReport) error {
	deadline, budget, expSpec := opts.deadline, timeout, opts.expect
	if qaActive != nil {
		opts.sequence = true
		defer func() {
			qaActive.e.Dispatch = rep.Dispatch
			if rep.ValueStatus != "" && rep.Error == "" {
				qaActive.e.Actual = "value " + rep.ValueStatus
			}
		}()
	}
	var err error
	rep.Dispatch = dispatchUnsent.String()
	if opts.structured {
		rep.Action = a.name
	}
	if expSpec.kind != "" {
		rep.Expectation = &clickExpectationReport{Kind: expSpec.kind, Value: expSpec.value, Status: "skipped"}
	}
	// fail reports what is known so far and ends the command with err.
	fail := func(err error) error {
		rep.Error = err.Error()
		if errors.Is(err, errFocusChanged) {
			rep.ErrorCode = "focus_changed"
		}
		if a.submit && rep.Input == "inserted" && rep.Dispatch == "unsent" {
			err = fmt.Errorf("text inserted, Enter not sent: %w", err)
			rep.Error = err.Error()
		}
		rep.Dialogs = s.takeNotes()

		return err
	}
	// A background document can defer its focus handlers until the first
	// real keystroke. Run them before verifying the editing host, without
	// raising the browser window. The override belongs to this CDP session.
	if !s.prof.State.Extension && (a.name == "fill" || a.name == "type" && (a.submit || a.target != "")) {
		if err := (proto.EmulationSetFocusEmulationEnabled{Enabled: true}).Call(p); err != nil {
			return fail(err)
		}
		defer func() { _ = (proto.EmulationSetFocusEmulationEnabled{Enabled: false}).Call(p) }()
	}
	before, _ := p.Info()
	tabsBefore, _ := s.tabs()

	if s.human() && s.inPageSelects(p) {
		_, _ = proto.RuntimeEvaluate{Expression: selectDocJS}.Call(p)
	}
	if err := validateSelector(p, opts.gone()); err != nil {
		return fail(err)
	}
	if opts.diff {
		// The baseline only feeds the change report; never block the action on it.
		_, _ = takeSnapshot(p, snapOpts{}, false)
	}
	el := opts.element
	var plan *clickPlan
	if el == nil && (a.target != "" || a.name == "click" || a.name == "fill") {
		el, err = element(p, a.target)
		if err != nil {
			return fail(err)
		}
	}
	if a.name == "click" {
		plan, err = prepareClick(s, p, el, opts.at, deadline)
		if err != nil {
			if !time.Now().Before(deadline) {
				err = errBeforeDispatch(budget, err)
			}
			return fail(err)
		}
	}
	if a.name == "type" && a.submit && el == nil {
		// Follow focus through open shadow roots and same-origin frames.
		// Focus inside a cross-origin frame cannot be inspected from here:
		// type at the current cursor and press Enter there, unverified.
		el, err = p.Sleeper(rod.NotFoundSleeper).ElementByJS(rod.Eval(`()=>{
      let e=document.activeElement;
      for(;;){
        if(e?.shadowRoot?.activeElement){e=e.shadowRoot.activeElement;continue}
        if(e?.matches?.('iframe,frame')){
          let d=null;
          try{d=e.contentDocument}catch(_){}
          if(!d)return null;
          e=d.activeElement;continue;
        }
        return e;
      }
    }`))
		if isNotFound(err) {
			el, err = nil, nil
		}
		if err != nil {
			return fail(err)
		}
	}
	var child *rod.Page
	if _, ok := targetFrames[el]; ok {
		child = el.Page()
	}
	pages := []*rod.Page{p}
	if child != nil {
		pages = append(pages, child)
	}
	var frameOpts snapOpts
	if child != nil {
		frameOpts.prefix = "f" + refRe.FindStringSubmatch(a.target)[2]
		frameOpts.key = string(p.TargetID) + "#" + frameOpts.prefix
		if opts.diff {
			_, _ = takeSnapshot(child, frameOpts, false)
		}
	}
	if _, err := remaining(deadline); err != nil {
		return fail(errBeforeDispatch(budget, err))
	}
	if opts.diff {
		for _, page := range pages {
			_, _ = page.Eval(chrome.LiveWatchJS)
			defer func() { _, _ = page.Timeout(time.Second).Eval(chrome.EndLiveWatchJS) }()
		}
	}
	if a.name == "type" {
		if opts.confirm != nil {
			if err := opts.confirm(); err != nil {
				return fail(err)
			}
		}
		if err := a.typeText(s, p.Timeout(time.Until(deadline)), el, rep); err != nil {
			if rep.Input == "unknown" && !a.submit {
				rep.Dispatch = dispatchUnknown.String()
			}
			return fail(err)
		}
	}
	if _, err := remaining(deadline); err != nil {
		return fail(errBeforeDispatch(budget, err))
	}
	// Arm observers immediately before input so earlier history and
	// earlier transient text never count.
	var tracer *clickTracer
	if opts.trace {
		if tracer, err = startClickTracer(s, p); err != nil {
			return fail(err)
		}
		tracer.arm()
	}
	var watched []*rod.Page
	defer func() {
		for _, page := range watched {
			_, _ = page.Timeout(time.Second).Eval(clickTextUnwatchJS)
		}
	}()
	beforeInput := func() error {
		if opts.confirm != nil {
			if err := opts.confirm(); err != nil {
				return err
			}
		}
		if expSpec.kind == "text" {
			for _, page := range pages {
				if _, err := page.Eval(clickTextWatchJS, expSpec.value); err != nil {
					return err
				}
				watched = append(watched, page)
			}
		}
		return nil
	}
	stopTrace := func() {
		if tracer != nil {
			rep.Trace = tracer.stop()
			tracer = nil
		}
	}

	// Exclude hover feedback from post-click expectations.
	if plan != nil && !clickJS && !s.bound(p) {
		plan.confirm = beforeInput
	} else if err := beforeInput(); err != nil {
		stopTrace()
		return fail(err)
	}
	// A successful mouse release does not prove a click reached the node.
	// The target may be removed by a mousedown handler.
	var finishClick func() error
	if opts.sequence && plan != nil {
		finishClick, err = observeDelivery(el)
		if err != nil {
			stopTrace()
			return fail(err)
		}
	}
	// Dispatch once, even when the outcome is uncertain.
	msg, how, err := a.dispatch(s, p, el, plan, deadline)
	rep.Dispatch = how.String()
	if finishClick != nil {
		if deliveryErr := finishClick(); err == nil && deliveryErr != nil {
			err = deliveryErr
		}
	}
	if how != dispatchUnsent && (!opts.structured || plan != nil && !opts.sequence) {
		rep.Action = msg
	}
	if err != nil {
		stopTrace()
		if opts.sequence && a.name == "fill" && a.text != "" && strings.Contains(err.Error(), a.text) {
			// Replay parameters can be private: keep the cause, drop the value.
			err = redactedError{strings.ReplaceAll(err.Error(), a.text, "<value>"), err}
		}
		if how == dispatchUnsent && !time.Now().Before(deadline) {
			err = errBeforeDispatch(budget, err)
		}
		if how == dispatchUnknown && opts.diff {
			capturePartialChanges(p, before, rep)
		}
		return fail(err)
	}

	// The optional post-click expectation, bounded by the deadline. A
	// tab this click opened counts for --wait-url.
	var retErr error
	var matchedTab proto.TargetTargetID
	if expSpec.kind != "" {
		res := waitClickExpectation(s, p, child, expSpec, tabsBefore, deadline)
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

	if a.name == "fill" {
		rep.ValueStatus, err = verifyFill(el, a.text)
		if err != nil {
			return fail(err)
		}
		if !opts.structured && rep.ValueStatus == "formatted" {
			rep.Action = "filled " + describe(el) + " (formatted by page)"
		}
	}

	// Follow only a tab opened by this action.
	var snapPage *rod.Page
	if tabsAfter, err := s.tabs(); err == nil {
		if nt := openedTab(tabsBefore, tabsAfter, p.TargetID, matchedTab, s.prof.State.Extension); nt != nil {
			if opts.sequence {
				rep.NewTab = shortID(nt.TargetID)
				stopTrace()
				return fail(errors.New("action opened another tab, sequence stopped"))
			}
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
				if opts.snap {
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
		if opts.snap && retErr == nil {
			snapPage = p
		} else if opts.diff {
			capturePartialChanges(p, before, rep)
			if child != nil && !rep.Navigated {
				captureFrameChanges(child, frameOpts, rep)
			}
		}
	}

	stopTrace()
	if opts.snap && snapPage != nil {
		rep.Snapshot, err = collectSnapshot(snapPage, snapOpts{max: snapMax})
		if err != nil {
			return fail(err)
		}
	}
	rep.Dialogs = s.takeNotes()

	return retErr
}

package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// Each CLI step normally owns a short-lived connection. The additional
// connection spans the whole role's case, including gaps between steps.
type qaObserver struct {
	cancel context.CancelFunc
	trace  *clickTracer
	tab    proto.TargetTargetID
	start  int
}

func (q *qaProject) closeObservers() {
	for _, obs := range q.observers {
		obs.trace.stop()
		obs.cancel()
	}
	q.observers = nil
}

func (q *qaProject) observeRole(s *session, p *rod.Page) error {
	if !q.r.Automated || !q.needsObserver {
		return nil
	}
	if q.observers == nil {
		q.observers = map[string]*qaObserver{}
	}
	if obs := q.observers[q.r.Role]; obs != nil {
		if obs.tab != p.TargetID {
			return errors.New("observation gap: changed tab")
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	ok := false
	defer func() {
		if !ok {
			cancel()
		}
	}()
	ws, err := s.prof.Endpoint(s.ctx)
	if err != nil {
		return err
	}
	b := rod.New().NoDefaultDevice().ControlURL(ws).Context(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if err = b.Connect(); err != nil {
		return err
	}
	page, err := b.PageFromTarget(p.TargetID)
	if err != nil {
		return err
	}
	t, err := startClickTracer(&session{b: b}, page)
	if err != nil {
		return err
	}
	t.arm()
	q.observers[q.r.Role] = &qaObserver{cancel, t, p.TargetID, len(q.r.Events)}
	ok = true
	return nil
}

func qaWindow(kind string) bool {
	switch kind {
	case "case-no-console-errors", "no-5xx", "no-network-errors", "request-count", "all-responses", "clean-trace":
		return true
	}
	return false
}

func (q *qaProject) window(p *rod.Page, a []string) (bool, string, error) {
	gap := func() (bool, string, error) {
		return false, "incomplete observation", errors.New("continuous observation requires a reviewed run with an active role")
	}
	if q == nil || qaActive == nil {
		return gap()
	}
	obs := q.observers[q.r.Role]
	if obs == nil || obs.tab != p.TargetID {
		return gap()
	}
	t := obs.trace
	if _, err := t.p.Context(p.GetContext()).Eval("()=>1"); err != nil {
		return gap()
	}
	// The preceding explicit wait defines completion. Drain queued events
	// within the assertion deadline, including late network completions.
	var reqs []clickTraceRequest
	var signals []string
	var pending int
	for {
		select {
		case <-p.GetContext().Done():
			return gap()
		case <-t.done:
			return gap()
		case <-time.After(100 * time.Millisecond):
		}
		t.mu.Lock()
		if t.truncated {
			t.mu.Unlock()
			return gap()
		}
		reqs = nil
		signals = nil
		pending = 0
		for _, id := range t.order {
			r := t.reqs[id].req
			if r.State == "pending" {
				pending++
			}
			r.URL = qaSafeURL(r.URL)
			r.Error = ""
			reqs = append(reqs, r)
		}
		for _, line := range t.console {
			signals = append(signals, line.Level+" "+fingerprint(line.Text)[:10])
		}
		t.mu.Unlock()
		if pending == 0 {
			break
		}
		if deadline, ok := p.GetContext().Deadline(); !ok || time.Until(deadline) < 550*time.Millisecond {
			break
		}
	}
	e := &qaActive.e
	e.WindowStart = obs.start
	e.Requests = reqs
	e.Errors = signals
	if pending > 0 {
		return false, fmt.Sprintf("incomplete observation: %d pending", pending), nil
	}
	n, bad, failed, server := 0, 0, 0, 0
	for _, r := range reqs {
		if r.State != "completed" || r.Status == 0 {
			failed++
		}
		if r.Status >= 500 {
			server++
		}
		if len(a) != 4 {
			continue
		}
		u, err := url.Parse(r.URL)
		if err != nil || originOf(r.URL) != originOf(q.r.Base) || !strings.EqualFold(r.Method, a[1]) || u.EscapedPath() != a[2] {
			continue
		}
		n++
		if r.State != "completed" || strconv.Itoa(r.Status) != a[3] {
			bad++
		}
	}
	switch a[0] {
	case "case-no-console-errors":
		return len(signals) == 0, fmt.Sprintf("%d console errors", len(signals)), nil
	case "no-5xx":
		return server == 0, fmt.Sprintf("%d server errors", server), nil
	case "no-network-errors":
		return failed == 0, fmt.Sprintf("%d transport errors", failed), nil
	case "request-count":
		want, _ := strconv.Atoi(a[3])
		return n == want, fmt.Sprintf("%d matching requests", n), nil
	case "all-responses":
		return n > 0 && bad == 0, fmt.Sprintf("%d matching requests, %d unexpected", n, bad), nil
	}
	return failed+server+len(signals) == 0, fmt.Sprintf("%d console errors, %d server errors, %d transport errors", len(signals), server, failed), nil
}

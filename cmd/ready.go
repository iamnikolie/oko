package cmd

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/spf13/cobra"
)

// A data request still running after load is waited for this long, counted
// from its start: long polls and streams never finish.
const maxDataWait = 2 * time.Second

// dataRequests tracks the page's running fetch/XHR requests.
type dataRequests struct {
	mu      sync.Mutex
	running map[proto.NetworkRequestID]time.Time
}

func (d *dataRequests) watch(p *rod.Page) func() {
	d.running = map[proto.NetworkRequestID]time.Time{}
	done := func(id proto.NetworkRequestID) {
		d.mu.Lock()
		delete(d.running, id)
		d.mu.Unlock()
	}
	return p.EachEvent(func(e *proto.NetworkRequestWillBeSent) {
		if e.Type == proto.NetworkResourceTypeXHR || e.Type == proto.NetworkResourceTypeFetch {
			d.mu.Lock()
			d.running[e.RequestID] = time.Now()
			d.mu.Unlock()
		}
	}, func(e *proto.NetworkLoadingFinished) { done(e.RequestID) },
		func(e *proto.NetworkLoadingFailed) { done(e.RequestID) })
}

// pending says whether a request young enough to wait for is running.
func (d *dataRequests) pending() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.running {
		if time.Since(t) < maxDataWait {
			return true
		}
	}
	return false
}

// load runs nav and waits until the page has loaded, the data it asked for
// has arrived and the DOM has settled. A script-rendered page is therefore
// ready when the command returns, though its DOM was quiet during the fetch.
func load(p *rod.Page, nav func() error) error {
	wp, cancel := p.WithCancel()
	defer cancel()
	var data dataRequests
	go data.watch(wp)()
	// Chrome answers history navigation with "navigated or closed" once it has
	// happened: that is still a page to wait for.
	if err := nav(); err != nil && !strings.Contains(err.Error(), "navigated or closed") {
		return err
	}
	_ = p.Timeout(timeout - time.Second).WaitLoad()
	settle(p)
	// Data may be fetched in steps, so look again after each settle.
	for end := time.Now().Add(2 * maxDataWait); data.pending() && time.Now().Before(end); {
		for data.pending() && time.Now().Before(end) {
			time.Sleep(50 * time.Millisecond)
		}
		settle(p)
	}
	return nil
}

var (
	readyTarget string
	readyText   string
)

// addReadyFlags gives a reading command --wait and --wait-text, so it can
// wait for what it is about to read instead of the caller sleeping.
func addReadyFlags(cmds ...*cobra.Command) {
	for _, c := range cmds {
		c.Flags().StringVar(&readyTarget, "wait", "", "first wait until this element (ref, text=…, selector) is visible")
		c.Flags().StringVar(&readyText, "wait-text", "", "first wait until the page shows this text")
	}
}

// readyPage is page, after waiting for --wait and --wait-text.
func (s *session) readyPage() (*rod.Page, error) {
	p, err := s.page()
	if err != nil {
		return nil, err
	}
	return p, s.waitReady(p)
}

func (s *session) waitReady(p *rod.Page) error {
	if readyTarget == "" && readyText == "" {
		return nil
	}
	var targets []string
	if readyTarget != "" {
		if err := validateSelector(p, readyTarget); err != nil {
			return err
		}
		targets = []string{readyTarget}
	}
	// Leave the command a moment to do its own work or report the failure.
	deadline, _ := s.ctx.Deadline()
	deadline = deadline.Add(-min(time.Second, timeout/10))
	for {
		ok, detail := waitCheck(p, targets, readyText, "", "")
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("waited %s: %s", timeout, detail)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

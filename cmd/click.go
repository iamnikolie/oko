package cmd

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// clickPlan is a click resolved and made ready by prepareClick: which input
// path sends it, with what button, and where. Both 'oko click' and its
// observed form (--trace / --wait-*) dispatch through it.
type clickPlan struct {
	el   *rod.Element
	desc string
	btn  proto.InputMouseButton
	n    int
	at   *[2]float64
	pt   *proto.Point // the raw CDP mouse path only
}

// clickDispatch says how far a failed dispatch got.
type clickDispatch int

const (
	dispatchUnsent  clickDispatch = iota // no input reached the page
	dispatchUnknown                      // input may have reached the page
	dispatchSent
)

func (d clickDispatch) String() string {
	switch d {
	case dispatchSent:
		return "sent"
	case dispatchUnknown:
		return "unknown"
	}
	return "unsent"
}

// remaining is the time left until deadline, or an error once it has passed.
func remaining(deadline time.Time) (time.Duration, error) {
	rem := time.Until(deadline)
	if rem <= 0 {
		return 0, errDeadline
	}
	return rem, nil
}

var errDeadline = errors.New("no time left")

// prepareClick waits, no later than deadline, until el can take the click
// the flags ask for (--js, --human, a bound tab, or the raw CDP mouse).
func prepareClick(s *session, p *rod.Page, el *rod.Element, at *[2]float64, deadline time.Time) (*clickPlan, error) {
	c := &clickPlan{el: el, desc: describe(el), btn: proto.InputMouseButtonLeft, n: 1, at: at}
	if clickRight {
		c.btn = proto.InputMouseButtonRight
	}
	if clickDouble {
		c.n = 2
	}
	if clickJS {
		return c, nil
	}
	pt, err := interactableUntil(el, deadline)
	if err != nil {
		return nil, err
	}
	if s.human() {
		return c, nil
	}
	if !s.bound(p) && at != nil {
		x, y, w, h, err := elementBox(el)
		if err != nil {
			return nil, err
		}
		pt = &proto.Point{X: x + w*at[0], Y: y + h*at[1]}
	}
	c.pt = pt
	rem, err := remaining(deadline)
	if err != nil {
		return nil, errors.New("element stayed disabled until the deadline")
	}
	if err := el.Timeout(rem).WaitEnabled(); err != nil {
		if time.Now().After(deadline) {
			return nil, errors.New("element stayed disabled until the deadline")
		}
		return nil, err
	}
	return c, nil
}

// dispatch sends the one click, bounded by deadline. On failure it says
// whether any input could have reached the page.
func (c *clickPlan) dispatch(s *session, p *rod.Page, deadline time.Time) (string, clickDispatch, error) {
	rem, err := remaining(deadline)
	if err != nil {
		return "", dispatchUnsent, err
	}
	switch {
	case clickJS:
		msg := "clicked (js) " + c.desc
		if _, err := c.el.Timeout(rem).Eval(`function () { this.click() }`); err != nil {
			// A handler that navigates at once tears the page's context down
			// under the call: the click ran.
			if contextGone(err) {
				return msg, dispatchSent, nil
			}
			return msg, dispatchUnknown, err
		}
		return msg, dispatchSent, nil
	case s.human():
		msg := "clicked " + c.desc + atNote(c.at) + " (human)"
		if err := s.humanClickAt(p.Timeout(rem), c.el, c.btn, c.n, c.at); err != nil {
			return msg, dispatchUnknown, err
		}
		return msg, dispatchSent, nil
	case s.bound(p):
		msg := "clicked " + c.desc + atNote(c.at)
		if err := boundClick(p.Timeout(rem), c.el, c.btn, c.n, c.at); err != nil {
			return msg, dispatchUnknown, err
		}
		return msg, dispatchSent, nil
	}
	msg := "clicked " + c.desc + atNote(c.at)
	m := c.el.Page().Timeout(rem).Mouse
	if err := m.MoveTo(*c.pt); err != nil {
		return msg, dispatchUnsent, err
	}
	// Moving the mouse sends no button: past the deadline now, nothing
	// was clicked.
	rem, err = remaining(deadline)
	if err != nil {
		return msg, dispatchUnsent, err
	}
	if err := c.el.Page().Timeout(rem).Mouse.Click(c.btn, c.n); err != nil {
		return msg, dispatchUnknown, err
	}
	return msg, dispatchSent, nil
}

// contextGone reports a CDP error from a page whose JavaScript context was
// destroyed or replaced mid-call, as a navigation does.
func contextGone(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	for _, w := range []string{"Execution context was destroyed", "Cannot find context with specified id", "Inspected target navigated or closed"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// errBeforeDispatch words a deadline that passed before the click was sent.
func errBeforeDispatch(budget time.Duration, why error) error {
	return fmt.Errorf("timed out after %s before dispatch: %v", budget, why)
}

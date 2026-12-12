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
	confirm func() error
	el      *rod.Element
	desc    string
	btn     proto.InputMouseButton
	n       int
	at      *[2]float64
	pt      *proto.Point // the raw CDP mouse path only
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
	pt, err := interactableUntil(el, deadline)
	if err != nil {
		return nil, err
	}
	c.pt = pt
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
		if err := s.humanClickAt(p.Timeout(rem), c.el, c.btn, c.n, c.at, c.confirm); err != nil {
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
	if err := c.moveToTarget(deadline); err != nil {
		return msg, dispatchUnsent, err
	}
	if c.confirm != nil {
		if err := c.confirm(); err != nil {
			return msg, dispatchUnsent, err
		}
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

// Recheck after hover handlers have run. Movement is repeatable until the
// first press. Once a press may have been delivered there is no retry.
func (c *clickPlan) moveToTarget(deadline time.Time) error {
	for tries := 0; tries < 4; tries++ {
		rem, err := remaining(deadline)
		if err != nil {
			return err
		}
		pt := *c.pt
		if c.at != nil {
			x, y, w, h, err := elementBox(c.el)
			if err != nil {
				return err
			}
			off, err := frameOffset(c.el)
			if err != nil {
				return err
			}
			pt = proto.Point{X: x - off[0] + w*c.at[0], Y: y - off[1] + h*c.at[1]}
		}
		if err := c.el.Page().Timeout(rem).Mouse.MoveTo(pt); err != nil {
			return err
		}
		ok, err := hitTarget(c.el, pt.X, pt.Y)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		c.pt, err = interactableUntil(c.el, deadline)
		if err != nil {
			return err
		}
	}
	return errors.New("target moved or was covered before press")
}

func hitTarget(el *rod.Element, x, y float64) (bool, error) {
	r, err := el.Eval(`function(x,y){
  if (!this.isConnected || this.matches(':disabled,[aria-disabled=true]')) return false
  let doc=this.ownerDocument
  // Inline same-origin frames use the outer page's mouse coordinates.
  const path=[]
  for(let w=doc.defaultView;w!==window && w.frameElement;w=w.parent) path.unshift(w.frameElement)
  for(const frame of path){
    if(frame.ownerDocument.elementFromPoint(x,y)!==frame)return false
    const box=frame.getBoundingClientRect()
    x-=box.left+frame.clientLeft; y-=box.top+frame.clientTop
  }
  const hit=this.getRootNode().elementFromPoint(x,y)
  return !!hit && this.contains(hit)
 }`, x, y)
	if err != nil {
		return false, err
	}
	return r.Value.Bool(), nil
}

// Observe the trusted click in the target document. Keep the listener local
// to this dispatch and remove it even when the mouse operation fails.
func observeDelivery(el *rod.Element) (func() error, error) {
	key := "__okoClick" + nonce()
	start, err := el.Eval(`function(key) {
      const controller = new AbortController();
      const state = this[key] = {hit:false, controller};
      this.ownerDocument.defaultView.addEventListener('click', event => {
        if(event.isTrusted && event.composedPath().includes(this)) state.hit = true;
      }, {capture:true, signal:controller.signal});
      return performance.timeOrigin;
    }`, key)
	if err != nil {
		return nil, err
	}
	return func() error {
		r, err := el.Eval(`function(key) {
          const state=this[key];
          state?.controller.abort();
          delete this[key];
          return !!state?.hit;
        }`, key)
		if err != nil {
			// A navigation invalidates the element handle, even on reload.
			// Accept this only when we can identify a different document.
			now, e := el.Page().Eval(`()=>performance.timeOrigin`)
			if e == nil && now.Value.Num() != start.Value.Num() {
				return nil
			}
			return err
		}
		if !r.Value.Bool() {
			return errors.New("no click observed on the intended target")
		}
		return nil
	}, nil
}

package cmd

import (
	"encoding/json"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/proto"
)

// Input on a tab the user handed over in the oko extension. The extension
// takes no raw Input.* there: a raw event names only a point, and Chrome sends
// it into whatever frame is there, a frame of another site included. oko's
// click, hover, type, fill and press name the element instead, through the
// extension's Oko.* methods; the extension finds it in the tab's top document
// from a world of its own, refuses one inside any frame, and sends the input
// itself (extension/background.js, okoInput). Tabs oko opened itself, and any
// tab of a Chrome oko launched, take raw input as before.

// bound reports whether p is such a tab.
func (s *session) bound(p *rod.Page) bool {
	if !s.prof.State.Extension {
		return false
	}
	s.mu.Lock()
	v, ok := s.boundTabs[p.TargetID]
	s.mu.Unlock()
	if ok {
		return v
	}
	var r struct {
		Bound bool `json:"bound"`
	}
	b, err := okoCall(p, "Oko.bound", struct{}{})
	v = err == nil && json.Unmarshal(b, &r) == nil && r.Bound
	s.mu.Lock()
	if s.boundTabs == nil {
		s.boundTabs = map[proto.TargetTargetID]bool{}
	}
	s.boundTabs[p.TargetID] = v
	s.mu.Unlock()
	return v
}

func okoCall(p *rod.Page, method string, params interface{}) ([]byte, error) {
	return p.Call(p.GetContext(), string(p.SessionID), method, params)
}

func backendNode(el *rod.Element) (proto.DOMBackendNodeID, error) {
	n, err := el.Describe(0, false)
	if err != nil {
		return 0, err
	}
	return n.BackendNodeID, nil
}

// boundClick clicks el n times with btn, in the middle of its visible part
// or at the fractions at of its box.
func boundClick(p *rod.Page, el *rod.Element, btn proto.InputMouseButton, n int, at *[2]float64) error {
	return boundMouse(p, "Oko.click", el, btn, n, at)
}

func boundHover(p *rod.Page, el *rod.Element) error {
	return boundMouse(p, "Oko.hover", el, "", 0, nil)
}

func boundMouse(p *rod.Page, method string, el *rod.Element, btn proto.InputMouseButton, n int, at *[2]float64) error {
	id, err := backendNode(el)
	if err != nil {
		return err
	}
	params := map[string]interface{}{"backendNodeId": id}
	if btn != "" {
		params["button"], params["clickCount"] = btn, n
	}
	if at != nil {
		params["at"] = []float64{at[0], at[1]}
	}
	_, err = okoCall(p, method, params)
	return err
}

// boundText inserts text while el (or, when nil, the page and no frame)
// holds keyboard focus.
func boundText(p *rod.Page, el *rod.Element, text string) error {
	params := map[string]interface{}{"text": text}
	if el != nil {
		id, err := backendNode(el)
		if err != nil {
			return err
		}
		params["backendNodeId"] = id
	}
	_, err := okoCall(p, "Oko.insertText", params)
	return err
}

// pressKeys holds mods down, types keys and lets the mods go, like rod's
// KeyActions; on a bound tab through Oko.key, while el (or, when nil, the
// page and no frame) holds keyboard focus.
func (s *session) pressKeys(p *rod.Page, el *rod.Element, mods, keys []input.Key) error {
	if err := checkFocus(el); err != nil {
		return err
	}
	if !s.bound(p) {
		ka := p.KeyActions()
		if len(mods) > 0 {
			ka = ka.Press(mods...)
		}
		ka = ka.Type(keys...)
		if len(mods) > 0 {
			ka = ka.Release(mods...)
		}
		return ka.Do()
	}
	var node proto.DOMBackendNodeID
	if el != nil {
		id, err := backendNode(el)
		if err != nil {
			return err
		}
		node = id
	}
	type okoKey struct {
		*proto.InputDispatchKeyEvent
		BackendNodeID proto.DOMBackendNodeID `json:"backendNodeId,omitempty"`
	}
	mask := 0
	send := func(k input.Key, t proto.InputDispatchKeyEventType) error {
		_, err := okoCall(p, "Oko.key", okoKey{k.Encode(t, mask), node})
		return err
	}
	for _, m := range mods {
		mask |= m.Modifier()
		if err := send(m, proto.InputDispatchKeyEventTypeKeyDown); err != nil {
			return err
		}
	}
	for _, k := range keys {
		if err := send(k, proto.InputDispatchKeyEventTypeKeyDown); err != nil {
			return err
		}
		if err := send(k, proto.InputDispatchKeyEventTypeKeyUp); err != nil {
			return err
		}
	}
	for i := len(mods) - 1; i >= 0; i-- {
		mask &^= mods[i].Modifier()
		if err := send(mods[i], proto.InputDispatchKeyEventTypeKeyUp); err != nil {
			return err
		}
	}
	return nil
}

// insertText types text at the focus: on a bound tab only while el (or, when
// nil, the page and no frame) holds it.
func (s *session) insertText(p *rod.Page, el *rod.Element, text string) error {
	if err := checkFocus(el); err != nil {
		return err
	}
	if s.bound(p) {
		return boundText(p, el, text)
	}
	return p.InsertText(text)
}

package bridge

import (
	"testing"
	"time"
)

// TestNextSessionWaitsForCleanup: a command that attaches while the previous
// one is still being cleaned up must not have its Page events switched off by
// that cleanup: it would miss dialogs and page loads, and hang.
func TestNextSessionWaitsForCleanup(t *testing.T) {
	b := newTestBridge(t)
	e := paired(t, b)
	e.mu.Lock()
	e.answer = func(r extReq) (interface{}, string) {
		if r.Method == "Network.disable" {
			time.Sleep(150 * time.Millisecond)
		}
		return map[string]interface{}{}, ""
	}
	e.mu.Unlock()
	e.tabs(t, false, Tab{TabID: 7, TargetID: "T7", URL: "https://a.example/", Title: "A"})
	waitUntil(t, func() bool { return b.srv.Status(DefaultName).Connected && len(b.srv.Status(DefaultName).Tabs) == 1 })
	attach := func(c *cdpConn) string {
		r, err := c.call(t, "", "Target.attachToTarget", map[string]interface{}{"targetId": "T7", "flatten": true})
		if err != nil {
			t.Fatal(err)
		}
		return r["sessionId"].(string)
	}
	one, two := dialCDP(t, b), dialCDP(t, b)
	sid := attach(one)
	go func() { _, _ = one.call(t, "", "Target.detachFromTarget", map[string]interface{}{"sessionId": sid}) }()
	waitUntil(t, func() bool { return len(e.seen("Network.disable")) == 1 })
	if _, err := two.call(t, attach(two), "Page.enable", nil); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	off, on := -1, -1
	for i, r := range e.ops {
		switch r.Method {
		case "Page.disable":
			off = i
		case "Page.enable":
			on = i
		}
	}
	if off < 0 || on < off {
		t.Fatalf("Page.enable of the next command came at %d, the old cleanup's Page.disable at %d", on, off)
	}
}

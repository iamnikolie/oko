package bridge

import (
	"context"
	"strings"
	"testing"

	"github.com/go-rod/rod/lib/cdp"
)

// pairAs pairs install for oko profile name and serves it.
func pairAs(t *testing.T, b *testBridge, name, install string) (*fakeExt, []byte) {
	t.Helper()
	code, err := b.srv.pair.NewCode(name)
	if err != nil {
		t.Fatal(err)
	}
	key, e, _, err := extPairAs(t, b, testOrigin, code, install)
	if err != nil {
		t.Fatal(err)
	}
	go e.serve()
	waitUntil(t, func() bool { return b.srv.Status(name).Connected })
	return e, key
}

func dialCDPFor(t *testing.T, b *testBridge, name string) *cdp.Client {
	t.Helper()
	c := b.client()
	c.Profile = name
	u, err := c.CDPURL(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cc, err := cdp.StartWithURL(context.Background(), u, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range cc.Event() {
		}
	}()
	return cc
}

func targetURLs(t *testing.T, c *cdp.Client) string {
	t.Helper()
	raw, err := c.Call(context.Background(), "", "Target.getTargets", nil)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestTwoChromeProfiles: the same extension in two Chrome profiles (one
// origin, two installs) is paired for two oko profiles; both links stay up at
// once, and each oko profile sees and drives only its own Chrome profile.
func TestTwoChromeProfiles(t *testing.T) {
	b := newTestBridge(t)
	mine, _ := pairAs(t, b, "mine", installA)
	work, workKey := pairAs(t, b, "work", installB)
	if !b.srv.Status("mine").Connected || !b.srv.Status("work").Connected {
		t.Fatal("pairing the second Chrome profile took the first one's link")
	}
	mine.tabs(t, false, Tab{TabID: 1, TargetID: "MINE01", URL: "https://mine.example/", Title: "Mine"})
	work.tabs(t, false, Tab{TabID: 2, TargetID: "WORK02", URL: "https://work.example/", Title: "Work"})
	waitUntil(t, func() bool { return b.srv.Status("mine").Ready && b.srv.Status("work").Ready })

	cm, cw := dialCDPFor(t, b, "mine"), dialCDPFor(t, b, "work")
	if got := targetURLs(t, cm); !strings.Contains(got, "mine.example") || strings.Contains(got, "work.example") {
		t.Fatalf("-p mine sees: %s", got)
	}
	if got := targetURLs(t, cw); !strings.Contains(got, "work.example") || strings.Contains(got, "mine.example") {
		t.Fatalf("-p work sees: %s", got)
	}
	if _, err := cw.Call(context.Background(), "", "Target.attachToTarget", map[string]interface{}{"targetId": "MINE01", "flatten": true}); err == nil {
		t.Fatal("-p work attached to a tab of the other Chrome profile")
	}
	raw, err := cw.Call(context.Background(), "", "Target.attachToTarget", map[string]interface{}{"targetId": "WORK02", "flatten": true})
	if err != nil {
		t.Fatal(err)
	}
	sid := strings.Split(strings.Split(string(raw), `"sessionId":"`)[1], `"`)[0]
	if _, err := cw.Call(context.Background(), sid, "Runtime.evaluate", map[string]string{"expression": "1"}); err != nil {
		t.Fatal(err)
	}
	if got := mine.seen("Runtime.evaluate"); len(got) != 0 {
		t.Fatalf("a -p work command reached the other Chrome profile: %+v", got)
	}
	if ops := work.seen("Runtime.evaluate"); len(ops) != 1 || ops[0].TabID != 2 {
		t.Fatalf("-p work command: %+v", ops)
	}

	// The second profile reconnecting does not take the first one's place.
	_ = work.ws.Close()
	waitUntil(t, func() bool { return !b.srv.Status("work").Connected })
	e, _, err := extHelloAs(t, b, testOrigin, workKey, installB)
	if err != nil {
		t.Fatal(err)
	}
	go e.serve()
	waitUntil(t, func() bool { return b.srv.Status("work").Connected })
	if !b.srv.Status("mine").Connected {
		t.Fatal("a reconnect of one Chrome profile dropped the other")
	}
	st := b.srv.Status("mine")
	if len(st.Links) != 2 || st.Links[0].Name != "mine" || st.Links[1].Name != "work" || !st.Links[1].Connected {
		t.Fatalf("links: %+v", st.Links)
	}

	// A third Chrome profile that is not paired is refused, by name.
	if _, r, err := extHelloAs(t, b, testOrigin, workKey, strings.Repeat("c", 32)); err == nil || !strings.Contains(r["reason"], "not paired with oko") {
		t.Fatalf("unpaired third profile: %v %v", r, err)
	}
	// Unpairing one leaves the other.
	c := b.client()
	c.Profile = "work"
	if err := c.Unpair(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { h := b.srv.hub("work"); h.mu.Lock(); defer h.mu.Unlock(); return h.ext == nil })
	if !b.srv.Status("mine").Connected {
		t.Fatal("unpairing work dropped mine")
	}
	// With one pairing left, any extension profile name reaches it.
	if st := b.srv.Status("work"); st.Profile != "mine" || !st.Connected {
		t.Fatalf("single pairing fallback: %+v", st)
	}
}

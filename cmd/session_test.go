package cmd

import (
	"strings"
	"testing"

	"github.com/go-rod/rod/lib/proto"
)

func TestMatchTabNeedsAFourCharPrefix(t *testing.T) {
	ts := []*proto.TargetTargetInfo{
		{TargetID: "ABCD1234EF"},
		{TargetID: "ZZZZ9999AA"},
	}
	for _, p := range []string{"", "a", "ab", "abc", "A"} {
		if tab, err := matchTab(ts, p); err == nil || tab != nil || !strings.Contains(err.Error(), "4") {
			t.Errorf("prefix %q: want a too-short error, got %v, %v", p, tab, err)
		}
	}
	// A single tab is no excuse for an empty prefix ($UNSET in a script).
	if _, err := matchTab(ts[:1], ""); err == nil {
		t.Error("empty prefix matched the only tab")
	}
	for p, want := range map[string]string{"abcd": "ABCD1234EF", "ABCD12": "ABCD1234EF", "zzzz9999aa": "ZZZZ9999AA"} {
		tab, err := matchTab(ts, p)
		if err != nil || string(tab.TargetID) != want {
			t.Errorf("prefix %q: got %v, %v; want %s", p, tab, err, want)
		}
	}
	if _, err := matchTab(ts, "nope"); err == nil {
		t.Error("unknown prefix matched")
	}
	dup := []*proto.TargetTargetInfo{{TargetID: "ABCD1111"}, {TargetID: "ABCD2222"}}
	if _, err := matchTab(dup, "abcd"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("want ambiguous, got %v", err)
	}
}

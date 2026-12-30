package cmd

import (
	"strings"
	"testing"
)

func TestIncomplete(t *testing.T) {
	long, mid, short := strings.Repeat("word ", 500), strings.Repeat("word ", 200), "Loading"
	for _, c := range []struct {
		name string
		f    inertFacts
		md   string
		tab  bool
	}{
		{"article", inertFacts{Scripts: 40}, long, false},
		{"short static page", inertFacts{}, short, false},
		{"empty app", inertFacts{Scripts: 3}, short, true},
		{"shell with a menu", inertFacts{Scripts: 9, Shell: true}, mid, true},
		{"skeleton rows", inertFacts{Scripts: 2, Busy: 4}, mid, true},
		{"asks for scripts", inertFacts{Scripts: 2, Noscript: "Please enable JavaScript to continue"}, mid, true},
		{"redirect stub", inertFacts{Refresh: true}, short, true},
		{"long page with a spinner", inertFacts{Scripts: 9, Busy: 1}, long, false},
	} {
		if got := c.f.incomplete(c.md); (got != "") != c.tab {
			t.Errorf("%s: %q", c.name, got)
		}
	}
	if n := words("[two words](https://x.y/a b) слово 12 | --- |"); n != 4 {
		t.Errorf("words = %d", n)
	}
}

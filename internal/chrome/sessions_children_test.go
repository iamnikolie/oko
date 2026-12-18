package chrome

import (
	"sort"
	"testing"
)

func TestChildrenListsNamedSessionsOfAParent(t *testing.T) {
	p := &Profile{Dir: t.TempDir()}
	for _, s := range []*Session{
		{Key: "agent-1", prof: p},
		{Key: "greben2", Parent: "agent-1", prof: p},
		{Key: "evdokimA", Parent: "agent-1", prof: p},
		{Key: "other", Parent: "agent-2", prof: p},
	} {
		if err := s.Save(); err != nil {
			t.Fatal(err)
		}
	}
	got := p.Children("agent-1")
	sort.Strings(got)
	if len(got) != 2 || got[0] != "evdokimA" || got[1] != "greben2" {
		t.Fatalf("Children(agent-1) = %v", got)
	}
	if got := p.Children(""); got != nil {
		t.Fatalf("Children(\"\") = %v", got)
	}
	if got := p.Children("nobody"); len(got) != 0 {
		t.Fatalf("Children(nobody) = %v", got)
	}
}

package cmd

import "testing"

func TestDialogAnswer(t *testing.T) {
	for _, c := range []struct {
		asked string
		ext   bool
		want  string
	}{
		{"", false, "accept"},
		{"", true, "dismiss"},
		{"accept", true, "accept"},
		{"dismiss", false, "dismiss"},
		{"accept", false, "accept"},
	} {
		if got := dialogAnswer(c.asked, c.ext); got != c.want {
			t.Errorf("dialogAnswer(%q, ext=%v) = %q, want %q", c.asked, c.ext, got, c.want)
		}
	}
}

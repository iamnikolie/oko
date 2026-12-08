package cmd

import (
	"strings"
	"testing"
)

// npx must fetch one exact lighthouse, and run it away from the caller's
// checkout, where a repo-local node_modules/.bin/lighthouse could win.
func TestLighthouseCommandPinnedAndIsolated(t *testing.T) {
	c := lighthouseCommand("http://a.test/", 9222, "/tmp/oko-lh-1/report", "/tmp/oko-lh-1", false)
	if c.Dir != "/tmp/oko-lh-1" {
		t.Fatalf("Dir = %q, want the temp dir", c.Dir)
	}
	args := strings.Join(c.Args, " ")
	if !strings.Contains(args, " lighthouse@"+lighthouseVersion+" ") {
		t.Fatalf("lighthouse is not pinned: %s", args)
	}
	if lighthouseVersion == "" || strings.ContainsAny(lighthouseVersion, "^~*xX><") || strings.Count(lighthouseVersion, ".") != 2 {
		t.Fatalf("lighthouseVersion %q is not an exact x.y.z", lighthouseVersion)
	}
	for _, a := range c.Args[1:] {
		if a == "lighthouse" {
			t.Fatalf("unpinned lighthouse in %s", args)
		}
	}
	if !strings.Contains(args, "--port=9222") || !strings.Contains(args, "--preset=desktop") {
		t.Fatalf("lost its flags: %s", args)
	}
	if m := lighthouseCommand("http://a.test/", 1, "/b", "/d", true); strings.Contains(strings.Join(m.Args, " "), "--preset") {
		t.Fatal("mobile still passes a preset")
	}
}

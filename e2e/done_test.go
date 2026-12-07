package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// 'oko done' closes the caller's tabs and keeps the browser while another
// session uses it; the last session's done (here through the SessionEnd
// hook, which hands the work to a detached oko) closes the browser.
func TestDone(t *testing.T) {
	p := []string{"-p", "done"}
	defer oko(t, append(p, "down")...)
	as := func(s string, args ...string) []string {
		return append([]string{"-p", "done", "--session", s}, args...)
	}
	must(t, oko(t, as("done-a", "up", "--headless")...), "started")
	oko(t, as("done-a", "open", base+"/form.html")...)
	oko(t, as("done-b", "open", base+"/form.html")...)

	must(t, oko(t, as("done-a", "done")...), "closed 1 tab(s)", "browser kept: another session uses it")
	must(t, oko(t, append(p, "status")...), "running")
	must(t, oko(t, as("done-b", "tabs")...), "form.html")

	cmdWithStdin(`{"session_id":"done-b"}`, "done", "--hook")
	waitStopped(t, p, 15*time.Second, "browser still running after the last session's done")
	must(t, oko(t, as("done-a", "done")...), "nothing open")
	// A session that never used oko: the hook does nothing.
	cmdWithStdin(`{"session_id":"never-used"}`, "done", "--hook")
}

// A browser that never answers is stopped again instead of being left
// behind, and 'oko down' stops one nobody recorded.
func TestStrayStopped(t *testing.T) {
	dir := t.TempDir()
	hang := filepath.Join(dir, "hang")
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module hang\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Hour) }\n"), 0o600)
	b := exec.Command("go", "build", "-o", hang, ".")
	b.Dir = dir
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build hang: %v\n%s", err, out)
	}
	t.Setenv("OKO_CHROME", hang)
	p := []string{"-p", "stray"}
	defer oko(t, append(p, "down")...)
	gone := func(why string) {
		t.Helper()
		for i := 0; exec.Command("pgrep", "-f", hang).Run() == nil; i++ {
			if i > 50 {
				t.Fatal(why)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	must(t, oko(t, append([]string{"!", "--timeout", "40s"}, append(p, "up", "--headless")...)...), "did not open its debugging port")
	gone("a browser that never answered was left running")

	m := regexp.MustCompile(`dir: (\S+)`).FindStringSubmatch(oko(t, append(p, "status")...))
	if m == nil {
		t.Fatal("no profile dir in status")
	}
	c := exec.Command(hang, "--user-data-dir="+m[1])
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = c.Wait() }()
	must(t, oko(t, append(p, "down")...), "stopped")
	gone("'oko down' left an unrecorded browser on the profile running")
}

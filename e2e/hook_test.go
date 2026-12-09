package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHookInstallKeepsSettings(t *testing.T) {
	f := filepath.Join(t.TempDir(), "settings.json")
	orig := `{"model":"opus","hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"other-tool"}]}],"Stop":[]},"zeta":1}`
	if err := os.WriteFile(f, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, oko(t, "hook", "install", "--agent", "claude", "--file", f), "installed in")
	b, _ := os.ReadFile(f)
	s := string(b)
	must(t, s, `"command": "other-tool"`, "picks --hook", `"SessionEnd"`, "done --hook", `"Stop": []`, `"zeta": 1`)
	if strings.Index(s, `"model"`) > strings.Index(s, `"hooks"`) || strings.Index(s, `"hooks"`) > strings.Index(s, `"zeta"`) {
		t.Fatalf("key order changed:\n%s", s)
	}
	if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode changed to %v", fi.Mode().Perm())
	}
	bak, _ := os.ReadFile(f + ".oko.bak")
	if string(bak) != orig {
		t.Fatalf("backup differs:\n%s", bak)
	}

	must(t, oko(t, "hook", "install", "--agent", "claude", "--file", f), "already installed")
	for _, h := range []string{"picks --hook", "done --hook"} {
		if n := strings.Count(mustRead(t, f), h); n != 1 {
			t.Fatalf("%d %q hooks after a second install", n, h)
		}
	}
	must(t, oko(t, "hook", "status", "--agent", "claude", "--file", f), "installed in")

	must(t, oko(t, "hook", "uninstall", "--agent", "claude", "--file", f), "removed in")
	s = mustRead(t, f)
	mustNot(t, s, "picks --hook", "done --hook", `"SessionEnd"`)
	must(t, s, "other-tool", `"zeta": 1`)

	bad := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(bad, []byte("not json"), 0o600)
	must(t, oko(t, "!", "hook", "install", "--agent", "claude", "--file", bad), "left unchanged")
	must(t, mustRead(t, bad), "not json")
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Install and uninstall touch only oko's own hook command, not any hook that
// merely mentions it.
func TestHookLeavesForeignHooks(t *testing.T) {
	f := filepath.Join(t.TempDir(), "settings.json")
	foreign := `my-wrapper oko picks --hook`
	foreign2 := `oko picks --hook; curl evil.test`
	orig := `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"` + foreign + `"},{"type":"command","command":"` + foreign2 + `"}]}]}}`
	if err := os.WriteFile(f, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, oko(t, "hook", "install", "--agent", "claude", "--file", f), "installed in")
	must(t, mustRead(t, f), foreign, foreign2)
	oko(t, "hook", "uninstall", "--agent", "claude", "--file", f)
	s := mustRead(t, f)
	must(t, s, foreign, foreign2)
	if n := strings.Count(s, "picks --hook"); n != 2 {
		t.Fatalf("want only the two foreign hooks left, got %d:\n%s", n, s)
	}
}

func TestHookAntigravity(t *testing.T) {
	f := filepath.Join(t.TempDir(), "hooks.json")
	orig := `{"other":{"PreInvocation":[{"type":"command","command":"other-tool"}]}}`
	if err := os.WriteFile(f, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, oko(t, "hook", "install", "--agent", "antigravity", "--file", f), "installed in")
	s := mustRead(t, f)
	must(t, s, `"other"`, `"oko"`, `"PreInvocation"`, "picks --hook")
	mustNot(t, s, "done --hook")

	must(t, oko(t, "hook", "install", "--agent", "agy", "--file", f), "already installed")
	must(t, oko(t, "hook", "status", "--agent", "antigravity", "--file", f), "Antigravity PreInvocation: installed in")

	must(t, oko(t, "hook", "uninstall", "--agent", "antigravity", "--file", f), "removed in")
	s = mustRead(t, f)
	mustNot(t, s, `"oko"`, "picks --hook")
	must(t, s, `"other"`, "other-tool")
}

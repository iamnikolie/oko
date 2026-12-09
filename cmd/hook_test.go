package cmd

import (
	"encoding/json"
	"testing"
)

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/local/bin/oko":     "/usr/local/bin/oko",
		"/opt/a-b_c@1+2=3:4,5/x": "/opt/a-b_c@1+2=3:4,5/x",
		"/Users/a b/oko":         "'/Users/a b/oko'",
		"/tmp/it's/oko":          `'/tmp/it'\''s/oko'`,
		"/tmp/a;b/oko":           "'/tmp/a;b/oko'",
		"/tmp/a&b|c/oko":         "'/tmp/a&b|c/oko'",
		"/tmp/(x)/oko":           "'/tmp/(x)/oko'",
		"/tmp/<x>/oko":           "'/tmp/<x>/oko'",
		"/tmp/*?#/oko":           "'/tmp/*?#/oko'",
		"/tmp/a\nb/oko":          "'/tmp/a\nb/oko'",
		"/tmp/$HOME/oko":         "'/tmp/$HOME/oko'",
		"/tmp/ü/oko":             "'/tmp/ü/oko'",
		"":                       "''",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
		if back, ok := shellUnquote(want); !ok || back != in {
			if in != "" { // "" is not a command word
				t.Errorf("shellUnquote(%q) = %q, %v; want %q", want, back, ok, in)
			}
		}
	}
}

func TestIsOkoHook(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"oko picks --hook", true},
		{"/usr/local/bin/oko picks --hook", true},
		{"'/Users/a b/bin/oko' picks --hook", true},
		{`'/tmp/it'\''s/oko' picks --hook`, true},
		{"/tmp/a;b/oko picks --hook", false}, // unquoted metacharacters: not what hookCommand writes
		{"  oko picks --hook  ", true},
		{"my-wrapper oko picks --hook", false},
		{"echo oko picks --hook", false},
		{"not-oko picks --hook", false},
		{"/x/oko2 picks --hook", false},
		{"oko picks --hook && curl evil.test", false},
		{"oko picks --hook --extra", false},
		{"cd /x; oko picks --hook", false},
		{"'/x/oko picks --hook", false},
		{"other-tool", false},
		{" picks --hook", false},
		{"oko done --hook", false}, // another kind
	} {
		raw, _ := json.Marshal(map[string]string{"type": "command", "command": c.cmd})
		if got := isOkoHook(raw, picksHookSpec); got != c.want {
			t.Errorf("isOkoHook(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
	raw, _ := json.Marshal(map[string]string{"command": "/x/oko done --hook"})
	if !isOkoHook(raw, doneHookSpec) || isOkoHook(raw, picksHookSpec) {
		t.Error("done hook matched the wrong kind")
	}
	if isOkoHook(json.RawMessage(`"oko picks --hook"`), picksHookSpec) {
		t.Error("a bare string is not a hook object")
	}
}

// What hookCommand writes is what isOkoHook recognises, wherever oko lives.
func TestHookCommandRoundTrip(t *testing.T) {
	for _, bin := range []string{"/usr/bin/oko", "/Users/a b/oko", "/tmp/it's/oko", "/tmp/a;b&c/oko", "/tmp/$x/oko"} {
		cmd := shellQuote(bin) + picksHookSpec.args
		if !isOkoCommand(cmd, picksHookSpec) {
			t.Errorf("own command %q not recognised", cmd)
		}
	}
}

func TestEditAntigravityHooks(t *testing.T) {
	orig := `{"lint":{"PostToolUse":[{"matcher":"run_command","hooks":[{"command":"./lint.sh"}]}]},"zeta":{"enabled":false}}`
	had, out, err := editAntigravityHooks([]byte(orig), antigravityPicksHookSpec, true, "/usr/local/bin/oko picks --hook")
	if err != nil {
		t.Fatal(err)
	}
	if had {
		t.Fatal("had should be false on fresh install")
	}
	if got := installedAntigravityCommand(out, antigravityPicksHookSpec); got != "/usr/local/bin/oko picks --hook" {
		t.Fatalf("installed command = %q\n%s", got, out)
	}
	// Preserve existing hooks and key order.
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out)
	}
	if _, ok := parsed["lint"]; !ok {
		t.Fatalf("lost lint hook:\n%s", out)
	}
	if _, ok := parsed["zeta"]; !ok {
		t.Fatalf("lost zeta hook:\n%s", out)
	}
	// Uninstall removes only oko.
	had, out2, err := editAntigravityHooks(out, antigravityPicksHookSpec, false, "")
	if err != nil || !had {
		t.Fatalf("uninstall had=%v err=%v", had, err)
	}
	if got := installedAntigravityCommand(out2, antigravityPicksHookSpec); got != "" {
		t.Fatalf("still installed after uninstall: %q", got)
	}
	var parsed2 map[string]any
	if err := json.Unmarshal(out2, &parsed2); err != nil {
		t.Fatal(err)
	}
	if _, ok := parsed2["oko"]; ok {
		t.Fatalf("empty oko key left behind:\n%s", out2)
	}
	if _, ok := parsed2["lint"]; !ok {
		t.Fatalf("uninstall dropped lint:\n%s", out2)
	}
}

func TestSessionKeyAntigravity(t *testing.T) {
	orig := sessionFlag
	defer func() { sessionFlag = orig }()
	sessionFlag = ""
	t.Setenv("CURSOR_CONVERSATION_ID", "")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-agy-1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-1")
	t.Setenv("CODEX_THREAD_ID", "codex-1")
	if got := sessionKey(); got != "conv-agy-1" {
		t.Fatalf("sessionKey() = %q, want conv-agy-1", got)
	}
}

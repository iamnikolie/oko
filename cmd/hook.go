package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// 'oko hook' wires oko into the agents' hooks: 'oko picks --hook' on
// UserPromptSubmit (Claude Code and Codex), and 'oko done --hook' on
// SessionEnd (Claude Code; Codex has no session-end hook), which closes what a
// finished session left open. Claude Code (settings.json) and Codex
// (hooks.json) share the hook format.
// Edits keep everything else in the file as it was: other keys keep their
// order, other hooks stay, and the old file is kept as <file>.oko.bak.

// hookSpec is one hook oko installs: its command is the oko binary followed by
// exactly args.
type hookSpec struct {
	event   string // hooks.<event>
	args    string // appended to the oko binary
	timeout string // seconds
}

var (
	picksHookSpec = hookSpec{"UserPromptSubmit", " picks --hook", "5"}
	doneHookSpec  = hookSpec{"SessionEnd", " done --hook", "5"}
)

// specsFor lists the hooks an agent gets.
func specsFor(agent string) []hookSpec {
	if agent == "claude" {
		return []hookSpec{picksHookSpec, doneHookSpec}
	}
	return []hookSpec{picksHookSpec}
}

var (
	hookAgents  string
	hookProject bool
	hookFile    string
	hookDryRun  bool
)

type hookTarget struct {
	agent string // "claude" or "codex"
	path  string
}

func (t hookTarget) label() string {
	if t.agent == "claude" {
		return "Claude Code"
	}
	return "Codex"
}

func claudeDir() string {
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		return v
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude")
}

func codexDir() string {
	if v := os.Getenv("CODEX_HOME"); v != "" {
		return v
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".codex")
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// hookTargets resolves which files to edit: --agent (default: every agent
// whose config dir exists), user-wide or --project, or one --file.
func hookTargets() ([]hookTarget, error) {
	var agents []string
	if hookAgents != "" {
		for _, a := range strings.Split(hookAgents, ",") {
			a = strings.TrimSpace(strings.ToLower(a))
			switch a {
			case "claude", "claude-code":
				agents = append(agents, "claude")
			case "codex":
				agents = append(agents, "codex")
			case "all":
				agents = append(agents, "claude", "codex")
			default:
				return nil, fmt.Errorf("unknown agent %q (claude, codex, all)", a)
			}
		}
	} else if hookFile != "" {
		return nil, errors.New("--file needs --agent claude or --agent codex (the file's format)")
	} else if hookProject {
		agents = []string{"claude", "codex"}
	} else {
		if dirExists(claudeDir()) {
			agents = append(agents, "claude")
		}
		if dirExists(codexDir()) {
			agents = append(agents, "codex")
		}
		if len(agents) == 0 {
			return nil, fmt.Errorf("found neither %s nor %s; pass --agent claude or --agent codex", claudeDir(), codexDir())
		}
	}
	if hookFile != "" {
		if len(agents) != 1 {
			return nil, errors.New("--file takes exactly one --agent")
		}
		return []hookTarget{{agents[0], hookFile}}, nil
	}
	var out []hookTarget
	seen := map[string]bool{}
	for _, a := range agents {
		if seen[a] {
			continue
		}
		seen[a] = true
		var p string
		switch {
		case a == "claude" && hookProject:
			p = filepath.Join(".claude", "settings.json")
		case a == "claude":
			p = filepath.Join(claudeDir(), "settings.json")
		case hookProject:
			p = filepath.Join(".codex", "hooks.json")
		default:
			p = filepath.Join(codexDir(), "hooks.json")
		}
		out = append(out, hookTarget{a, p})
	}
	return out, nil
}

// hookCommand is the command a hook runs: the oko on PATH when that is
// this binary (a stable path that survives upgrades), else this binary.
func hookCommand(h hookSpec) string {
	bin := "oko"
	self, err := os.Executable()
	if err == nil {
		if real, err := filepath.EvalSymlinks(self); err == nil {
			self = real
		}
		bin = self
		if p, err := exec.LookPath("oko"); err == nil {
			if abs, err := filepath.Abs(p); err == nil {
				if real, err := filepath.EvalSymlinks(abs); err == nil && real == self {
					bin = abs
				}
			}
		}
	}
	return shellQuote(bin) + h.args
}

// shellQuote leaves a word as is when every character is safe in a shell, and
// single-quotes it otherwise (so ; & | ( ) < > * ? # newline and the rest are
// all inert).
func shellQuote(s string) string {
	safe := s != ""
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_@%+=:,./-", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellUnquote undoes shellQuote: one word, either bare and safe or made of
// single-quoted runs joined by \'.
func shellUnquote(w string) (string, bool) {
	if w == "" {
		return "", false
	}
	if w[0] != '\'' {
		return w, shellQuote(w) == w
	}
	var b strings.Builder
	for i := 0; i < len(w); {
		if strings.HasPrefix(w[i:], `\'`) {
			b.WriteByte('\'')
			i += 2
			continue
		}
		if w[i] != '\'' {
			return "", false
		}
		end := strings.IndexByte(w[i+1:], '\'')
		if end < 0 {
			return "", false
		}
		b.WriteString(w[i+1 : i+1+end])
		i += end + 2
	}
	return b.String(), true
}

// isOkoCommand reports whether command is oko's own hook command of that kind:
// one word that is an oko binary (any path, bare or quoted as hookCommand
// quotes it) followed by exactly the hook's arguments. A foreign hook that only
// mentions oko, wraps it or chains more after it is not.
func isOkoCommand(command string, spec hookSpec) bool {
	bin, ok := strings.CutSuffix(strings.TrimSpace(command), spec.args)
	if !ok {
		return false
	}
	path, ok := shellUnquote(bin)
	return ok && filepath.Base(path) == "oko"
}

// ---- order-preserving JSON object edits

type jsonKV struct {
	k string
	v json.RawMessage
}

func parseObject(b []byte) ([]jsonKV, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("not a JSON object")
	}
	var out []jsonKV
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		out = append(out, jsonKV{kt.(string), raw})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return out, nil
}

func encodeObject(kvs []jsonKV) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, kv := range kvs {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(kv.k)
		b.Write(k)
		b.WriteByte(':')
		b.Write(kv.v)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func getKey(kvs []jsonKV, k string) (json.RawMessage, int) {
	for i, kv := range kvs {
		if kv.k == k {
			return kv.v, i
		}
	}
	return nil, -1
}

// setKey replaces k, or appends it; a nil value removes it.
func setKey(kvs []jsonKV, k string, v json.RawMessage) []jsonKV {
	_, i := getKey(kvs, k)
	switch {
	case i >= 0 && v == nil:
		return append(kvs[:i], kvs[i+1:]...)
	case i >= 0:
		kvs[i].v = v
		return kvs
	case v != nil:
		return append(kvs, jsonKV{k, v})
	}
	return kvs
}

func isOkoHook(raw json.RawMessage, spec hookSpec) bool {
	var h struct {
		Command string `json:"command"`
	}
	return json.Unmarshal(raw, &h) == nil && isOkoCommand(h.Command, spec)
}

// editHooks rewrites the file's hooks.<spec.event>: drops every oko hook of
// that kind, then (install) appends one group with cmd. It reports whether an
// oko hook was there and the new file content.
func editHooks(content []byte, spec hookSpec, install bool, cmd string) (had bool, out []byte, err error) {
	top, err := parseObject(content)
	if err != nil {
		return false, nil, err
	}
	hooksRaw, _ := getKey(top, "hooks")
	hooks, err := parseObject(hooksRaw)
	if err != nil {
		return false, nil, fmt.Errorf("\"hooks\": %w", err)
	}
	upsRaw, _ := getKey(hooks, spec.event)
	var groups []json.RawMessage
	if len(upsRaw) > 0 {
		if err := json.Unmarshal(upsRaw, &groups); err != nil {
			return false, nil, fmt.Errorf("\"hooks.%s\" is not a list: %w", spec.event, err)
		}
	}
	var kept []json.RawMessage
	for _, g := range groups {
		obj, err := parseObject(g)
		if err != nil {
			kept = append(kept, g)
			continue
		}
		hsRaw, _ := getKey(obj, "hooks")
		var hs []json.RawMessage
		if json.Unmarshal(hsRaw, &hs) != nil {
			kept = append(kept, g)
			continue
		}
		var keep []json.RawMessage
		for _, h := range hs {
			if isOkoHook(h, spec) {
				had = true
				continue
			}
			keep = append(keep, h)
		}
		if len(keep) == len(hs) {
			kept = append(kept, g)
			continue
		}
		if len(keep) == 0 {
			continue // the group held only oko
		}
		b, _ := json.Marshal(keep)
		kept = append(kept, encodeObject(setKey(obj, "hooks", b)))
	}
	if install {
		c, _ := json.Marshal(cmd)
		h := encodeObject([]jsonKV{{"type", json.RawMessage(`"command"`)}, {"command", c}, {"timeout", json.RawMessage(spec.timeout)}})
		g := encodeObject([]jsonKV{{"hooks", json.RawMessage("[" + string(h) + "]")}})
		kept = append(kept, g)
	}
	if len(kept) == 0 {
		hooks = setKey(hooks, spec.event, nil)
	} else {
		b, _ := json.Marshal(kept)
		hooks = setKey(hooks, spec.event, b)
	}
	if len(hooks) == 0 {
		top = setKey(top, "hooks", nil)
	} else {
		top = setKey(top, "hooks", encodeObject(hooks))
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, encodeObject(top), "", "  "); err != nil {
		return had, nil, err
	}
	pretty.WriteByte('\n')
	return had, pretty.Bytes(), nil
}

// installedCommand returns the oko hook command of that kind in a file, or "".
func installedCommand(content []byte, spec hookSpec) string {
	var f struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if json.Unmarshal(content, &f) != nil {
		return ""
	}
	for _, g := range f.Hooks[spec.event] {
		for _, h := range g.Hooks {
			if isOkoCommand(h.Command, spec) {
				return h.Command
			}
		}
	}
	return ""
}

func writeHookFile(path string, old, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
		if err := os.WriteFile(path+".oko.bak", old, mode); err != nil {
			return err
		}
	}
	tmp := path + ".oko.tmp"
	if err := os.WriteFile(tmp, content, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func hookEdit(install bool) error {
	targets, err := hookTargets()
	if err != nil {
		return err
	}
	for _, t := range targets {
		old, err := os.ReadFile(t.path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		// Every hook of the agent is applied to one content, written once.
		out := old
		var done []string
		for _, spec := range specsFor(t.agent) {
			cmd := hookCommand(spec)
			cur := installedCommand(out, spec)
			if (install && cur == cmd) || (!install && cur == "") {
				continue
			}
			_, next, err := editHooks(out, spec, install, cmd)
			if err != nil {
				return fmt.Errorf("%s: %s: %w (left unchanged)", t.label(), t.path, err)
			}
			out = next
			verb := "installed"
			if !install {
				verb = "removed"
			} else if cur != "" {
				verb = "updated"
			}
			done = append(done, spec.event+" "+verb)
		}
		if len(done) == 0 {
			state := "already installed"
			if !install {
				state = "not installed"
			}
			fmt.Fprintf(stdout, "%s: %s in %s\n", t.label(), state, t.path)
			continue
		}
		if hookDryRun {
			fmt.Fprintf(stdout, "%s: would be %s in %s:\n%s", t.label(), strings.Join(done, ", "), t.path, out)
			continue
		}
		if err := writeHookFile(t.path, old, out); err != nil {
			return err
		}
		note := ""
		if len(old) > 0 {
			note = " (previous file: " + t.path + ".oko.bak)"
		}
		fmt.Fprintf(stdout, "%s: %s in %s%s\n", t.label(), strings.Join(done, ", "), t.path, note)
		if install && t.agent == "codex" {
			fmt.Fprintln(stdout, "  Codex runs new hooks only once trusted: open /hooks in Codex and trust it.")
		}
		if install && t.agent == "claude" {
			fmt.Fprintln(stdout, "  Takes effect in new Claude Code sessions (or after /hooks in a running one).")
		}
	}
	return nil
}

var hookCmd = &cobra.Command{
	Use:   "hook [install|uninstall|status]",
	Short: "Put oko's hooks into Claude Code / Codex: browser picks join your next message, a finished session closes its tabs",
	Long: "Installs the UserPromptSubmit hook that hands the agent whatever you picked in\n" +
		"the browser (Alt+P) since your last message, and (Claude Code) the SessionEnd hook\n" +
		"'oko done --hook' that closes a finished session's tabs, and its browser when\n" +
		"nobody else uses it. Default: user-wide, for every agent\n" +
		"whose config dir exists ($CLAUDE_CONFIG_DIR or ~/.claude/settings.json,\n" +
		"$CODEX_HOME or ~/.codex/hooks.json). Other settings and hooks are kept; the\n" +
		"previous file is saved as <file>.oko.bak. Running it again changes nothing.",
	Args:      cobra.MaximumNArgs(1),
	ValidArgs: []string{"install", "uninstall", "status"},
	RunE: func(cmd *cobra.Command, args []string) error {
		what := "status"
		if len(args) == 1 {
			what = args[0]
		}
		switch what {
		case "install":
			return hookEdit(true)
		case "uninstall", "remove":
			return hookEdit(false)
		case "status":
			targets, err := hookTargets()
			if err != nil {
				return err
			}
			for _, t := range targets {
				b, _ := os.ReadFile(t.path)
				for _, spec := range specsFor(t.agent) {
					if c := installedCommand(b, spec); c != "" {
						fmt.Fprintf(stdout, "%s %s: installed in %s (%s)\n", t.label(), spec.event, t.path, c)
					} else {
						fmt.Fprintf(stdout, "%s %s: not installed (%s); 'oko hook install'\n", t.label(), spec.event, t.path)
					}
				}
			}
			return nil
		}
		return fmt.Errorf("unknown %q: use install, uninstall or status", what)
	},
}

func init() {
	f := hookCmd.Flags()
	f.StringVar(&hookAgents, "agent", "", "claude, codex or all (default: every agent whose config dir exists)")
	f.BoolVar(&hookProject, "project", false, "this project only: ./.claude/settings.json, ./.codex/hooks.json")
	f.StringVar(&hookFile, "file", "", "edit this settings/hooks file instead (with one --agent)")
	f.BoolVar(&hookDryRun, "dry-run", false, "print the resulting file instead of writing it")
	rootCmd.AddCommand(hookCmd)
}

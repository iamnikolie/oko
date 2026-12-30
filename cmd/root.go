package cmd

import (
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/spf13/cobra"
)

// version is stamped at link time (-X github.com/iamnikolie/oko/cmd.version=…).
var version = "dev"

func buildVersion() string {
	v := version
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				rev := s.Value
				if len(rev) > 12 {
					rev = rev[:12]
				}
				v += " (" + rev + ")"
			}
		}
	}
	return v
}

var (
	profileName  string
	tabFlag      string
	sessionFlag  string
	jsonOutput   bool
	jsonWritten  bool
	timeout      time.Duration
	dialogPolicy string
	dialogText   string
	forceFlag    bool
)

var (
	// Both go through stripCtl: a page must not repaint the agent's terminal.
	stdout io.Writer = cleanWriter{os.Stdout}
	stderr io.Writer = cleanWriter{os.Stderr}
)

var rootCmd = &cobra.Command{
	Use:   "oko",
	Short: "Drive a dedicated Chrome from the shell — built for coding agents",
	Long: "oko — browser CLI for agents.\n\n" +
		"Each command attaches to a dedicated Chrome (own profile, own debugging port),\n" +
		"runs its steps and exits. The browser is started on first use and keeps its\n" +
		"logins between runs. Run 'oko skill' for the full agent reference.",
	SilenceUsage:  true,
	SilenceErrors: true,
}

func Execute() {
	rootCmd.Version = buildVersion()
	if err := rootCmd.Execute(); err != nil {
		if jsonOutput && !jsonWritten {
			_ = printJSON(map[string]string{"error": err.Error()})
		}
		fmt.Fprintln(stderr, "oko:", err)
		os.Exit(1)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// dialogAnswer is the dialog policy for a profile: what the caller asked for
// (--dialog, $OKO_DIALOG), else accept in oko's own browser and dismiss on an
// extension profile, which is the user's own Chrome: a page's "delete?" is not
// confirmed behind their back.
func dialogAnswer(asked string, extension bool) string {
	if asked != "" {
		return asked
	}
	if extension {
		return "dismiss"
	}
	return "accept"
}

// sessionKey names the caller: its current tab and the tabs it owns are
// kept apart from other callers on the same profile.
func sessionKey() string {
	if sessionFlag != "" {
		return sessionFlag
	}
	return agentSessionKey()
}

// agentSessionKey is the agent session the command runs in, from the
// environment the agent sets, whatever --session says; "default" outside one.
func agentSessionKey() string {
	// Cursor's agent exports this in every shell command, per chat; it equals
	// its hooks' conversation_id. Checked first: a Cursor agent started from a
	// Claude Code shell inherits CLAUDE_CODE_SESSION_ID, and Cursor's id is the
	// more specific one.
	if v := os.Getenv("CURSOR_CONVERSATION_ID"); v != "" {
		return v
	}
	// Antigravity exports this in every shell command, per conversation; it
	// matches its hooks' conversationId.
	if v := os.Getenv("ANTIGRAVITY_CONVERSATION_ID"); v != "" {
		return v
	}
	if v := os.Getenv("CLAUDE_CODE_SESSION_ID"); v != "" {
		return v
	}
	// Codex sets this in its shell commands; it matches its hooks' session_id.
	if v := os.Getenv("CODEX_THREAD_ID"); v != "" {
		return v
	}
	return "default"
}

// seconds is a duration flag that also takes a bare number of seconds.
type seconds time.Duration

func (d *seconds) String() string { return time.Duration(*d).String() }
func (d *seconds) Type() string   { return "duration" }
func (d *seconds) Set(v string) error {
	if n, err := strconv.ParseUint(v, 10, 31); err == nil {
		*d = seconds(time.Duration(n) * time.Second)
		return nil
	}
	t, err := time.ParseDuration(v)
	*d = seconds(t)
	return err
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print the oko version",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		fmt.Fprintln(stdout, "oko version "+buildVersion())
		return nil
	},
}

func init() {
	rootCmd.AddCommand(versionCmd)
	pf := rootCmd.PersistentFlags()
	pf.StringVarP(&profileName, "profile", "p", envOr("OKO_PROFILE", "default"), "browser profile (own Chrome, logins and port) [$OKO_PROFILE]")
	pf.StringVarP(&tabFlag, "tab", "t", os.Getenv("OKO_TAB"), "tab id prefix (at least 4 characters) to act on instead of the current tab [$OKO_TAB]")
	pf.StringVar(&sessionFlag, "session", os.Getenv("OKO_SESSION"), "caller identity owning a current tab; default $CURSOR_CONVERSATION_ID, $ANTIGRAVITY_CONVERSATION_ID, $CLAUDE_CODE_SESSION_ID or $CODEX_THREAD_ID, else shared 'default' [$OKO_SESSION]")
	pf.BoolVar(&jsonOutput, "json", false, "JSON output")
	timeout = 20 * time.Second
	pf.Var((*seconds)(&timeout), "timeout", "overall command timeout: 45s, 2m, or plain seconds")
	pf.StringVar(&dialogPolicy, "dialog", os.Getenv("OKO_DIALOG"), "answer confirm/prompt/beforeunload dialogs: accept or dismiss; default accept, dismiss on an extension profile [$OKO_DIALOG]")
	pf.StringVar(&dialogText, "prompt-text", "", "text to answer prompt() dialogs with")
	pf.BoolVar(&forceFlag, "force", false, "take a tab another session owns (open, close, revive), or act on a page whose origin changed since your last command")
	pf.BoolVar(&humanFlag, "human", os.Getenv("OKO_HUMAN") == "1", "human-like input: curved mouse moves, wheel scrolling, typing rhythm [$OKO_HUMAN=1]; 'oko up --human' makes it the profile default")
}

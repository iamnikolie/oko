package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

// 'oko done' is how a caller says it is finished with the browser: its tabs
// close, and the browser closes when no other session still uses it. The
// agents' session-end hook runs it ('oko hook install'), so a finished agent
// session leaves nothing open; the idle reaper stays as the fallback for a
// session that ended without its hook (killed, machine asleep).

var doneHook bool

var doneCmd = &cobra.Command{
	Use:   "done",
	Short: "Finish this session: close its tabs, and the browser when no other session uses it",
	Long: "Closes the tabs this session opened, in every profile, and forgets the session.\n" +
		"A profile's browser closes too when no other session ran a command there within\n" +
		"the idle limit, nobody has its window in front, and the limit is not 'off'.\n" +
		"Never starts a browser. The user's own Chrome (extension profiles) is left alone.\n" +
		"--hook: run as a Claude Code SessionEnd hook (session id from the hook JSON on\n" +
		"stdin); it returns at once and does the work in the background.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if doneHook {
			doneHookRun(os.Stdin)
			return nil
		}
		key := sessionKey()
		opened := false
		for _, name := range chrome.Profiles() {
			p, err := chrome.Load(name)
			if err != nil || p.State.Extension || !p.HasSession(key) {
				continue
			}
			opened = true
			fmt.Fprintf(stdout, "profile %s: %s\n", name, finishOn(p, key))
		}
		if !opened {
			fmt.Fprintln(stdout, "this session has nothing open")
		}
		return nil
	},
}

// finishOn closes the session's tabs on one profile, drops the session, and
// closes the browser when nobody else uses it. It returns what it did.
func finishOn(p *chrome.Profile, key string) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	me := p.Session(key)
	release, err := p.Use(ctx)
	if err != nil {
		me.Drop()
		return "session forgotten (" + err.Error() + ")"
	}
	ws, err := p.Endpoint(ctx)
	if err != nil {
		release()
		me.Drop()
		p.KillDir(2 * time.Second) // a start that hung is no browser anyone uses
		return "browser not running; session forgotten"
	}
	b := rod.New().ControlURL(ws).Context(ctx)
	closed := 0
	if b.Connect() == nil {
		cur := p.Current()
		for _, id := range me.Opened {
			if usedByOther(cur[id], key) {
				continue // another session made it its current tab
			}
			if _, err := (proto.TargetCloseTarget{TargetID: proto.TargetTargetID(id)}).Call(b); err == nil {
				closed++
			}
		}
	}
	clearSessionMocks(p, key)
	me.Drop()
	release()
	what := fmt.Sprintf("closed %d tab(s)", closed)
	// Closing the last tab ends a browser oko drives; then only its helpers
	// (watcher, relay, reaper) are left to stop.
	for i := 0; i < 10 && chromeThere(p); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if !chromeThere(p) {
		stopHelpers(p)
		return what + "; browser closed with its last tab"
	}

	// Another session counts while it could still keep the browser from
	// idling out: it ran a command within the idle limit.
	busy := func() bool { return p.ActiveSessions(p.IdleLimit()) > 0 }
	switch {
	case p.IdleLimit() == 0:
		return what + "; browser kept: idle limit is off"
	case busy():
		return what + "; browser kept: another session uses it"
	case p.Frontmost():
		return what + "; browser kept: its window is in front"
	}
	rel, ok := p.Exclusive()
	if !ok {
		return what + "; browser kept: a command is running on it"
	}
	defer rel()
	if busy() {
		return what + "; browser kept: another session uses it"
	}
	if _, err := stopBrowser(ctx, p); err != nil {
		return what + "; closing the browser failed: " + err.Error()
	}
	return what + "; browser closed"
}

func usedByOther(keys []string, me string) bool {
	for _, k := range keys {
		if k != me {
			return true
		}
	}
	return false
}

// doneHookRun is the SessionEnd hook: it hands the work to a detached
// 'oko done' so the agent exits at once, and does nothing at all for a
// session that never used oko. It never fails.
func doneHookRun(in io.Reader) {
	defer func() { _ = recover() }()
	var hook struct {
		SessionID      string `json:"session_id"`
		ConversationID string `json:"conversationId"`
	}
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
		b, _ := io.ReadAll(io.LimitReader(in, 1<<20))
		_ = json.Unmarshal(b, &hook)
	}
	key := strings.TrimSpace(hook.SessionID)
	if key == "" {
		key = strings.TrimSpace(hook.ConversationID)
	}
	if key == "" {
		return
	}
	used := false
	for _, name := range chrome.Profiles() {
		if p, err := chrome.Load(name); err == nil && !p.State.Extension && p.HasSession(key) {
			used = true
			break
		}
	}
	if !used {
		return
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	c := exec.Command(self, "done", "--session", key)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	_ = c.Start()
}

func init() {
	doneCmd.Flags().BoolVar(&doneHook, "hook", false, "run as a Claude Code SessionEnd hook (reads the hook JSON on stdin, returns at once)")
	rootCmd.AddCommand(doneCmd)
}

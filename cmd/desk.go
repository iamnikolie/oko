package cmd

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

// The desk is the one place where a person sees what stopped the agents: a
// human check, a sign-in, a question only they can answer. Commands write
// problems down as they meet them; 'oko desk' shows them on a local page
// (desk_server.go). oko never passes a check itself.

type problem struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"` // check: noticed by oko; ask: raised by an agent
	Site     string    `json:"site"`
	Reason   string    `json:"reason"`
	URL      string    `json:"url,omitempty"`
	Profile  string    `json:"profile"`
	Tab      string    `json:"tab,omitempty"`
	Sessions []string  `json:"sessions,omitempty"`
	Options  []string  `json:"options,omitempty"`
	Count    int       `json:"count"`
	First    time.Time `json:"first"`
	Last     time.Time `json:"last"`
	Waiting  time.Time `json:"waiting,omitzero"` // an agent waited for it at this time
	State    string    `json:"state"`            // open, solved, skipped, expired
	Passed   bool      `json:"passed,omitempty"` // a person passed the check
	Answer   string    `json:"answer,omitempty"`
	Note     string    `json:"note,omitempty"`
}

type deskData struct {
	Problems []*problem           `json:"problems"`
	Never    map[string]time.Time `json:"never,omitempty"`
}

const (
	deskExpiry = 24 * time.Hour // an open problem nobody met again
	deskKeep   = 2 * time.Hour  // a closed one, so 'desk wait' can read it
	deskRest   = 10 * time.Minute
	deskAgain  = time.Hour // a check back this soon after a person passed it is not worth their time
)

func deskDir() string { return filepath.Join(chrome.Home(), "desk") }

// deskEdit runs fn on the desk under its lock and saves what fn left.
func deskEdit(fn func(d *deskData)) error {
	if err := os.MkdirAll(deskDir(), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(deskDir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	path := filepath.Join(deskDir(), "desk.json")
	d := deskData{}
	was, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(was) > 0 {
		if err := json.Unmarshal(was, &d); err != nil {
			return fmt.Errorf("%s is damaged: %w", path, err)
		}
	}
	if d.Never == nil {
		d.Never = map[string]time.Time{}
	}
	now := time.Now()
	for _, p := range d.Problems {
		if p.State == "open" && now.Sub(p.Last) > deskExpiry {
			p.State, p.Last = "expired", now
		}
	}
	d.Problems = slices.DeleteFunc(d.Problems, func(p *problem) bool {
		return p.State != "open" && now.Sub(p.Last) > deskKeep
	})
	fn(&d)
	b, err := json.MarshalIndent(d, "", " ")
	if err != nil || string(b) == string(was) {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (d *deskData) find(id string) *problem {
	for _, p := range d.Problems {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// siteOf is the host a problem and a "never" belong to.
func siteOf(url string) string {
	u, err := neturl.Parse(url)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// deskOff: nobody can pass a check in a browser without a window.
func deskOff(p *chrome.Profile) bool {
	return qaActive != nil || p.State.Headless && os.Getenv("OKO_DESK") != "1"
}

var errAgain = errors.New("asks again although the user has just passed its check")

func putProblem(n *problem) (id string, err error) {
	var err2 error
	err = deskEdit(func(d *deskData) {
		now := time.Now()
		for _, p := range d.Problems {
			if n.Kind == "check" && p.Passed && p.Site == n.Site && p.Profile == n.Profile && now.Sub(p.Last) < deskAgain {
				err2 = errAgain
				return
			}
			if p.State == "open" && p.Kind == n.Kind && p.Site == n.Site && p.Profile == n.Profile && (n.Kind == "check" || p.Reason == n.Reason) {
				p.Count++
				p.Last, p.URL, p.Reason, p.Options = now, n.URL, n.Reason, n.Options
				if n.Tab != "" {
					p.Tab = n.Tab
				}
				if !slices.Contains(p.Sessions, n.Sessions[0]) {
					p.Sessions = append(p.Sessions, n.Sessions[0])
				}
				id = p.ID
				return
			}
		}
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		n.ID, n.Count, n.First, n.Last, n.State = hex.EncodeToString(b), 1, now, now, "open"
		d.Problems = append(d.Problems, n)
		id = n.ID
	})
	if err == nil {
		err = err2
	}
	return id, err
}

// noteBlocked puts a human check on the desk and says so for the agent.
func (s *session) noteBlocked(url, reason, tab string) string {
	if deskOff(s.prof) || siteOf(url) == "" {
		return blockedHelp
	}
	id, err := putProblem(&problem{Kind: "check", Site: siteOf(url), Reason: reason, URL: url, Profile: s.prof.Name, Tab: tab, Sessions: []string{s.me.Key}})
	if errors.Is(err, errAgain) {
		return siteOf(url) + " " + err.Error() + ": use another source"
	}
	if err != nil {
		return blockedHelp
	}
	return "oko does not solve human checks: it is on the user's desk as " + id + ". Go on with another source, or 'oko desk wait " + id + "' if nothing else will do"
}

// noteClear closes the site's check: a page of it has just opened normally.
func (s *session) noteClear(url string) {
	if deskOff(s.prof) {
		return
	}
	if _, err := os.Stat(filepath.Join(deskDir(), "desk.json")); err != nil {
		return
	}
	site := siteOf(url)
	_ = deskEdit(func(d *deskData) {
		for _, p := range d.Problems {
			if p.State == "open" && p.Kind == "check" && p.Site == site && p.Profile == s.prof.Name {
				p.State, p.Last = "solved", time.Now()
			}
		}
	})
}

// deskSays is why not to go to url now: the user ruled the site out, or (with
// rest) it asked for a check minutes ago and nobody has passed it yet.
func deskSays(profile, url string, rest bool) (why string) {
	if _, err := os.Stat(filepath.Join(deskDir(), "desk.json")); err != nil {
		return ""
	}
	site := siteOf(url)
	_ = deskEdit(func(d *deskData) {
		if _, no := d.Never[site]; no {
			why = "the user told agents not to use " + site + "; take another source ('oko desk allow " + site + "' is theirs to run)"
			return
		}
		for _, p := range d.Problems {
			if rest && p.State == "open" && p.Kind == "check" && p.Site == site && p.Profile == profile && time.Since(p.Last) < deskRest {
				why = "waits for the user to pass its check (desk " + p.ID + ")"
			}
		}
	})
	return why
}

// deskForget drops the questions only this finished session asked.
func deskForget(key string) {
	if _, err := os.Stat(filepath.Join(deskDir(), "desk.json")); err != nil {
		return
	}
	_ = deskEdit(func(d *deskData) {
		for _, p := range d.Problems {
			if p.State == "open" && p.Kind == "ask" && slices.Equal(p.Sessions, []string{key}) {
				p.State, p.Last = "expired", time.Now()
			}
		}
	})
}

func deskList() ([]*problem, map[string]time.Time, error) {
	var out []*problem
	var never map[string]time.Time
	err := deskEdit(func(d *deskData) {
		never = d.Never
		for _, p := range d.Problems {
			if p.State == "open" {
				out = append(out, p)
			}
		}
	})
	slices.SortStableFunc(out, func(a, b *problem) int {
		if x, y := a.waited(), b.waited(); x != y {
			if x {
				return -1
			}
			return 1
		}
		return b.Last.Compare(a.Last)
	})
	return out, never, err
}

func (p *problem) waited() bool { return time.Since(p.Waiting) < 15*time.Second }

var deskCmd = &cobra.Command{
	Use:   "desk",
	Short: "What stopped the agents and needs you: human checks, sign-ins, questions, on one local page",
	Long: "Opens a local page that lists every human check oko met, and everything agents\n" +
		"asked for with 'oko desk ask'. Open shows the page in the oko window; once a\n" +
		"check is passed, oko notices and takes it off the list. oko never passes one.\n\n" +
		"The page is served on 127.0.0.1 to the browser that opened it, and stops half an\n" +
		"hour after the last look.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error { return openDesk() },
}

var deskLsCmd = &cobra.Command{
	Use: "ls", Short: "List what waits for the user", Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ps, never, err := deskList()
		if err != nil {
			return err
		}
		if jsonOutput {
			return printJSON(map[string]any{"problems": ps, "never": never})
		}
		if len(ps) == 0 {
			fmt.Fprintln(stdout, "nothing waits for the user")
		}
		for _, p := range ps {
			fmt.Fprintf(stdout, "%s  %s  %s  (profile %s, met %d×, last %s ago)\n", p.ID, p.Site, p.Reason, p.Profile, p.Count, shortDur(time.Since(p.Last)))
		}
		for s := range never {
			fmt.Fprintf(stdout, "never: %s\n", s)
		}
		return nil
	},
}

var deskOptions []string

var deskAskCmd = &cobra.Command{
	Use:   "ask <what you need>",
	Short: "Put a question about your current tab on the desk: a sign-in, a choice",
	Long: "The user sees the text, the site, and a button that shows your current tab.\n" +
		"--option adds answers to choose from (up to 4); without it they press Done.\n" +
		"Then 'oko desk wait <id>' prints the answer. Never ask for a password or a code:\n" +
		"the user types those on the site itself.",
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		text := strings.TrimSpace(strings.Join(args, " "))
		if text == "" || len([]rune(text)) > 300 {
			return errors.New("say what you need in 1 to 300 characters")
		}
		if len(deskOptions) > 4 {
			return errors.New("--option takes up to 4 answers")
		}
		return run(func(s *session) error {
			p, err := s.page()
			if err != nil {
				return err
			}
			info, err := p.Info()
			if err != nil {
				return err
			}
			id, err := putProblem(&problem{Kind: "ask", Site: siteOf(info.URL), Reason: text, URL: info.URL, Profile: s.prof.Name,
				Tab: string(p.TargetID), Sessions: []string{s.me.Key}, Options: deskOptions})
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "%s  on the user's desk; 'oko desk wait %s' waits for the answer\n", id, id)
			return nil
		})
	},
}

var deskWaitCmd = &cobra.Command{
	Use:   "wait <id>",
	Short: "Wait until the user has dealt with a problem (default 10m); sends them one notification",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		limit := 10 * time.Minute
		if cmd.Flag("timeout").Changed {
			limit = timeout
		}
		told := false
		for end := time.Now().Add(limit); ; {
			var got *problem
			first := false
			if err := deskEdit(func(d *deskData) {
				if got = d.find(args[0]); got != nil && got.State == "open" {
					first = got.Waiting.IsZero()
					// Coarse, so waiting does not rewrite the file every second.
					if time.Since(got.Waiting) > 5*time.Second {
						got.Waiting = time.Now()
					}
				}
			}); err != nil {
				return err
			}
			switch {
			case got == nil:
				return fmt.Errorf("no problem %s on the desk ('oko desk ls')", args[0])
			case got.State == "solved":
				if jsonOutput {
					return printJSON(got)
				}
				fmt.Fprintln(stdout, "solved"+map[bool]string{true: ": " + got.Answer}[got.Answer != ""])
				return nil
			case got.State != "open":
				return fmt.Errorf("%s: %s; go on without %s", got.ID, got.State, got.Site)
			case time.Now().After(end):
				return fmt.Errorf("the user has not come to %s in %s; go on without it", got.ID, shortDur(limit))
			}
			if first && !told {
				told = true
				notifyDesk(got)
			}
			time.Sleep(time.Second)
		}
	},
}

// notifyDesk tells the user an agent stands still. The texts go as arguments,
// never as script.
func notifyDesk(p *problem) {
	if os.Getenv("OKO_DESK") == "1" {
		return // the test suite
	}
	_ = exec.Command("osascript", "-e", "on run a", "-e", "display notification (item 1 of a) with title (item 2 of a)", "-e", "end run",
		p.Reason+" (oko desk)", "oko: "+p.Site).Run()
}

var deskAllowCmd = &cobra.Command{
	Use: "allow <site>", Short: "Let agents use a site again after \"never\"", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		site, was := siteOf(normalizeURL(args[0])), false
		if err := deskEdit(func(d *deskData) { _, was = d.Never[site]; delete(d.Never, site) }); err != nil {
			return err
		}
		if !was {
			return fmt.Errorf("%s is not ruled out", site)
		}
		fmt.Fprintln(stdout, "allowed: "+site)
		return nil
	},
}

// deskShowCmd is what the page's Open button runs: show the problem's tab, or
// its address in a new one, then watch a check until the person passed it.
var deskShowCmd = &cobra.Command{
	Use: "_deskshow <id>", Hidden: true, Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var it problem
		if err := deskEdit(func(d *deskData) {
			if p := d.find(args[0]); p != nil {
				it = *p
			}
		}); err != nil {
			return err
		}
		if it.State != "open" {
			return errors.New("already closed")
		}
		profileName, timeout = it.Profile, 10*time.Minute
		return run(func(s *session) error {
			id, mine := proto.TargetTargetID(it.Tab), false
			ts, err := s.tabs()
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(ts, func(t *proto.TargetTargetInfo) bool { return t.TargetID == id }) {
				if !strings.HasPrefix(it.URL, "http") {
					return errors.New("the tab is gone")
				}
				p, err := s.newPage(it.URL, true)
				if err != nil {
					return err
				}
				id, mine = p.TargetID, true
				_ = deskEdit(func(d *deskData) {
					if p := d.find(it.ID); p != nil {
						p.Tab = string(id)
					}
				})
			}
			p, err := s.b.PageFromTarget(id)
			if err != nil {
				return err
			}
			s.showWindow(p)
			if it.Kind != "check" {
				return nil
			}
			for clear := 0; clear < 3; {
				select {
				case <-s.ctx.Done():
					return nil // still on the desk
				case <-time.After(700 * time.Millisecond):
				}
				if _, err := p.Info(); err != nil {
					return nil // the person closed the tab
				}
				if ready(p) && blockedReason(p) == "" {
					clear++
				} else {
					clear = 0
				}
			}
			if err := deskClose(it.ID, "solved", ""); err != nil {
				return err
			}
			_ = deskEdit(func(d *deskData) {
				if p := d.find(it.ID); p != nil {
					p.Passed = true
				}
			})
			if ts, err := s.tabs(); mine && err == nil && len(ts) > 1 {
				_ = p.Close()
			}
			return nil
		})
	},
}

// ready: the page has loaded and shows something, so "no check on it" counts.
func ready(p *rod.Page) bool {
	r, err := p.Timeout(2 * time.Second).Eval(`() => document.readyState === 'complete' && !!document.body && document.body.innerText.trim().length > 0`)
	return err == nil && r.Value.Bool()
}

// showWindow puts the tab before the person's eyes: here raising Chrome over
// their work is the point.
func (s *session) showWindow(p *rod.Page) {
	if w, err := (proto.BrowserGetWindowForTarget{TargetID: p.TargetID}).Call(s.b); err == nil && w.Bounds != nil && w.Bounds.WindowState == proto.BrowserWindowStateMinimized {
		_ = proto.BrowserSetWindowBounds{WindowID: w.WindowID, Bounds: &proto.BrowserBounds{WindowState: proto.BrowserWindowStateNormal}}.Call(s.b)
	}
	_ = proto.TargetActivateTarget{TargetID: p.TargetID}.Call(s.b)
	if pid := s.prof.LockHolder(); pid != 0 && !s.prof.State.Headless {
		chrome.Refocus(pid)
	}
}

func deskClose(id, state, answer string) error {
	found := false
	err := deskEdit(func(d *deskData) {
		if p := d.find(id); p != nil && p.State == "open" {
			p.State, p.Answer, p.Last, p.Note, found = state, answer, time.Now(), "", true
		}
	})
	if err == nil && !found {
		return errors.New("already closed")
	}
	return err
}

func init() {
	deskAskCmd.Flags().StringArrayVar(&deskOptions, "option", nil, "an answer to choose from; up to 4")
	deskCmd.AddCommand(deskLsCmd, deskAskCmd, deskWaitCmd, deskAllowCmd)
	rootCmd.AddCommand(deskCmd, deskShowCmd, deskServeCmd)
}

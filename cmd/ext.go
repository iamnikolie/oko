package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/iamnikolie/oko/extension"
	"github.com/iamnikolie/oko/internal/bridge"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

// An extension profile drives the user's own Chrome: the oko extension holds
// the tabs the user handed over and a local bridge ("oko _bridge") speaks CDP
// for them. Commands attach to the bridge exactly as they attach to a Chrome
// oko launched; what needs the whole browser is refused up front.

// defaultExtProfile is the profile 'oko ext pair' sets up when -p is not given.
const defaultExtProfile = chrome.ExtProfile

// extWait bounds how long a command waits for the extension to (re)connect.
// The extension retries at once while it holds a tab and every 30 s otherwise.
const extWait = 35 * time.Second

func errExtUnsupported(what string) error {
	return fmt.Errorf("%s is not available on an extension profile: oko drives single tabs of your own Chrome there, "+
		"not the browser (use a launched profile, e.g. -p default)", what)
}

// extUnsupported lists commands that need the whole browser or a process oko
// started, with what to say instead.
var extUnsupported = map[string]string{
	"window":   "'oko window' (it would move and resize your own window)",
	"viewport": "'oko viewport' (it resizes the window or keeps a device-emulation holder)",
	"watch":    "the element picker ('oko watch')",
	"pick":     "the element picker ('oko pick')",
	"picks":    "the element picker ('oko picks')",
}

// checkExtSupport refuses, before anything runs, the commands an extension
// profile cannot serve.
func checkExtSupport(cmd *cobra.Command) error {
	name := cmd.Name()
	if strings.HasPrefix(name, "_") || cmd.Parent() == nil || cmd.HasParent() && cmd.Parent().Name() == "ext" {
		return nil
	}
	switch name {
	case "ext", "skill", "help", "completion", "hook", "version":
		return nil
	}
	p, err := chrome.Load(profileName)
	if err != nil || !p.State.Extension {
		return nil
	}
	if what, ok := extUnsupported[name]; ok {
		return errExtUnsupported(what)
	}
	if cmd.HasParent() && cmd.Parent().Name() == "perf" && name != "perf" {
		// Tracing and lighthouse see the whole browser; heap snapshots are not
		// served to extensions.
		return errExtUnsupported("'oko perf " + name + "'")
	}
	if name == "up" {
		for _, f := range []string{"headless", "proxy", "lang", "idle", "native-selects"} {
			if cmd.Flags().Changed(f) {
				return errExtUnsupported("'oko up --" + f + "'")
			}
		}
	}
	return nil
}

// extClient is a bridge client for oko profile name: its commands drive the
// Chrome profile paired for name.
func extClient(name string) (*bridge.Client, error) { return bridge.NewClientFor(chrome.Home(), name) }

// connectExtension attaches to the bridge in place of a launched Chrome.
func connectExtension(ctx context.Context, p *chrome.Profile) (*session, error) {
	c, err := extClient(p.Name)
	if err != nil {
		return nil, err
	}
	st, err := readyExtension(ctx, c, p)
	if err != nil {
		return nil, err
	}
	_ = st
	u, err := c.CDPURL(ctx)
	if err != nil {
		return nil, err
	}
	b := rod.New().ControlURL(u).NoDefaultDevice().Context(ctx)
	if err := b.Connect(); err != nil {
		return nil, fmt.Errorf("attach to the oko bridge on port %d: %w", c.Port, err)
	}
	return &session{ctx: ctx, prof: p, b: b, me: p.Session(sessionKey())}, nil
}

// readyExtension starts the bridge when needed and waits for the paired
// extension to be on the line.
func readyExtension(ctx context.Context, c *bridge.Client, p *chrome.Profile) (bridge.Status, error) {
	if err := c.Ensure(ctx); err != nil {
		return bridge.Status{}, err
	}
	st, err := c.Status(ctx)
	if err != nil {
		return st, err
	}
	if !st.Paired {
		if len(st.Links) > 0 {
			return st, errNotPairedName(p.Name, st.Links)
		}
		return st, fmt.Errorf("profile %s drives your Chrome through the oko extension, but no extension is paired: run 'oko ext pair -p %s'", p.Name, p.Name)
	}
	if st.Ready {
		return st, nil
	}
	if !st.Connected {
		fmt.Fprintln(stderr, "oko: waiting for the oko extension to connect (opening its popup connects at once)")
	}
	wctx, cancel := context.WithTimeout(ctx, extWait)
	defer cancel()
	st, err = c.WaitExtension(wctx)
	if err != nil {
		msg := "the Chrome paired as " + p.Name + " is not connected: open that Chrome profile and click the oko icon there"
		var live []string
		for _, l := range st.Links {
			if l.Connected {
				live = append(live, "-p "+l.Name)
			}
		}
		if len(live) > 0 {
			msg += "; connected now: " + strings.Join(live, ", ")
		}
		return st, errors.New(msg)
	}
	return st, nil
}

// errNotPairedName says which profiles reach a paired Chrome when name does not.
func errNotPairedName(name string, links []bridge.Link) error {
	var names []string
	for _, l := range links {
		n := "-p " + l.Name
		if !l.Connected {
			n += " (not connected)"
		}
		names = append(names, n)
	}
	return fmt.Errorf("no Chrome is paired as %s; paired: %s. Use one of them (ask the user which if unclear)", name, strings.Join(names, ", "))
}

// stopExtension gives the tabs of oko profile name back ('oko down'), or of
// every paired profile when all is set ('oko ext stop'). It ends the bridge
// when all is set or no other paired Chrome profile is connected: the bridge
// serves every profile.
func stopExtension(ctx context.Context, name string, all bool) (bool, error) {
	c, err := extClient(name)
	if err != nil {
		return false, err
	}
	st, err := c.Status(ctx)
	if err != nil {
		return false, nil
	}
	others := false
	for _, l := range st.Links {
		if l.Name == st.Profile {
			continue
		}
		if all {
			if oc, err := extClient(l.Name); err == nil {
				_ = oc.ReleaseAll(ctx)
			}
		} else if l.Connected {
			others = true
		}
	}
	_ = c.ReleaseAll(ctx)
	if others {
		return true, nil
	}
	return true, c.Stop(ctx)
}

// writeExtension writes the embedded extension where Chrome loads it from.
func writeExtension() (string, error) {
	dir := bridge.UnpackedDir(chrome.Home())
	return dir, extension.Write(dir)
}

func printExtStatus(st bridge.Status, profile string) {
	if jsonOutput {
		_ = printJSON(st)
		return
	}
	paired := "not paired ('oko ext pair -p " + profile + "')"
	if st.Paired {
		paired = "paired with " + st.Origin
		if st.Profile != "" && st.Profile != profile {
			paired += " (the only paired Chrome profile, which is oko -p " + st.Profile + ")"
		}
	}
	link := "extension not connected"
	if st.Connected {
		link = "extension connected (" + st.Version + ", " + st.Browser + ")"
		switch {
		case st.ExtBuild == "":
			link += ", an extension from before builds: reload it once at chrome://extensions"
		case st.ExtBuild != "source" && st.Build != "" && st.ExtBuild != st.Build:
			link += ", build " + st.ExtBuild + " (oko carries " + st.Build + "; it reloads itself)"
		}
	}
	newTabs := "may not open tabs"
	if st.AllowNew {
		newTabs = "may open its own tabs"
	}
	fmt.Fprintf(stdout, "profile %s: your Chrome via the oko extension\nbridge 127.0.0.1:%d (pid %d), %s, %s; oko %s\n", profile, st.Port, st.PID, paired, link, newTabs)
	if len(st.Links) > 1 {
		fmt.Fprintln(stdout, "paired Chrome profiles:")
		for _, l := range st.Links {
			state := "not connected"
			if l.Connected {
				state = fmt.Sprintf("connected (%s), tabs %d", l.Browser, l.Tabs)
			}
			mark := " "
			if l.Name == st.Profile {
				mark = "*"
			}
			fmt.Fprintf(stdout, " %s oko -p %s: %s\n", mark, l.Name, state)
		}
	}
	defer printGone(st.Gone)
	if len(st.Tabs) == 0 {
		fmt.Fprintln(stdout, "tabs handed to oko: none (click the oko icon on a tab → \"Give this tab to oko\")")
		return
	}
	fmt.Fprintf(stdout, "tabs handed to oko: %d\n", len(st.Tabs))
	for _, t := range st.Tabs {
		own := ""
		if t.Own {
			own = " (opened by oko)"
		}
		fmt.Fprintf(stdout, "  %s  %s  %s%s\n", strings.ToLower(t.TargetID[:min(6, len(t.TargetID))]), trunc(t.Title, 50), t.URL, own)
	}
}

// printGone lists the last few tabs oko was let go of, and why.
func printGone(gone []bridge.GoneTab) {
	if len(gone) == 0 {
		return
	}
	fmt.Fprintln(stdout, "let go of lately:")
	for i := len(gone) - 1; i >= 0 && i >= len(gone)-3; i-- {
		id := strings.ToLower(gone[i].TargetID[:min(6, len(gone[i].TargetID))])
		fmt.Fprintf(stdout, "  %s  %s\n", id, gone[i].Reason)
	}
}

// extProfileName is the profile an 'oko ext' subcommand works on: -p or
// $OKO_PROFILE when given, else "mine".
func extProfileName(cmd *cobra.Command) string {
	if cmd.Flags().Changed("profile") || os.Getenv("OKO_PROFILE") != "" {
		return profileName
	}
	return defaultExtProfile
}

var extNoWait bool

var extCmd = &cobra.Command{
	Use:   "ext",
	Short: "Drive your own Chrome through the oko extension: pair, status, release, unpair",
	Long: "The oko extension lets oko drive tabs of your everyday Chrome, which cannot be\n" +
		"started with a debugging port. Pair once ('oko ext pair'), hand a tab over in the\n" +
		"extension popup, then use any command with -p mine.\n\n" +
		"Several Chrome profiles at once: pair each under its own oko profile\n" +
		"('oko ext pair -p lg' in the other Chrome profile), then -p lg drives that one.\n" +
		"With a single paired Chrome profile every extension profile name reaches it.",
}

var extPairCmd = &cobra.Command{
	Use:   "pair",
	Short: "Pair the extension: print a one-time code to type into its popup (profile: mine)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := context.Background()
		p, err := chrome.Load(extProfileName(cmd))
		if err != nil {
			return err
		}
		if !p.State.Extension {
			if _, err := os.Stat(p.UserDataDir()); err == nil {
				return fmt.Errorf("profile %s already has a Chrome oko launches; pair the extension on another profile (default: mine)", p.Name)
			}
			p.State.Extension = true
			if err := p.Save(); err != nil {
				return err
			}
		}
		dir, err := writeExtension()
		if err != nil {
			return err
		}
		c, err := extClient(extProfileName(cmd))
		if err != nil {
			return err
		}
		if err := c.Ensure(ctx); err != nil {
			return err
		}
		code, err := c.NewCode(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "pairing code: %s   (valid 10 minutes, works once)\n\n", code)
		fmt.Fprintf(stdout, "1. Once: chrome://extensions → Developer mode → Load unpacked → %s\n", dir)
		fmt.Fprintf(stdout, "2. In the Chrome profile 'oko -p %s' should drive: click the oko icon, type the code, press Pair (port %d).\n", p.Name, c.Port)
		fmt.Fprintf(stdout, "3. On a tab oko may drive: oko icon → \"Give this tab to oko\". Then: oko -p %s snap\n", p.Name)
		if extNoWait {
			return nil
		}
		fmt.Fprintln(stdout, "\nwaiting for the extension… (Ctrl-C stops waiting; the code stays valid)")
		deadline := time.Now().Add(10 * time.Minute)
		for time.Now().Before(deadline) {
			time.Sleep(500 * time.Millisecond)
			st, err := c.Status(ctx)
			if err != nil {
				return err
			}
			if !st.CodeOpen && st.Profile == p.Name && st.Paired && st.Connected {
				fmt.Fprintf(stdout, "paired: %s (%s). Profile %s now drives your Chrome.\n", st.Origin, st.Browser, p.Name)
				return nil
			}
			if !st.CodeOpen {
				return errors.New("the code was used up or burned by wrong guesses; run 'oko ext pair' again")
			}
		}
		return errors.New("no extension paired within 10 minutes; run 'oko ext pair' again")
	},
}

var extStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Bridge, pairing, extension link and the tabs handed to oko",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		c, err := extClient(extProfileName(cmd))
		if err != nil {
			return err
		}
		st, err := c.Status(ctx)
		if err != nil {
			fmt.Fprintf(stdout, "bridge not running (port %d); any command on an extension profile starts it\n", c.Port)
			return nil
		}
		printExtStatus(st, extProfileName(cmd))
		return nil
	},
}

var extReleaseCmd = &cobra.Command{
	Use:   "release",
	Short: "Give back every tab of one Chrome profile (-p; default mine); 'oko ext stop' does all",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		c, err := extClient(extProfileName(cmd))
		if err != nil {
			return err
		}
		if err := c.ReleaseAll(ctx); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "released every tab of -p %s (other Chrome profiles keep theirs; 'oko ext stop' releases all)\n", c.Profile)
		return nil
	},
}

var extUnpairCmd = &cobra.Command{
	Use:   "unpair",
	Short: "Forget the paired extension; it is refused until paired again",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		c, err := extClient(extProfileName(cmd))
		if err != nil {
			return err
		}
		if err := c.Ensure(ctx); err != nil {
			return err
		}
		_ = c.ReleaseAll(ctx)
		if err := c.Unpair(ctx); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "unpaired; remove the extension in chrome://extensions to undo it completely")
		return nil
	},
}

var extStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Release every tab in every paired Chrome profile and stop the bridge",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		ran, err := stopExtension(ctx, extProfileName(cmd), true)
		if err != nil {
			return err
		}
		if !ran {
			fmt.Fprintln(stdout, "bridge not running")
			return nil
		}
		fmt.Fprintln(stdout, "stopped")
		return nil
	},
}

var extPathCmd = &cobra.Command{
	Use:   "path",
	Short: "Write the extension out and print its folder (for Load unpacked)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, err := writeExtension()
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, dir)
		return nil
	},
}

var bridgeCmd = &cobra.Command{
	Use:    "_bridge",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return bridge.Serve(chrome.Home())
	},
}

func init() {
	extPairCmd.Flags().BoolVar(&extNoWait, "no-wait", false, "print the code and return instead of waiting for the extension")
	extCmd.AddCommand(extPairCmd, extStatusCmd, extReleaseCmd, extUnpairCmd, extStopCmd, extPathCmd)
	rootCmd.AddCommand(extCmd, bridgeCmd)
	rootCmd.PersistentPreRunE = qaPreRun
}

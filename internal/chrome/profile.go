// Package chrome owns the agent browser: one dedicated Chrome per profile,
// its user-data dir, its debugging port, and launching/stopping it.
package chrome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// State is persisted per profile in state.json.
type State struct {
	// Port is the last seen debugging port (informational). The current tab
	// is per caller, in sessions/ (see Session).
	Port     int  `json:"port,omitempty"`
	Headless bool `json:"headless,omitempty"`
	// Lang is the browser UI and Accept-Language locale, e.g. "en-US".
	Lang string `json:"lang,omitempty"`
	// Proxy is the upstream proxy URL (credentials included) Chrome reaches
	// the web through, via the local relay; empty means direct.
	Proxy string `json:"proxy,omitempty"`
	// Human makes input human-like by default (curved mouse, wheel scroll).
	Human bool `json:"human,omitempty"`
	// NativeSelects keeps native <select> popups in recordings and --human
	// runs instead of switching them to in-page pickers.
	NativeSelects bool `json:"native_selects,omitempty"`
	// Mouse is the last pointer position oko produced, per tab.
	Mouse map[string][2]float64 `json:"mouse,omitempty"`
	// Recorders maps tab id to the pid of its screencast recorder.
	Recorders map[string]int `json:"recorders,omitempty"`
	// Seq is the last snapshot ref number handed out per tab.
	Seq map[string]int `json:"seq,omitempty"`
	// Holders maps tab id to the pid keeping its device emulation alive.
	Holders map[string]int `json:"holders,omitempty"`
	// NoWatch keeps the element-picker watcher from starting with the browser.
	NoWatch bool `json:"no_watch,omitempty"`
	// Idle is how long the browser may go without an oko command before it
	// is closed: a duration ("30m"), "off", or empty for $OKO_IDLE, else
	// DefaultIdle.
	Idle string `json:"idle,omitempty"`
	// Extension makes this profile drive the user's own Chrome through the
	// oko extension and its local bridge instead of a Chrome oko launches
	// ('oko ext pair' sets it).
	Extension bool `json:"extension,omitempty"`
}

// DefaultIdle closes a browser nobody has driven for this long. Logins stay
// in the profile and the next command starts it again.
const DefaultIdle = 10 * time.Minute

// IdleTTL is the profile's idle limit; 0 means never close. A limit set with
// 'oko up --idle' wins over $OKO_IDLE, which wins over DefaultIdle.
func (p *Profile) IdleTTL() time.Duration {
	if d, ok := ParseIdle(p.State.Idle); ok {
		return d
	}
	if d, ok := ParseIdle(os.Getenv("OKO_IDLE")); ok {
		return d
	}
	return DefaultIdle
}

// ParseIdle reads an idle limit: a positive duration, or "off"/"0" for
// never (0). ok is false for empty or malformed values.
func ParseIdle(v string) (time.Duration, bool) {
	switch v = strings.TrimSpace(v); v {
	case "":
		return 0, false
	case "off", "0":
		return 0, true
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, false
	}
	return d, true
}

func (p *Profile) lastUsedPath() string { return filepath.Join(p.Dir, "last_used") }

// Touch marks the browser as just used.
func (p *Profile) Touch() {
	now := time.Now()
	if os.Chtimes(p.lastUsedPath(), now, now) != nil {
		_ = os.WriteFile(p.lastUsedPath(), nil, 0o600)
	}
}

// LastUsed is when an oko command last drove the browser (zero if never).
func (p *Profile) LastUsed() time.Time {
	fi, err := os.Stat(p.lastUsedPath())
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// Frontmost reports whether the profile's Chrome is the app the user is
// looking at (macOS, windowed); a human using the window keeps it alive.
func (p *Profile) Frontmost() bool {
	if runtime.GOOS != "darwin" || p.State.Headless {
		return false
	}
	pid := p.LockHolder()
	return pid != 0 && frontmostPID() == pid
}

type Profile struct {
	Name  string
	Dir   string
	State State
	// viaRelay is the port of another profile's proxy relay to go through
	// (a camera uses the relay of the profile it copies).
	viaRelay int
}

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// Home is the oko root: $OKO_HOME or ~/.oko.
func Home() string {
	if v := os.Getenv("OKO_HOME"); v != "" {
		return v
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".oko"
	}
	return filepath.Join(h, ".oko")
}

// checkHome vets the oko home before anything is stored in it. It must be an
// absolute path (Home falls back to a relative one when $HOME is unset). A
// home that exists, symlinked or not, must be a directory owned by uid:
// profiles hold logins and process records oko later signals, so a directory
// another user can write to is refused. One that group or others can enter is
// tightened to 0700. A home that does not exist is left to MkdirAll.
func checkHome(home string, uid int) error {
	if !filepath.IsAbs(home) {
		return fmt.Errorf("oko home %q is not an absolute path; set OKO_HOME or HOME", home)
	}
	fi, err := os.Stat(home)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("oko home %s: %w", home, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("oko home %s is not a directory", home)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != uid {
		return fmt.Errorf("oko home %s is owned by uid %d, not by you (uid %d); set OKO_HOME to a directory of your own", home, st.Uid, uid)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(home, 0o700); err != nil {
			return fmt.Errorf("oko home %s is open to other users (mode %o) and cannot be tightened: %w", home, fi.Mode().Perm(), err)
		}
	}
	return nil
}

// ExtProfile is the name kept for the user's own Chrome. It is an extension
// profile even before pairing, so a command on it never launches a Chrome.
const ExtProfile = "mine"

// Load opens (creating if needed) the named profile and assigns it a port.
func Load(name string) (*Profile, error) {
	if !nameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid profile name %q (letters, digits, - and _ only)", name)
	}
	home := Home()
	if err := checkHome(home, os.Geteuid()); err != nil {
		return nil, err
	}
	p := &Profile{Name: name, Dir: filepath.Join(home, "profiles", name)}
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return nil, err
	}
	st, err := p.readState()
	if err != nil {
		return nil, err
	}
	p.State = st
	if name == ExtProfile {
		p.State.Extension = true
	}
	return p, nil
}

// readState reads state.json. A missing file is a fresh profile; one that
// cannot be read or parsed is an error, never an empty state: the empty state
// means "no proxy", and the next Save would overwrite what is there.
func (p *Profile) readState() (State, error) {
	var st State
	b, err := os.ReadFile(p.statePath())
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("profile %s: read state: %w", p.Name, err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return State{}, fmt.Errorf("profile %s: %s is not valid (%v); fix or remove it", p.Name, p.statePath(), err)
	}
	return st, nil
}

func (p *Profile) statePath() string   { return filepath.Join(p.Dir, "state.json") }
func (p *Profile) UserDataDir() string { return filepath.Join(p.Dir, "chrome") }
func (p *Profile) LogPath() string     { return filepath.Join(p.Dir, "chrome.log") }

func (p *Profile) Save() error {
	b, _ := json.MarshalIndent(p.State, "", "  ")
	return writeAtomic(p.statePath(), b)
}

// Endpoint returns the websocket URL of this profile's own Chrome, or an
// error when it is not running. Chrome is started with a random port and
// writes it to DevToolsActivePort inside the user-data dir; requiring the
// browser on that port to report the same websocket path means oko never
// attaches to some other Chrome that happens to listen on a known port.
func (p *Profile) Endpoint(ctx context.Context) (string, error) {
	b, err := os.ReadFile(filepath.Join(p.UserDataDir(), "DevToolsActivePort"))
	if err != nil {
		return "", errors.New("not running")
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) < 2 {
		return "", errors.New("bad DevToolsActivePort")
	}
	port, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil {
		return "", errors.New("bad DevToolsActivePort")
	}
	path := strings.TrimSpace(lines[1])

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/json/version", port), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var v struct {
		WS string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return "", err
	}
	if !strings.HasSuffix(v.WS, path) {
		return "", errors.New("port now belongs to another browser")
	}
	if p.State.Port != port {
		p.State.Port = port
		_ = p.Save()
	}
	return v.WS, nil
}

func frontmostPID() int {
	out, err := exec.Command("osascript", "-e",
		`tell application "System Events" to get unix id of first application process whose frontmost is true`).Output()
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return n
}

func refocus(pid int) {
	_ = exec.Command("osascript", "-e", fmt.Sprintf(
		`tell application "System Events" to set frontmost of (first application process whose unix id is %d) to true`, pid)).Run()
}

// appBundle maps ".../X.app/Contents/MacOS/X" to ".../X.app" for open(1).
func appBundle(bin string) string {
	if i := strings.Index(bin, ".app/"); i > 0 {
		return bin[:i+4]
	}
	return bin
}

// chromeInstalls are the usual install locations, in order of preference.
var chromeInstalls = []string{
	"/Applications/Google Chrome Beta.app/Contents/MacOS/Google Chrome Beta",
	"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
	"/Applications/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
	"/Applications/Chromium.app/Contents/MacOS/Chromium",
}

// ChromePath finds the browser binary: $OKO_CHROME, then the usual install
// locations. Chrome Beta comes first when installed: its own Dock icon keeps
// oko's windows apart from the everyday Chrome, and it needs no env var, so
// every caller (launchd, GUI apps, non-zsh shells) picks the same browser for
// a profile — a stable Chrome must never open a profile Beta has upgraded.
func ChromePath() (string, error) {
	if v := os.Getenv("OKO_CHROME"); v != "" {
		return v, nil
	}
	for _, c := range chromeInstalls {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	for _, c := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	return "", errors.New("chrome not found; set OKO_CHROME to the browser binary")
}

// Launch starts a detached Chrome for this profile and waits until its
// debugging endpoint answers. The process outlives oko. A browser that does
// not come up is stopped again (see stray.go): nothing else would ever close
// it, and the next command would start one more beside it.
func (p *Profile) Launch(ctx context.Context, headless bool) (string, error) {
	unlock, err := p.launchLock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	// Another command may have started it while this one waited.
	if ws, err := p.Endpoint(ctx); err == nil {
		return ws, nil
	}
	held := p.LockHolder() != 0
	if !held {
		// Nothing holds the profile, so whatever still runs on its dir is a
		// start that hung earlier: clear it before starting another.
		p.KillDir(2 * time.Second)
	}
	ws, err := p.launch(ctx, headless)
	if err != nil && !held {
		p.KillDir(2 * time.Second)
	}
	return ws, err
}

func (p *Profile) launch(ctx context.Context, headless bool) (string, error) {
	// The state decides whether Chrome goes through the relay. Another command
	// may have written it since Load, so check it still reads before starting
	// a browser on its word.
	if _, err := p.readState(); err != nil {
		return "", err
	}
	// A fresh browser counts as used from the start, so an idle reaper (this
	// profile's or one another command spawns for it) never closes it before
	// the command that launched it gets to drive it.
	p.Touch()
	bin, err := ChromePath()
	if err != nil {
		return "", err
	}
	args := []string{
		"--user-data-dir=" + p.UserDataDir(),
		"--remote-debugging-port=0",
		"--remote-debugging-address=127.0.0.1",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-features=Translate,MediaRouter",
		// A debugging port makes navigator.webdriver true, which sites read
		// as a bot; the window is a person's browser as much as an agent's.
		"--disable-blink-features=AutomationControlled",
		// Without it Chrome shows an "unsupported command-line flag" bar
		// for the line above (chromedriver passes it for the same reason).
		"--test-type",
		// Background tabs otherwise freeze timers and rendering, which
		// stalls screenshots and waits on a tab the agent is not looking at.
		"--disable-background-timer-throttling",
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
	}
	if headless {
		args = append(args, "--headless=new", "--window-size=1440,900")
	}
	// $OKO_CHROME_ARGS adds flags (space-separated). The e2e suite passes
	// --use-mock-keychain --password-store=basic so a throwaway Chrome never
	// asks the macOS keychain; real profiles keep the keychain, which holds
	// the key their saved logins are encrypted with.
	args = append(args, strings.Fields(os.Getenv("OKO_CHROME_ARGS"))...)
	if p.State.Lang != "" {
		base := strings.SplitN(p.State.Lang, "-", 2)[0]
		args = append(args, "--lang="+p.State.Lang, "--accept-lang="+p.State.Lang+","+base)
	}
	if p.State.Proxy != "" || p.viaRelay > 0 {
		port := p.viaRelay
		if port == 0 {
			if port, err = p.ensureRelay(); err != nil {
				return "", err
			}
		}
		// WebRTC would otherwise reach STUN servers around the proxy and
		// reveal the real address.
		args = append(args, fmt.Sprintf("--proxy-server=http://127.0.0.1:%d", port),
			"--force-webrtc-ip-handling-policy=disable_non_proxied_udp")
	}
	args = append(args, "about:blank")

	_ = os.Remove(filepath.Join(p.UserDataDir(), "DevToolsActivePort"))
	launched := time.Now()
	logf, err := os.OpenFile(p.LogPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer logf.Close()
	c := exec.Command(bin, args...)
	viaOpen := runtime.GOOS == "darwin" && !headless
	front := 0
	if viaOpen {
		front = frontmostPID()
		// Start behind the frontmost app instead of stealing focus.
		c = exec.Command("open", append([]string{"-g", "-n", "-a", appBundle(bin), "--args"}, args...)...)
	}
	c.Stdout, c.Stderr = logf, logf
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return "", fmt.Errorf("start chrome: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- c.Wait() }()

	p.State.Headless = headless
	_ = p.Save()

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if ws, err := p.Endpoint(ctx); err == nil {
			p.recordLaunch(bin, launched)
			if front > 0 {
				// Chrome raises its new window anyway; hand focus back.
				time.Sleep(300 * time.Millisecond)
				refocus(front)
			}
			return ws, nil
		}
		select {
		case err := <-exited:
			if viaOpen && err == nil {
				exited = nil // open(1) returns once Chrome is launched
				continue
			}
			return "", fmt.Errorf("chrome exited during start (%v); see %s", err, p.LogPath())
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("chrome did not open its debugging port within 20s; see %s. A browser installed a moment ago may be waiting for macOS to confirm its first launch: open %s once by hand. Or this profile is open in another Chrome window", p.LogPath(), appBundle(bin))
}

// FrontmostPID is the pid of the app the user is looking at (macOS), or 0.
func FrontmostPID() int {
	if runtime.GOOS != "darwin" {
		return 0
	}
	return frontmostPID()
}

// Refocus hands the foreground back to pid (macOS).
func Refocus(pid int) {
	if runtime.GOOS == "darwin" && pid > 0 {
		refocus(pid)
	}
}

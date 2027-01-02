package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
)

// 'oko shot <url>...' photographs addresses in a headless copy of the profile
// (see chrome.NewCamera): logged in like the profile, no window on screen, the
// caller's own tab untouched.

const (
	maxShotURLs = 40
	shotTabs    = 4 // addresses open at once
)

var shotWidths string

type shotSize struct {
	w, h  int
	phone bool
}

// urlShot is one address at one width.
type urlShot struct {
	Asked  string `json:"asked"`
	Width  int    `json:"width"`
	Shot   string `json:"shot,omitempty"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	Status int    `json:"status,omitempty"`
	// Blocked is the human check the page shows instead of its content.
	Blocked string `json:"blocked,omitempty"`
	Failed  string `json:"failed,omitempty"`
}

var localAddrRe = regexp.MustCompile(`^(localhost|127\.0\.0\.1|0\.0\.0\.0)(:\d+)?(/|$)`)

// shotAddresses tells 'shot <url>...' from 'shot <target>'.
func shotAddresses(args []string) bool {
	return shotWidths != "" || len(args) > 1 ||
		len(args) == 1 && (isAddress(args[0]) || localAddrRe.MatchString(args[0]))
}

func parseShotSizes(v string) ([]shotSize, error) {
	if v == "" {
		v = "1440"
	}
	var out []shotSize
	for _, f := range strings.Split(v, ",") {
		ws, hs, tall := strings.Cut(strings.TrimSpace(f), "x")
		w, err := strconv.Atoi(ws)
		z := shotSize{w: w, h: 900, phone: w < minWindowWidth}
		if z.phone {
			z.h = 844
		}
		if tall && err == nil {
			z.h, err = strconv.Atoi(hs)
		}
		if err != nil || z.w < 100 || z.w > 8000 || z.h < 100 || z.h > 8000 {
			return nil, fmt.Errorf("--widths: %q: want widths like 1440,390 or sizes like 1280x800", f)
		}
		out = append(out, z)
	}
	return out, nil
}

var slugRe = regexp.MustCompile(`[^a-zA-Z0-9.-]+`)

// shotNames gives every address a distinct, readable file name.
func shotNames(urls []string) []string {
	used := map[string]bool{}
	out := make([]string, len(urls))
	for i, u := range urls {
		_, rest, _ := strings.Cut(u, "://")
		n := strings.Trim(slugRe.ReplaceAllString(rest, "-"), "-.")
		if len(n) > 80 {
			n = n[:80]
		}
		if n == "" {
			n = "page"
		}
		name := n
		for k := 2; used[name]; k++ {
			name = fmt.Sprintf("%s-%d", n, k)
		}
		used[name] = true
		out[i] = name
	}
	return out
}

func shootAddresses(args []string) error {
	if len(args) == 0 {
		return errors.New("--widths needs addresses: oko shot <url>... --widths 1440,390 (for the current tab: 'oko viewport', then 'oko shot')")
	}
	if len(args) > maxShotURLs {
		return fmt.Errorf("%d addresses: at most %d per call", len(args), maxShotURLs)
	}
	if shotDiff != "" {
		return errors.New("--diff compares one shot of the current tab; it does not go with addresses")
	}
	sizes, err := parseShotSizes(shotWidths)
	if err != nil {
		return err
	}
	urls := make([]string, len(args))
	for i, a := range args {
		urls[i] = normalizeURL(a)
		if !isAddress(urls[i]) {
			return fmt.Errorf("%q is not an http(s) address", a)
		}
	}
	dir := shotOut
	if dir == "" {
		dir = filepath.Join(chrome.Home(), "shots", time.Now().Format("20060102-150405.000"))
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("-o names a folder when shooting addresses: %w", err)
	}

	// --timeout is per address and width; rounds run one after another. An
	// interrupt must still remove the camera, which holds the logins.
	rounds := (len(urls) + shotTabs - 1) / shotTabs * len(sizes)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second+time.Duration(rounds)*(timeout+10*time.Second))
	defer cancel()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	src, err := chrome.Load(profileName)
	if err != nil {
		return err
	}
	if src.State.Extension {
		return fmt.Errorf("profile %s is your own Chrome, its logins cannot be copied to a windowless browser; "+
			"shoot addresses with an oko profile (-p default)", src.Name)
	}
	cam, err := src.NewCamera()
	if err != nil {
		return err
	}
	defer cam.RemoveCamera()
	cookies, seed, err := logins(ctx, src, cam, urls)
	if err != nil {
		return fmt.Errorf("copy the logins of profile %s: %w", src.Name, err)
	}
	ws, err := cam.Launch(ctx, true)
	if err != nil {
		return err
	}
	b := rod.New().ControlURL(ws).NoDefaultDevice().Context(ctx)
	if err := b.Connect(); err != nil {
		return err
	}
	if len(cookies) > 0 {
		if err := (proto.StorageSetCookies{Cookies: cookies}).Call(b); err != nil {
			return fmt.Errorf("copy the logins of profile %s: %w", src.Name, err)
		}
	}

	names := shotNames(urls)
	out := make([]urlShot, len(urls)*len(sizes))
	next := make(chan int, len(urls))
	for i, u := range urls {
		for k, z := range sizes {
			out[i*len(sizes)+k] = urlShot{Asked: u, Width: z.w}
		}
		next <- i
	}
	close(next)
	var wg sync.WaitGroup
	for range min(shotTabs, len(urls)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				for k, z := range sizes {
					r := &out[i*len(sizes)+k]
					file := filepath.Join(dir, fmt.Sprintf("%s-%d.png", names[i], z.w))
					if sizesShare(sizes, z.w) {
						file = filepath.Join(dir, fmt.Sprintf("%s-%dx%d.png", names[i], z.w, z.h))
					}
					if err := shootOne(ctx, cam, b, z, seed, file, r); err != nil {
						r.Failed = err.Error()
						if errors.Is(err, context.DeadlineExceeded) {
							r.Failed = fmt.Sprintf("timed out after %s (raise --timeout if the page is slow)", timeout)
						}
					}
				}
			}
		}()
	}
	wg.Wait()
	_ = proto.BrowserClose{}.Call(b)
	if errors.Is(ctx.Err(), context.Canceled) {
		return errors.New("interrupted")
	}
	return printShots(out)
}

func sizesShare(zs []shotSize, w int) bool {
	n := 0
	for _, z := range zs {
		if z.w == w {
			n++
		}
	}
	return n > 1
}

// shootOne opens the address afresh at one size, so scripts that look at the
// width while loading see the right one.
func shootOne(ctx context.Context, cam *chrome.Profile, b *rod.Browser, z shotSize, seed, file string, r *urlShot) error {
	ctx, cancel := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancel()
	b = b.Context(ctx)
	p, err := b.Page(proto.TargetCreateTarget{URL: "about:blank", NewWindow: true})
	if err != nil {
		return err
	}
	defer func() { _ = p.Context(context.Background()).Timeout(2 * time.Second).Close() }()
	s := &session{ctx: ctx, prof: cam, b: b, me: cam.Session("camera")}
	s.watchDialogs(p)
	scale := 1.0
	if z.phone {
		scale = 2
		_ = proto.EmulationSetTouchEmulationEnabled{Enabled: true, MaxTouchPoints: gsonInt(5)}.Call(p)
	}
	if err := (proto.EmulationSetDeviceMetricsOverride{Width: z.w, Height: z.h, DeviceScaleFactor: scale, Mobile: z.phone}).Call(p); err != nil {
		return err
	}
	if seed != "" {
		if _, err := (proto.PageAddScriptToEvaluateOnNewDocument{Source: seed}).Call(p); err != nil {
			return err
		}
	}
	if err := load(p, func() error { return p.Navigate(r.Asked) }); err != nil {
		return err
	}
	if err := s.waitReady(p); err != nil {
		return err
	}
	shot := proto.PageCaptureScreenshot{Format: proto.PageCaptureScreenshotFormatPng}
	if shotFull {
		m, err := proto.PageGetLayoutMetrics{}.Call(p)
		if err != nil {
			return err
		}
		if c := m.CSSContentSize; c != nil {
			// Chrome paints at most 16384 device pixels in one direction.
			shot.Clip = &proto.PageViewport{Width: c.Width, Height: min(c.Height, 16384/scale), Scale: 1}
			shot.CaptureBeyondViewport = true
		}
	}
	img, err := shot.Call(p)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file, img.Data, 0o600); err != nil {
		return err
	}
	r.Shot = file
	r.Blocked = blockedReason(p)
	if raw, err := evalJSON(p, `() => ({title: document.title, url: location.href,
		status: (performance.getEntriesByType('navigation')[0] || {}).responseStatus || 0})`); err == nil {
		_ = json.Unmarshal(raw, r)
	}
	return nil
}

func printShots(rs []urlShot) error {
	failed := 0
	for _, r := range rs {
		if r.Failed != "" {
			failed++
		}
	}
	if jsonOutput {
		if err := printJSON(map[string]any{"shots": rs}); err != nil {
			return err
		}
	} else {
		for _, r := range rs {
			if r.Failed != "" {
				fmt.Fprintf(stdout, "%s at %d: not shot: %s\n", r.Asked, r.Width, oneLine(r.Failed))
				continue
			}
			line := r.Shot + "  " + oneLine(r.Title)
			if r.URL != r.Asked && r.URL != r.Asked+"/" {
				line += "  → " + oneLine(r.URL)
			}
			if r.Status >= 400 {
				line += fmt.Sprintf("  HTTP %d", r.Status)
			}
			if r.Blocked != "" {
				line += "  blocked: " + r.Blocked
			}
			fmt.Fprintln(stdout, line)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d not shot", failed, len(rs))
	}
	return nil
}

// logins copies what src knows about its sites to the camera before it starts.
// From a running browser it also returns the live cookies and a script that
// restores the storage of tabs open on the addresses' origins: the files on
// disk lag behind it, and sessionStorage is never there.
func logins(ctx context.Context, src, cam *chrome.Profile, urls []string) ([]*proto.NetworkCookieParam, string, error) {
	var hosts, origins []string
	for _, a := range urls {
		if u, err := neturl.Parse(a); err == nil {
			hosts = append(hosts, u.Hostname())
			origins = append(origins, originOf(a))
		}
	}
	// The lease keeps the idle reaper off the browser meanwhile.
	release, err := src.Use(ctx)
	if err != nil {
		return nil, "", err
	}
	defer release()
	ws, err := src.Endpoint(ctx)
	if err != nil {
		if pid := src.LockHolder(); pid != 0 {
			return nil, "", fmt.Errorf("its browser (pid %d) does not answer; 'oko down' restarts it", pid)
		}
		return nil, "", src.CopyLogins(cam, hosts, true)
	}
	b := rod.New().ControlURL(ws).NoDefaultDevice().Context(ctx)
	if err := b.Connect(); err != nil {
		return nil, "", err
	}
	res, err := proto.StorageGetCookies{}.Call(b)
	if err != nil {
		// A Chrome left without any window (macOS) has no context to ask:
		// its cookie file is what there is, without session cookies.
		fmt.Fprintf(stderr, "oko: note: profile %s has no window open; logins that last only until the browser closes are not copied\n", src.Name)
		return nil, "", src.CopyLogins(cam, hosts, true)
	}
	if err := src.CopyLogins(cam, hosts, false); err != nil {
		return nil, "", err
	}
	s := &session{ctx: ctx, prof: src, b: b, me: src.Session(sessionKey())}
	return proto.CookiesToParams(res.Cookies), s.storageSeed(origins), nil
}

const readStorageJS = `() => {
  const all = (s) => Object.fromEntries(Array.from({ length: s.length }, (_, i) => [s.key(i), s.getItem(s.key(i))]));
  return { local: all(localStorage), session: all(sessionStorage) };
}`

// seedJS runs before the page's own scripts, once per tab.
const seedJS = `((all) => {
  const port = location.port || { 'http:': '80', 'https:': '443' }[location.protocol];
  const o = all[location.protocol + '//' + location.hostname + ':' + port];
  if (!o || window !== top) return;
  try {
    if (sessionStorage.getItem('__oko_seeded')) return;
    localStorage.clear();
    for (const k in o.local) localStorage.setItem(k, o.local[k]);
    for (const k in o.session) sessionStorage.setItem(k, o.session[k]);
    sessionStorage.setItem('__oko_seeded', '1');
  } catch {}
})(%s)`

// storageSeed reads the storage of one open tab per origin, the caller's own
// tab first. It only reads; a tab that does not answer is passed over.
func (s *session) storageSeed(origins []string) string {
	ts, err := s.tabs()
	if err != nil {
		return ""
	}
	slices.SortStableFunc(ts, func(a, b *proto.TargetTargetInfo) int {
		return s.tabRank(a) - s.tabRank(b)
	})
	all := map[string]json.RawMessage{}
	for _, t := range ts {
		o := originOf(t.URL)
		if all[o] != nil || !slices.Contains(origins, o) {
			continue
		}
		got := make(chan []byte, 1)
		go func() {
			p, err := s.b.PageFromTarget(t.TargetID)
			if err != nil {
				got <- nil
				return
			}
			raw, _ := evalJSON(p, readStorageJS)
			got <- raw
		}()
		select {
		case raw := <-got:
			if raw != nil {
				all[o] = raw
			}
		case <-time.After(3 * time.Second):
		}
	}
	if len(all) == 0 {
		return ""
	}
	b, _ := json.Marshal(all)
	return fmt.Sprintf(seedJS, b)
}

func (s *session) tabRank(t *proto.TargetTargetInfo) int {
	switch {
	case string(t.TargetID) == s.me.Tab:
		return 0
	case s.me.Owns(string(t.TargetID)):
		return 1
	}
	return 2
}

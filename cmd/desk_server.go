package cmd

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

//go:embed desk.html
var deskHTML string

const deskIdle = 30 * time.Minute

// deskServer serves the page to one person on this machine. 'oko desk' gets a
// one-time ticket with the secret from a 0600 file; the ticket buys the browser
// a cookie. Other hosts, origins and cookies are refused.
type deskServer struct {
	addr, secret, cookie string

	mu      sync.Mutex
	tickets map[string]time.Time
	seen    time.Time
	showing map[string]bool
}

func token() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (s *deskServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	refuse := func(why string) { http.Error(w, "oko desk: "+why, http.StatusForbidden) }
	if r.Host != s.addr {
		refuse("wrong host")
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	origin := r.Header.Get("Origin")
	if r.URL.Path == "/ticket" {
		if r.Method != http.MethodPost || origin != "" || !same(r.Header.Get("X-Oko-Secret"), s.secret) {
			refuse("no")
			return
		}
		t := token()
		s.mu.Lock()
		s.tickets[t], s.seen = time.Now().Add(time.Minute), time.Now()
		s.mu.Unlock()
		fmt.Fprint(w, t)
		return
	}
	if r.URL.Path == "/in" {
		t := r.URL.Query().Get("t")
		s.mu.Lock()
		exp, ok := s.tickets[t]
		delete(s.tickets, t)
		s.mu.Unlock()
		if !ok || time.Now().After(exp) {
			refuse("this link was used or is old; run 'oko desk' again")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "oko_desk", Value: s.cookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		// A page of our own, not a redirect: the strict cookie is not sent on
		// a redirect that another site began.
		h.Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><meta http-equiv="refresh" content="0;url=/">`)
		return
	}
	if c, err := r.Cookie("oko_desk"); err != nil || !same(c.Value, s.cookie) {
		refuse("run 'oko desk' to open this page")
		return
	}
	s.mu.Lock()
	s.seen = time.Now()
	s.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/":
		n := token()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; style-src 'nonce-"+n+"'; script-src 'nonce-"+n+"'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		fmt.Fprint(w, strings.ReplaceAll(deskHTML, "{{nonce}}", n))
	case r.Method == http.MethodGet && r.URL.Path == "/list":
		ps, never, err := deskList()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		type row struct {
			*problem
			Waits   bool `json:"waits"`
			Showing bool `json:"showing"`
			Age     int  `json:"age"`
		}
		rows := []row{}
		s.mu.Lock()
		for _, p := range ps {
			rows = append(rows, row{p, p.waited(), s.showing[p.ID], int(time.Since(p.Last).Seconds())})
		}
		s.mu.Unlock()
		sites := []string{}
		for k := range never {
			sites = append(sites, k)
		}
		slices.Sort(sites)
		h.Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"problems": rows, "never": sites})
	case r.Method == http.MethodPost && r.URL.Path == "/act":
		if origin != "http://"+s.addr {
			refuse("wrong origin")
			return
		}
		var a struct{ ID, Do, Answer, Site string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&a); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := s.act(a.ID, a.Do, a.Answer, a.Site); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (s *deskServer) act(id, do, answer, site string) error {
	switch do {
	case "show":
		return s.show(id)
	case "done":
		return deskClose(id, "solved", answer)
	case "skip":
		return deskClose(id, "skipped", "")
	case "never":
		return deskEdit(func(d *deskData) {
			it := d.find(id)
			if it == nil || it.Site == "" {
				return
			}
			d.Never[it.Site] = time.Now()
			for _, p := range d.Problems {
				if p.State == "open" && p.Site == it.Site {
					p.State, p.Last = "skipped", time.Now()
				}
			}
		})
	case "allow":
		return deskEdit(func(d *deskData) { delete(d.Never, site) })
	}
	return errors.New("unknown action")
}

// show runs the tab part as its own oko command: it has a profile, a lease and
// a browser connection of its own, and lives until the check is passed.
func (s *deskServer) show(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.showing[id] {
		return nil
	}
	var why strings.Builder
	c := exec.Command(chrome.SelfExe(), "_deskshow", id, "--session", "desk")
	c.Stderr = &why
	if err := c.Start(); err != nil {
		return err
	}
	s.showing[id] = true
	go func() {
		err := c.Wait()
		s.mu.Lock()
		delete(s.showing, id)
		s.mu.Unlock()
		note := ""
		if err != nil {
			if note = strings.TrimSpace(why.String()); note == "" {
				note = err.Error()
			}
		}
		_ = deskEdit(func(d *deskData) {
			if p := d.find(id); p != nil {
				p.Note = note
			}
		})
	}()
	return nil
}

type deskRecord struct{ Addr, Secret string }

func deskRecordPath() string { return filepath.Join(deskDir(), "server.json") }

var deskServeCmd = &cobra.Command{
	Use: "_desk", Hidden: true, Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := deskEdit(func(*deskData) {}); err != nil {
			return err
		}
		lf, err := os.OpenFile(filepath.Join(deskDir(), "server.lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		defer lf.Close()
		if syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return nil // another one serves
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		s := &deskServer{addr: ln.Addr().String(), secret: token(), cookie: token(), tickets: map[string]time.Time{}, seen: time.Now(), showing: map[string]bool{}}
		b, _ := json.Marshal(deskRecord{s.addr, s.secret})
		_ = os.Remove(deskRecordPath())
		if err := os.WriteFile(deskRecordPath(), b, 0o600); err != nil {
			return err
		}
		defer os.Remove(deskRecordPath())
		srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			for {
				time.Sleep(5 * time.Second)
				s.mu.Lock()
				idle := time.Since(s.seen) > deskIdle && len(s.showing) == 0
				s.mu.Unlock()
				if _, err := os.Stat(deskRecordPath()); idle || err != nil {
					_ = srv.Shutdown(context.Background())
					return
				}
			}
		}()
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	},
}

// deskTicket asks the running server for a link; it fails when none runs.
func deskTicket() (string, error) {
	b, err := os.ReadFile(deskRecordPath())
	if err != nil {
		return "", err
	}
	var rec deskRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+rec.Addr+"/ticket", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-Oko-Secret", rec.Secret)
	res, err := (&http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{}}).Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	t, err := io.ReadAll(io.LimitReader(res.Body, 200))
	if err != nil || res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the desk answered %s", res.Status)
	}
	return "http://" + rec.Addr + "/in?t=" + string(t), nil
}

func openDesk() error {
	link, err := deskTicket()
	if err != nil {
		if err := os.MkdirAll(deskDir(), 0o700); err != nil {
			return err
		}
		logf, err := createPrivate(filepath.Join(deskDir(), "server.log"))
		if err != nil {
			return err
		}
		defer logf.Close()
		c := exec.Command(chrome.SelfExe(), "_desk")
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		c.Stdout, c.Stderr = logf, logf
		if err := c.Start(); err != nil {
			return err
		}
		go func() { _ = c.Wait() }()
		for i := 0; i < 50; i++ {
			time.Sleep(100 * time.Millisecond)
			if link, err = deskTicket(); err == nil {
				break
			}
		}
		if link == "" {
			return fmt.Errorf("the desk did not start; see %s", logf.Name())
		}
	}
	if os.Getenv("OKO_DESK") == "1" || jsonOutput {
		fmt.Fprintln(stdout, link)
		return nil
	}
	open := "open"
	if _, err := exec.LookPath(open); err != nil {
		open = "xdg-open"
	}
	if err := exec.Command(open, link).Run(); err != nil {
		fmt.Fprintln(stdout, "open this once: "+link)
		return nil
	}
	ps, _, err := deskList()
	fmt.Fprintf(stdout, "desk opened: %d waiting\n", len(ps))
	return err
}

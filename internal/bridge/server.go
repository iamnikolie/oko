package bridge

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iamnikolie/oko/extension"
	"golang.org/x/net/websocket"
)

// maxMessage bounds one websocket message (a full-page screenshot is a few MB
// of base64).
const maxMessage = 128 << 20

// extCallTimeout bounds one request to the extension when the caller set no
// deadline of its own.
const extCallTimeout = 60 * time.Second

// Tab is a tab the user handed to oko (or oko opened with the user's leave).
type Tab struct {
	TabID    int    `json:"tabId"`
	TargetID string `json:"targetId"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	// Own marks a tab oko opened itself (only with the popup's opt-in).
	Own bool `json:"own"`
	// Pin is the site (host, with a non-default port) a handed-over tab is
	// bound to: the extension lets go of the tab once it shows another site,
	// and neither side navigates it to one. "" for oko's own tabs, and for a
	// blank tab until it opens its first site.
	Pin string `json:"pin,omitempty"`
}

// Status is what 'oko ext status' and 'oko status' show: the bridge, and the
// oko profile Profile asked about (its pairing, link and tabs).
type Status struct {
	Port      int    `json:"port"`
	PID       int    `json:"pid"`
	Profile   string `json:"profile"`
	Paired    bool   `json:"paired"`
	Origin    string `json:"origin,omitempty"`
	CodeOpen  bool   `json:"code_open"`
	CodeFor   string `json:"code_for,omitempty"`
	Connected bool   `json:"connected"`
	// Ready: connected and the extension has reported its tabs; until then
	// the tab list may be empty only because it has not arrived yet.
	Ready   bool   `json:"ready"`
	Version string `json:"extension_version,omitempty"`
	// Build is the build of the extension files this bridge carries;
	// ExtBuild the build the connected extension runs (see extension.Build).
	Build    string `json:"build"`
	ExtBuild string `json:"extension_build,omitempty"`
	Browser  string `json:"browser,omitempty"`
	AllowNew bool   `json:"allow_new_tabs"`
	Tabs     []Tab  `json:"tabs"`
	// Gone: tabs that left the list lately, and why (newest last).
	Gone    []GoneTab `json:"gone,omitempty"`
	Clients int       `json:"clients"` // oko commands attached, every profile
	// Replace: this bridge takes /control/replace, so a newer oko can swap
	// it out only while it is idle (see Server.replace). A bridge without it
	// is never stopped by Ensure.
	Replace bool `json:"replace"`
	// Links is every paired profile.
	Links []Link `json:"links"`
}

// Link is one paired oko profile (a Chrome profile with the extension).
type Link struct {
	Name      string    `json:"name"`
	Connected bool      `json:"connected"`
	Version   string    `json:"extension_version,omitempty"`
	Browser   string    `json:"browser,omitempty"`
	ExtBuild  string    `json:"extension_build,omitempty"`
	Tabs      int       `json:"tabs"`
	PairedAt  time.Time `json:"paired_at"`
}

// Server is the bridge between oko commands and the extension.
type Server struct {
	port   int
	secret string
	pair   *Pairing
	// unpacked is the folder the extension loads from; the bridge names it
	// to an extension that runs another build.
	unpacked string

	mu sync.Mutex
	// hubs: one per paired oko profile, each with its own extension link,
	// tabs and client sessions, so several Chrome profiles are driven at
	// the same time without taking each other's place.
	hubs map[string]*hub

	// CLI authentication: pending handshakes by bridge nonce, and tickets.
	authPending map[string]pendingAuth
	tickets     map[string]time.Time // ticket → expiry

	// attached counts /cdp connections from the moment they are admitted
	// (before the websocket handshake) until they close. draining is set by
	// a replacement that found none: from then on no command is admitted
	// and the process ends. Both under mu, so a replacement and an
	// admission never miss each other.
	attached int
	draining bool
	// extWaiting counts /ext connections still in their handshake.
	extWaiting int
	// exit ends the process after a stop or replacement (tests swap it).
	exit func()
}

type pendingAuth struct {
	nonceCLI string
	exp      time.Time
}

const (
	// ticketTTL is how long a CLI ticket lives after its last use.
	ticketTTL = 15 * time.Minute
	// authTTL bounds a half-done CLI handshake.
	authTTL = 30 * time.Second
	// maxPending and maxTickets bound the tables against a local flood.
	maxPending = 64
	maxTickets = 256
)

// NewServer prepares a bridge on port with the given client secret and
// pairing store.
func NewServer(port int, secret string, pair *Pairing) *Server {
	return &Server{
		port: port, secret: secret, pair: pair,
		hubs: map[string]*hub{},

		authPending: map[string]pendingAuth{},
		tickets:     map[string]time.Time{},
		exit:        func() { os.Exit(0) },
	}
}

// Serve runs the bridge on the listener until it is closed.
func (s *Server) Serve(ln net.Listener) error {
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	err := srv.Serve(ln)
	if errors.Is(err, net.ErrClosed) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Handler routes the bridge's endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/ext", s.guard(false, s.extHandler()))
	mux.Handle("/cdp/", s.guard(true, s.admit(s.cdpHandler())))
	mux.Handle("/control/", s.guard(true, http.HandlerFunc(s.control)))
	return mux
}

// guard admits only loopback requests addressed to the bridge by name
// (DNS-rebinding defence). Client endpoints also refuse any request that
// carries an Origin: browsers always send one, oko commands never do, so a web
// page cannot reach them even if it learnt the secret.
func (s *Server) guard(client bool, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if host != "127.0.0.1:"+strconv.Itoa(s.port) && host != "localhost:"+strconv.Itoa(s.port) {
			http.Error(w, "oko bridge: wrong host", http.StatusForbidden)
			return
		}
		if ip, _, err := net.SplitHostPort(r.RemoteAddr); err != nil || !net.ParseIP(ip).IsLoopback() {
			http.Error(w, "oko bridge: loopback only", http.StatusForbidden)
			return
		}
		if client {
			if r.Header.Get("Origin") != "" {
				http.Error(w, "oko bridge: browsers may not use this endpoint", http.StatusForbidden)
				return
			}
			if !strings.HasPrefix(r.URL.Path, "/control/auth/") && !s.ticketOK(r) {
				http.Error(w, "oko bridge: no valid ticket", http.StatusUnauthorized)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// errDraining is what a command hears from a bridge on its way out.
var errDraining = errors.New("the oko bridge is being replaced by a newer oko: run the command again")

// admit counts a /cdp connection for its whole life, or refuses it once a
// replacement has begun.
func (s *Server) admit(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		if s.draining {
			s.mu.Unlock()
			http.Error(w, "oko bridge: "+errDraining.Error(), http.StatusServiceUnavailable)
			return
		}
		s.attached++
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.attached--
			s.mu.Unlock()
		}()
		h.ServeHTTP(w, r)
	})
}

// replace is the conditional stop a newer oko asks for: only this very
// bridge (pid and build as the caller saw them in its status), only with no
// command attached and no pairing code open. In one step under mu it then
// starts draining, so a command arriving after the check is refused instead
// of being cut off when the process ends.
func (s *Server) replace(pid int, build string) error {
	if pid != os.Getpid() || build != extension.Build() {
		return errors.New("not the bridge the caller saw")
	}
	s.mu.Lock() // lock order: s.mu, then the pairing's own
	defer s.mu.Unlock()
	if open, _ := s.pair.CodeOpen(); open {
		return errors.New("busy: a pairing code is open")
	}
	if s.draining {
		return errors.New("already being replaced")
	}
	if s.attached > 0 {
		return fmt.Errorf("busy: %d oko command(s) attached", s.attached)
	}
	s.draining = true
	return nil
}

// ticketOK checks the ticket a CLI got from the handshake (header, or the
// /cdp/<ticket> path) and extends its life.
func (s *Server) ticketOK(r *http.Request) bool {
	t := r.Header.Get("X-Oko-Ticket")
	if strings.HasPrefix(r.URL.Path, "/cdp/") {
		t = strings.TrimPrefix(r.URL.Path, "/cdp/")
	}
	if t == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, exp := range s.tickets {
		if constEq(k, t) {
			if time.Now().After(exp) {
				delete(s.tickets, k)
				return false
			}
			s.tickets[k] = time.Now().Add(ticketTTL)
			return true
		}
	}
	return false
}

// authStart is the bridge's half of the CLI handshake: it proves it holds
// the client secret before the CLI proves anything.
func (s *Server) authStart(nonceCLI string) (map[string]string, error) {
	if !validNonce(nonceCLI) {
		return nil, errors.New("bad nonce")
	}
	nonce, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	now := time.Now()
	for k, p := range s.authPending {
		if now.After(p.exp) {
			delete(s.authPending, k)
		}
	}
	if len(s.authPending) >= maxPending {
		s.mu.Unlock()
		return nil, errors.New("too many handshakes in flight")
	}
	s.authPending[nonce] = pendingAuth{nonceCLI: nonceCLI, exp: now.Add(authTTL)}
	s.mu.Unlock()
	return map[string]string{"nonce": nonce, "proof": hmacHex([]byte(s.secret), cliBridgeMsg(nonceCLI, nonce))}, nil
}

// authFinish checks the CLI's proof and hands out a ticket.
func (s *Server) authFinish(nonce, proof string) (map[string]string, error) {
	s.mu.Lock()
	p, ok := s.authPending[nonce]
	delete(s.authPending, nonce)
	s.mu.Unlock()
	if !ok || time.Now().After(p.exp) || !hmacOK([]byte(s.secret), cliClientMsg(p.nonceCLI, nonce), proof) {
		return nil, errors.New("bad proof")
	}
	ticket, err := randomHex(32)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	now := time.Now()
	for k, exp := range s.tickets {
		if now.After(exp) {
			delete(s.tickets, k)
		}
	}
	if len(s.tickets) >= maxTickets {
		var oldest string
		for k, exp := range s.tickets {
			if oldest == "" || exp.Before(s.tickets[oldest]) {
				oldest = k
			}
		}
		delete(s.tickets, oldest)
	}
	s.tickets[ticket] = now.Add(ticketTTL)
	s.mu.Unlock()
	return map[string]string{"ticket": ticket}, nil
}

// control is the small HTTP API the oko CLI uses.
func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "oko bridge: POST only", http.StatusMethodNotAllowed)
		return
	}
	write := func(v interface{}, err error) {
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	var body struct {
		Nonce string `json:"nonce"`
		Proof string `json:"proof"`
		PID   int    `json:"pid"`
		Build string `json:"build"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	profile := requestProfile(r)
	switch strings.TrimPrefix(r.URL.Path, "/control/") {
	case "auth/start":
		res, err := s.authStart(body.Nonce)
		if err != nil {
			http.Error(w, "oko bridge: "+err.Error(), http.StatusBadRequest)
			return
		}
		write(res, nil)
	case "auth/finish":
		res, err := s.authFinish(body.Nonce, body.Proof)
		if err != nil {
			http.Error(w, "oko bridge: "+err.Error(), http.StatusUnauthorized)
			return
		}
		write(res, nil)
	case "status":
		write(s.Status(profile), nil)
	case "pair":
		s.mu.Lock() // with replace: a code is opened before or refused after
		var code string
		err := errDraining
		if !s.draining {
			code, err = s.pair.NewCode(profile)
		}
		s.mu.Unlock()
		write(map[string]string{"code": code}, err)
	case "unpair":
		// By the exact name: never another profile's pairing by fallback.
		if _, ok := s.pair.Get(profile); !ok {
			write(nil, errors.New("oko profile "+profile+" is not paired"))
			return
		}
		err := s.pair.Unpair(profile)
		s.hub(profile).dropExt("unpaired")
		write(map[string]bool{"ok": true}, err)
	case "release":
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		_, err := s.hub(s.pair.Resolve(profile)).extCall(ctx, extReq{Op: "releaseAll"})
		write(map[string]bool{"ok": err == nil}, err)
	case "stop":
		write(map[string]bool{"ok": true}, nil)
		s.exitSoon()
	case "replace":
		if err := s.replace(body.PID, body.Build); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		logf("replaced by a newer oko (extension build %s → another)", extension.Build())
		write(map[string]bool{"ok": true}, nil)
		s.exitSoon()
	default:
		http.NotFound(w, r)
	}
}

// exitSoon ends the process once the answer is out.
func (s *Server) exitSoon() {
	go func() {
		time.Sleep(100 * time.Millisecond)
		s.exit()
	}()
}

// Status reports, for the oko profile name, its pairing, its extension link
// and the tabs it may drive, and every paired profile in short.
func (s *Server) Status(name string) Status {
	name = s.pair.Resolve(name)
	open, codeFor := s.pair.CodeOpen()
	st := Status{Port: s.port, PID: os.Getpid(), Profile: name, CodeOpen: open, CodeFor: codeFor, Build: extension.Build(), Replace: true}
	if e, ok := s.pair.Get(name); ok {
		st.Paired, st.Origin = true, e.Origin
	}
	h := s.hub(name)
	h.mu.Lock()
	st.Connected, st.Ready = h.ext != nil, h.ext != nil && h.tabsSeen
	st.AllowNew, st.Version, st.Browser, st.ExtBuild = h.allowNew, h.version, h.product, h.extBuild
	st.Tabs = h.tabListLocked()
	st.Gone = append([]GoneTab(nil), h.gone...)
	h.mu.Unlock()
	s.mu.Lock()
	hubs := make([]*hub, 0, len(s.hubs))
	for _, o := range s.hubs {
		hubs = append(hubs, o)
	}
	s.mu.Unlock()
	for _, o := range hubs {
		o.mu.Lock()
		st.Clients += len(o.clients)
		o.mu.Unlock()
	}
	for _, e := range s.pair.All() {
		l := Link{Name: e.Name, PairedAt: e.PairedAt}
		h := s.hub(e.Name)
		h.mu.Lock()
		l.Connected, l.Version, l.Browser, l.ExtBuild, l.Tabs = h.ext != nil, h.version, h.product, h.extBuild, len(h.tabs)
		h.mu.Unlock()
		st.Links = append(st.Links, l)
	}
	return st
}

// hub returns the hub of oko profile name, making it on first use.
func (s *Server) hub(name string) *hub {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hubs[name]
	if h == nil {
		h = newHub(name)
		s.hubs[name] = h
	}
	return h
}

func (s *hub) tabListLocked() []Tab {
	out := make([]Tab, 0, len(s.tabs))
	for _, t := range s.tabs {
		out = append(out, *t)
	}
	sortTabs(out)
	return out
}

// tabList is the hub's handed-over tabs.
func (s *hub) tabList() []Tab {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tabListLocked()
}

// requestProfile is the oko profile a CLI request is for: the X-Oko-Profile
// header or the profile query parameter, else DefaultName.
func requestProfile(r *http.Request) string {
	p := r.Header.Get("X-Oko-Profile")
	if p == "" {
		p = r.URL.Query().Get("profile")
	}
	if !nameRe.MatchString(p) {
		return DefaultName
	}
	return p
}

func sortTabs(ts []Tab) {
	for i := 1; i < len(ts); i++ {
		for j := i; j > 0 && ts[j].TabID < ts[j-1].TabID; j-- {
			ts[j], ts[j-1] = ts[j-1], ts[j]
		}
	}
}

var errExtOffline = errors.New("the oko extension is not connected (is Chrome running with the extension paired? its popup shows the link)")

func newWS(h func(*websocket.Conn)) websocket.Server {
	return websocket.Server{
		// The guard has already checked host, loopback and Origin.
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler: func(c *websocket.Conn) {
			c.MaxPayloadBytes = maxMessage
			h(c)
		},
	}
}

func constEq(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func logf(format string, args ...interface{}) { log.Printf(format, args...) }

package chrome

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/proxy"
)

// Chrome takes a proxy only as host:port: no credentials on the command line,
// and answering auth challenges over CDP would need a connection that lives
// as long as the browser. So a proxied profile points Chrome at a small local
// relay (a detached "oko _proxy" process) that adds the upstream credentials.
// The relay re-reads the profile's proxy for every new connection, so
// switching the upstream (another exit IP) needs no browser restart.

// ParseProxy normalizes a proxy URL: "host:port" means http, and the scheme
// must be one oko can relay.
func ParseProxy(s string) (*url.URL, error) {
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		// url.Parse quotes the whole URL, password included, in its error.
		return nil, errors.New("bad proxy URL: cannot parse (check escaping of the password)")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("proxy scheme %q not supported (http, https, socks5)", u.Scheme)
	}
	if u.Hostname() == "" || u.Port() == "" {
		return nil, errors.New("proxy URL needs host and port, e.g. http://user:pass@host:8080")
	}
	return u, nil
}

// RedactProxy prints a proxy URL with its password masked.
func RedactProxy(s string) string {
	u, err := ParseProxy(s)
	if err != nil {
		return "<invalid>"
	}
	if _, ok := u.User.Password(); ok {
		return u.Scheme + "://" + url.User(u.User.Username()).String() + ":***@" + u.Host
	}
	return u.String()
}

func (p *Profile) relayPortPath() string   { return filepath.Join(p.Dir, "proxy.port") }
func (p *Profile) relayRecordPath() string { return filepath.Join(p.Dir, "relay.proc") }
func (p *Profile) RelayLogPath() string    { return filepath.Join(p.Dir, "proxy.log") }

// RelayPort returns the port of this profile's live relay, or 0.
func (p *Profile) RelayPort() int {
	if OwnedPID(p.relayRecordPath()) == 0 {
		return 0
	}
	b, err := os.ReadFile(p.relayPortPath())
	if err != nil {
		return 0
	}
	port, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if port <= 0 {
		return 0
	}
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		return 0
	}
	c.Close()
	return port
}

// ensureRelay starts the profile's relay unless one is running, and returns
// its port.
func (p *Profile) ensureRelay() (int, error) {
	if port := p.RelayPort(); port > 0 {
		return port, nil
	}
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	_ = os.Remove(p.relayPortPath())
	logf, err := os.OpenFile(p.RelayLogPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	defer logf.Close()
	c := exec.Command(self, "_proxy", "--profile", p.Name)
	c.Stdout, c.Stderr = logf, logf
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return 0, fmt.Errorf("start proxy relay: %w", err)
	}
	go func() { _ = c.Wait() }()
	if err := RecordProc(p.relayRecordPath(), c.Process.Pid, self, time.Time{}); err != nil {
		_ = c.Process.Kill() // our own child, not yet reaped: its pid is still ours
		return 0, fmt.Errorf("start proxy relay: %w", err)
	}
	for i := 0; i < 50; i++ {
		time.Sleep(100 * time.Millisecond)
		if port := p.RelayPort(); port > 0 {
			return port, nil
		}
	}
	return 0, fmt.Errorf("proxy relay did not start; see %s", p.RelayLogPath())
}

// StopRelay ends the profile's relay, if any.
func (p *Profile) StopRelay() {
	SignalOwned(p.relayRecordPath(), syscall.SIGTERM)
	_ = os.Remove(p.relayRecordPath())
}

// ServeRelay runs the relay for the named profile until its Chrome is gone.
func ServeRelay(name string) error {
	p, err := Load(name)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.WriteFile(p.relayPortPath(), []byte(strconv.Itoa(port)), 0o600); err != nil {
		return err
	}
	r := &relay{name: name}
	go r.watch(ln)
	log.Printf("relay on 127.0.0.1:%d", port)
	srv := &http.Server{Handler: r, ReadHeaderTimeout: 30 * time.Second}
	err = srv.Serve(ln)
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Limits that keep a stuck peer or a runaway page from holding the relay's
// resources for good.
const (
	maxRelayConns = 256 // concurrent client connections served
	dialTimeout   = 30 * time.Second
	tlsTimeout    = 15 * time.Second
	headerTimeout = 60 * time.Second
	idleConnTime  = 90 * time.Second
)

// tunnelIdle closes a CONNECT tunnel that has moved no bytes either way for
// this long.
const tunnelIdle = 5 * time.Minute

type relay struct {
	name string
	mu   sync.Mutex
	raw  string
	up   *url.URL // nil: direct
	tr   *http.Transport
	// lastNote is the last refusal logged, see noteOnce.
	lastNote string
	active   atomic.Int32  // connections being served
	limit    int           // cap on active; 0 means maxRelayConns
	idle     time.Duration // tunnel idle limit; 0 means tunnelIdle
}

// watch closes the listener once the profile's Chrome has been gone for a
// while (a grace period covers the launch itself).
func (r *relay) watch(ln net.Listener) {
	time.Sleep(30 * time.Second)
	gone := 0
	for {
		p, err := Load(r.name)
		if err == nil && p.LockHolder() != 0 {
			gone = 0
		} else if gone++; gone >= 3 {
			log.Printf("chrome gone, relay exits")
			ln.Close()
			return
		}
		time.Sleep(2 * time.Second)
	}
}

// errNoUpstream: the profile's state or proxy cannot be used. The relay
// refuses connections then; going direct would browse from the real address.
var errNoUpstream = errors.New("upstream proxy unavailable")

// noteOnce logs msg unless it was the last thing logged, so a profile that
// stays broken does not fill proxy.log with one line per connection.
func (r *relay) noteOnce(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastNote != msg {
		r.lastNote = msg
		log.Print(msg)
	}
}

// upstream returns the current upstream proxy (nil only when the profile's
// proxy is explicitly empty: direct) and the transport for plain-HTTP
// requests through it. It fails when the profile cannot be loaded or its
// proxy cannot be parsed. The log lines never carry the proxy URL.
func (r *relay) upstream() (*url.URL, *http.Transport, error) {
	p, err := Load(r.name)
	if err != nil {
		r.noteOnce("profile state unreadable, refusing connections: " + err.Error())
		return nil, nil, errNoUpstream
	}
	raw := p.State.Proxy
	var up *url.URL
	if raw != "" {
		if up, err = ParseProxy(raw); err != nil {
			r.noteOnce("profile proxy invalid, refusing connections: " + err.Error())
			return nil, nil, errNoUpstream
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tr != nil && raw == r.raw {
		r.lastNote = ""
		return r.up, r.tr, nil
	}
	r.raw, r.up = raw, up
	if r.tr != nil {
		r.tr.CloseIdleConnections()
	}
	r.tr = &http.Transport{
		Proxy:                 http.ProxyURL(r.up),
		ForceAttemptHTTP2:     false,
		DialContext:           (&net.Dialer{Timeout: dialTimeout}).DialContext,
		TLSHandshakeTimeout:   tlsTimeout,
		ResponseHeaderTimeout: headerTimeout,
		IdleConnTimeout:       idleConnTime,
	}
	if r.up != nil {
		log.Printf("upstream %s", RedactProxy(raw))
	} else {
		log.Printf("upstream direct")
	}
	r.lastNote = ""
	return r.up, r.tr, nil
}

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func (r *relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	limit := r.limit
	if limit == 0 {
		limit = maxRelayConns
	}
	defer r.active.Add(-1)
	if int(r.active.Add(1)) > limit {
		http.Error(w, "oko proxy relay: too many connections", http.StatusServiceUnavailable)
		return
	}
	up, tr, err := r.upstream()
	if err != nil {
		http.Error(w, "oko proxy relay: upstream proxy unavailable (see proxy.log)", http.StatusBadGateway)
		return
	}
	if req.Method == http.MethodConnect {
		r.tunnel(w, req, up)
		return
	}
	if !req.URL.IsAbs() {
		http.Error(w, "oko proxy relay: absolute URL expected", http.StatusBadRequest)
		return
	}
	out := req.Clone(req.Context())
	out.RequestURI = ""
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	resp, err := tr.RoundTrip(out)
	if err != nil {
		log.Printf("%s %s: %v", req.Method, req.URL.Host, err)
		http.Error(w, "oko proxy relay: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, h := range hopHeaders {
		resp.Header.Del(h)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (r *relay) tunnel(w http.ResponseWriter, req *http.Request, up *url.URL) {
	ctx, cancel := context.WithTimeout(req.Context(), 30*time.Second)
	defer cancel()
	dst, rd, err := dialVia(ctx, up, req.Host)
	if err != nil {
		log.Printf("CONNECT %s: %v", req.Host, err)
		http.Error(w, "oko proxy relay: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		dst.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	src, buf, err := hj.Hijack()
	if err != nil {
		dst.Close()
		return
	}
	_, _ = src.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	idle := r.idle
	if idle == 0 {
		idle = tunnelIdle
	}
	both := [2]net.Conn{src, dst}
	touch(both, idle)
	go func() {
		// Bytes the browser already sent past the CONNECT head sit in buf.
		_, _ = io.Copy(dst, &idleReader{r: buf, conns: both, idle: idle})
		closeWrite(dst)
	}()
	_, _ = io.Copy(src, &idleReader{r: rd, conns: both, idle: idle})
	src.Close()
	dst.Close()
}

// touch pushes the idle deadline of both ends of a tunnel out by idle.
func touch(conns [2]net.Conn, idle time.Duration) {
	dl := time.Now().Add(idle)
	for _, c := range conns {
		_ = c.SetDeadline(dl)
	}
}

// idleReader moves a tunnel's idle deadline on every byte read in either
// direction, so a tunnel is cut only when both directions have been silent.
type idleReader struct {
	r     io.Reader
	conns [2]net.Conn
	idle  time.Duration
}

func (ir *idleReader) Read(p []byte) (int, error) {
	n, err := ir.r.Read(p)
	if n > 0 {
		touch(ir.conns, ir.idle)
	}
	return n, err
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		c.Close()
	}
}

// dialVia opens a tunnel to addr through the upstream proxy (or directly).
// The reader returned must be used for reading: it may hold bytes the
// upstream sent right after its CONNECT reply.
func dialVia(ctx context.Context, up *url.URL, addr string) (net.Conn, io.Reader, error) {
	d := &net.Dialer{Timeout: 15 * time.Second}
	if up == nil {
		c, err := d.DialContext(ctx, "tcp", addr)
		return c, c, err
	}
	switch up.Scheme {
	case "socks5", "socks5h":
		var auth *proxy.Auth
		if up.User != nil {
			pw, _ := up.User.Password()
			auth = &proxy.Auth{User: up.User.Username(), Password: pw}
		}
		sd, err := proxy.SOCKS5("tcp", up.Host, auth, d)
		if err != nil {
			return nil, nil, err
		}
		c, err := sd.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
		return c, c, err
	}
	c, err := d.DialContext(ctx, "tcp", up.Host)
	if err != nil {
		return nil, nil, err
	}
	if up.Scheme == "https" {
		tc := tls.Client(c, &tls.Config{ServerName: up.Hostname()})
		if err := tc.HandshakeContext(ctx); err != nil {
			c.Close()
			return nil, nil, err
		}
		c = tc
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	head := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n"
	if up.User != nil {
		pw, _ := up.User.Password()
		head += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(up.User.Username()+":"+pw)) + "\r\n"
	}
	if _, err := c.Write([]byte(head + "\r\n")); err != nil {
		c.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		c.Close()
		return nil, nil, fmt.Errorf("upstream proxy answered %s", resp.Status)
	}
	_ = c.SetDeadline(time.Time{})
	return c, br, nil
}

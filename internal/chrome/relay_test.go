package chrome

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// A proxy URL that fails to parse must not echo itself: its password would
// land on stderr and in proxy.log.
func TestParseProxyErrorOmitsPassword(t *testing.T) {
	for _, raw := range []string{
		"http://user:s3cr3t%zzpw@host:8080",
		"user:s3cr3t%zzpw@host:8080",
		"socks5://user:s3cr3t@ho st:1080",
	} {
		_, err := ParseProxy(raw)
		if err == nil {
			t.Fatalf("ParseProxy(%q) accepted a bad URL", raw)
		}
		for _, leak := range []string{"s3cr3t", "user", "host"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("ParseProxy(%q) error leaks %q: %v", raw, leak, err)
			}
		}
	}
}

// profileState sets up an isolated home and writes the named profile's
// state.json verbatim.
func profileState(t *testing.T, name, state string) string {
	t.Helper()
	t.Setenv("OKO_HOME", t.TempDir())
	dir := filepath.Join(Home(), "profiles", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A state.json that does not parse is an error, never "no proxy": the next
// Save would overwrite it, and a relay reading it would go direct.
func TestLoadCorruptState(t *testing.T) {
	const corrupt = `{"proxy": "http://u:p@h:80", `
	path := profileState(t, "p", corrupt)
	_, err := Load("p")
	if err == nil {
		t.Fatal("Load accepted a corrupt state.json")
	}
	if !strings.Contains(err.Error(), "state.json") {
		t.Errorf("error does not name the file: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != corrupt {
		t.Errorf("Load touched the corrupt state.json: %q", b)
	}

	// Absent state is a fresh profile, not an error.
	if _, err := Load("fresh"); err != nil {
		t.Errorf("Load of a new profile: %v", err)
	}
}

// launch must not start a browser for a profile whose state cannot be read:
// the state decides whether Chrome goes through the relay.
func TestLaunchRefusesUnreadableState(t *testing.T) {
	path := profileState(t, "p", `{}`)
	p, err := Load("p")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A browser that cannot start, so a launch that does not refuse fails
	// elsewhere (and never opens a real Chrome).
	t.Setenv("OKO_CHROME", filepath.Join(t.TempDir(), "no-such-chrome"))
	_, err = p.launch(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "state.json") {
		t.Fatalf("launch with unreadable state: %v", err)
	}
}

// target is a plain-TCP listener that counts connections: a relay that goes
// direct against a refused proxy configuration shows up as a dial here.
type target struct {
	addr  string
	dials atomic.Int32
}

func newTarget(t *testing.T) *target {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{addr: ln.Addr().String()}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			tg.dials.Add(1)
			go func() {
				defer c.Close()
				_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
			}()
		}
	}()
	return tg
}

// through sends a plain request and a CONNECT for tg through the relay and
// returns both status codes.
func (tg *target) through(r *relay) (get, connect int) {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+tg.addr+"/", nil))
	get = rec.Code
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodConnect, tg.addr, nil))
	return get, rec.Code
}

// A profile whose proxy cannot be used must get no connection at all, not
// one from the machine's own address.
func TestRelayFailsClosed(t *testing.T) {
	tg := newTarget(t)
	for _, c := range []struct{ name, state string }{
		{"unparsable proxy", `{"proxy":"http://user:s3cr3t%zzpw@127.0.0.1:8080"}`},
		{"unsupported scheme", `{"proxy":"ftp://127.0.0.1:21"}`},
		{"corrupt state", `{"proxy":"http://127.0.0.1:8080",`},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := profileState(t, "p", c.state)
			r := &relay{name: "p"}
			before := tg.dials.Load()
			get, connect := tg.through(r)
			if get != http.StatusBadGateway || connect != http.StatusBadGateway {
				t.Errorf("GET %d, CONNECT %d; want 502 for both", get, connect)
			}
			if n := tg.dials.Load() - before; n != 0 {
				t.Errorf("relay dialed the target directly %d times", n)
			}

			// Fixing the profile brings the relay back without a restart.
			if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if get, _ := tg.through(r); get != http.StatusOK {
				t.Errorf("GET after the profile was fixed: %d", get)
			}
		})
	}
}

// Direct is only for a profile whose proxy is explicitly empty.
func TestRelayDirectWhenProxyEmpty(t *testing.T) {
	tg := newTarget(t)
	profileState(t, "p", `{"proxy":""}`)
	if get, _ := tg.through(&relay{name: "p"}); get != http.StatusOK {
		t.Fatalf("GET with no proxy configured: %d", get)
	}
	if tg.dials.Load() == 0 {
		t.Fatal("relay did not reach the target")
	}
}

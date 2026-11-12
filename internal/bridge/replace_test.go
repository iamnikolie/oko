package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/cdp"
	"github.com/iamnikolie/oko/extension"
)

// dialCDPClosable is dialCDP with a way to hang up.
func dialCDPClosable(t *testing.T, b *testBridge) (*cdpConn, func()) {
	t.Helper()
	u, err := b.client().CDPURL(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ws := new(cdp.WebSocket)
	if err := ws.Connect(context.Background(), u, nil); err != nil {
		t.Fatalf("dial /cdp: %v", err)
	}
	c := cdp.New().Start(ws)
	go func() {
		for range c.Event() {
		}
	}()
	return &cdpConn{c: c}, func() { _ = ws.Close() }
}

// stillRunning fails the test if the bridge ends its process within a moment.
func stillRunning(t *testing.T, b *testBridge) {
	t.Helper()
	select {
	case <-b.exited:
		t.Fatal("the bridge ended its process")
	case <-time.After(300 * time.Millisecond):
	}
}

func attachedCount(b *testBridge) int {
	b.srv.mu.Lock()
	defer b.srv.mu.Unlock()
	return b.srv.attached
}

// TestReplaceKeepsLateClient is the interleaving from review T-351: the CLI
// reads a status with no clients, a command attaches, then the CLI asks for
// the replacement. The bridge must refuse it and keep the command's link.
func TestReplaceKeepsLateClient(t *testing.T) {
	b := newTestBridge(t)
	ctx := context.Background()
	c := b.client()
	st, err := c.Status(ctx)
	if err != nil || st.Clients != 0 || !st.Replace {
		t.Fatalf("status %+v %v", st, err)
	}

	late, closeLate := dialCDPClosable(t, b) // attaches after the status above
	waitUntil(t, func() bool { return attachedCount(b) == 1 })

	if err := c.Replace(ctx, st); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("replace with a command attached: %v", err)
	}
	stillRunning(t, b)
	if _, err := late.call(t, "", "Target.getTargets", nil); err != nil {
		t.Fatalf("the late command lost its link: %v", err)
	}
	if st2, _ := c.Status(ctx); st2.Clients != 1 {
		t.Fatalf("clients %d", st2.Clients)
	}

	// Once it is gone the same replacement goes through, and from then on
	// nothing new is admitted.
	closeLate()
	waitUntil(t, func() bool { return attachedCount(b) == 0 })
	if err := c.Replace(ctx, st); err != nil {
		t.Fatalf("replace when idle: %v", err)
	}
	select {
	case <-b.exited:
	case <-time.After(2 * time.Second):
		t.Fatal("an idle bridge did not end after replace")
	}
	u, err := c.CDPURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ws := new(cdp.WebSocket); ws.Connect(ctx, u, nil) == nil {
		_ = ws.Close()
		t.Fatal("a command was admitted while the bridge drains")
	}
	if attachedCount(b) != 0 {
		t.Fatal("a refused command was counted")
	}
	if _, err := c.NewCode(ctx); err == nil {
		t.Fatal("a pairing code was opened while the bridge drains")
	}
	if err := c.Replace(ctx, st); err == nil {
		t.Fatal("a second replace was accepted")
	}
}

// TestReplaceOnlyThatBridge: a replacement names the bridge it saw (pid and
// build); another one, and one with a pairing code open, refuses.
func TestReplaceOnlyThatBridge(t *testing.T) {
	b := newTestBridge(t)
	ctx := context.Background()
	c := b.client()
	st, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []Status{{PID: st.PID + 1, Build: st.Build}, {PID: st.PID, Build: "0000000000000000"}} {
		if err := c.Replace(ctx, other); err == nil {
			t.Fatalf("replace for %+v accepted", other)
		}
	}
	if _, err := c.NewCode(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Replace(ctx, st); err == nil || !strings.Contains(err.Error(), "pairing code") {
		t.Fatalf("replace with a code open: %v", err)
	}
	stillRunning(t, b)
}

// statusAs rewrites the bridge's status answers (as if it carried another
// build, or came from before Replace) and runs before() once, after the real
// status was taken and before the CLI reads it. It records which control
// calls reached the bridge.
type statusAs struct {
	build   string
	replace bool
	before  func()
	once    sync.Once
	mu      sync.Mutex
	calls   []string
	// replaced is the bridge's answer to replace.
	replaced string
}

func (s *statusAs) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/control/")
		s.mu.Lock()
		s.calls = append(s.calls, path)
		s.mu.Unlock()
		if path == "replace" {
			// The bridge checks the build it really carries.
			b, _ := io.ReadAll(r.Body)
			b = bytes.ReplaceAll(b, []byte(`"`+s.build+`"`), []byte(`"`+extension.Build()+`"`))
			r.Body = io.NopCloser(bytes.NewReader(b))
			r.ContentLength = int64(len(b))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			s.mu.Lock()
			s.replaced = rec.Body.String()
			s.mu.Unlock()
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		if path != "status" {
			h.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var st map[string]interface{}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &st) != nil {
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		st["build"] = s.build
		if s.replace {
			st["replace"] = true
		} else {
			delete(st, "replace")
		}
		if s.before != nil {
			s.once.Do(s.before)
		}
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(st)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(buf.Bytes())
	})
}

func (s *statusAs) called(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if c == path {
			return true
		}
	}
	return false
}

// TestEnsureKeepsLateClient: Ensure against a bridge of another build whose
// status said no clients, with a command attaching while that answer is on
// its way. Ensure asks for the replacement, the bridge refuses, and the
// command keeps its link.
func TestEnsureKeepsLateClient(t *testing.T) {
	var b *testBridge
	var late *cdpConn
	sa := &statusAs{build: "0ld0ld0ld0ld0ld0", replace: true}
	sa.before = func() { late = dialCDP(t, b) }
	b = newWrappedBridge(t, sa.wrap)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.client().Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if !sa.called("replace") || sa.called("stop") || !strings.Contains(sa.replaced, "busy") {
		t.Fatalf("calls %v, replace answered %q", sa.calls, sa.replaced)
	}
	stillRunning(t, b)
	if _, err := late.call(t, "", "Target.getTargets", nil); err != nil {
		t.Fatalf("the late command lost its link: %v", err)
	}
}

// TestEnsureLeavesLegacyBridge: a bridge from before Replace cannot prove it
// is idle, so Ensure never stops it, even with no command attached.
func TestEnsureLeavesLegacyBridge(t *testing.T) {
	sa := &statusAs{build: ""}
	b := newWrappedBridge(t, sa.wrap)
	if err := b.client().Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sa.called("stop") || sa.called("replace") {
		t.Fatalf("calls %v", sa.calls)
	}
	stillRunning(t, b)
}

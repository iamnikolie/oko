package cmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

// 'oko mock' runs a lightweight per-profile CDP Fetch interceptor ('oko _mock')
// on dedicated Chrome profiles (never on extension profiles). It starts only
// when rules exist, stops when the last rule is cleared or Chrome exits, and
// clears a session's rules automatically on 'oko done'. A rule belongs to the
// session that made it and applies only to that session's tabs (owned or
// current) and the tabs they open, never to another session's.

type mockRule struct {
	ID          string            `json:"id"`
	Session     string            `json:"session"`
	Pattern     string            `json:"pattern"`
	Method      string            `json:"method,omitempty"`
	Status      int               `json:"status,omitempty"`
	Body        string            `json:"body,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	DelayMs     int               `json:"delay_ms,omitempty"`
	Abort       string            `json:"abort,omitempty"`
	Times       int               `json:"times,omitempty"`
	Hits        int               `json:"hits,omitempty"`
}

type mockStore struct {
	Gen   int64      `json:"gen"`
	Rules []mockRule `json:"rules"`
}

func mockRecordPath(p *chrome.Profile) string    { return filepath.Join(p.Dir, "mock.proc") }
func mockLockPath(p *chrome.Profile) string      { return filepath.Join(p.Dir, "mock.lock") }
func mockLogPath(p *chrome.Profile) string       { return filepath.Join(p.Dir, "mock.log") }
func mockReadyPath(p *chrome.Profile) string     { return filepath.Join(p.Dir, "mock.ready") }
func mockRulesPath(p *chrome.Profile) string     { return filepath.Join(p.Dir, "mocks.json") }
func mockRulesLockPath(p *chrome.Profile) string { return filepath.Join(p.Dir, "mocks.lock") }

func mockPID(p *chrome.Profile) int { return chrome.OwnedPID(mockRecordPath(p)) }

func mockAlive(p *chrome.Profile) bool {
	f, err := os.OpenFile(mockLockPath(p), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

func stopMockHelper(p *chrome.Profile) {
	stopMockHelperWait(p)
	_ = os.Remove(mockRulesPath(p))
}

// stopMockHelperWait stops the interceptor and waits (up to 3s) until it has
// let go of the browser, so a request sent right after is not intercepted.
func stopMockHelperWait(p *chrome.Profile) {
	if chrome.SignalOwned(mockRecordPath(p), syscall.SIGTERM) {
		for i := 0; i < 30 && mockAlive(p); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
	_ = os.Remove(mockReadyPath(p))
}

func withMockStore(p *chrome.Profile, fn func(*mockStore) (changed bool, err error)) (mockStore, error) {
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return mockStore{}, err
	}
	lf, err := os.OpenFile(mockRulesLockPath(p), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return mockStore{}, err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return mockStore{}, err
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()

	var st mockStore
	if raw, err := os.ReadFile(mockRulesPath(p)); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	changed, err := fn(&st)
	if err != nil {
		return st, err
	}
	if changed {
		raw, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			return st, err
		}
		tmp := mockRulesPath(p) + ".tmp"
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			return st, err
		}
		if err := os.Rename(tmp, mockRulesPath(p)); err != nil {
			return st, err
		}
	}
	return st, nil
}

func loadMockStore(p *chrome.Profile) mockStore {
	var st mockStore
	if raw, err := os.ReadFile(mockRulesPath(p)); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	return st
}

// clearSessionMocks removes all mock rules owned by session key on profile p
// and notifies (or stops) the mock helper.
func clearSessionMocks(p *chrome.Profile, key string) {
	if p.State.Extension {
		return
	}
	if _, err := os.Stat(mockRulesPath(p)); os.IsNotExist(err) {
		return
	}
	var removed int
	st, err := withMockStore(p, func(st *mockStore) (bool, error) {
		var kept []mockRule
		for _, r := range st.Rules {
			if r.Session == key {
				removed++
				continue
			}
			kept = append(kept, r)
		}
		if removed == 0 {
			return false, nil
		}
		st.Rules = kept
		st.Gen++
		return true, nil
	})
	if err != nil || removed == 0 {
		return
	}
	if len(st.Rules) == 0 {
		stopMockHelperWait(p)
		return
	}
	chrome.SignalOwned(mockRecordPath(p), syscall.SIGUSR1)
}

func normalizeMockPattern(pat string) (string, error) {
	pat = strings.TrimSpace(pat)
	if pat == "" {
		return "", errors.New("empty URL pattern")
	}
	if strings.HasPrefix(pat, "/") {
		pat = "*" + pat
	}
	return pat, nil
}

// matchMockURL matches a CDP-style glob pattern (* and ?) against a URL.
func matchMockURL(pattern, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		switch {
		case pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == s[si]):
			pi++
			si++
		case pi < len(pattern) && pattern[pi] == '*':
			starIdx = pi
			matchIdx = si
			pi++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		default:
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func mockErrorReason(abort string) (proto.NetworkErrorReason, error) {
	switch strings.ToLower(strings.TrimSpace(abort)) {
	case "":
		return "", nil
	case "failed":
		return proto.NetworkErrorReasonFailed, nil
	case "timedout", "timeout":
		return proto.NetworkErrorReasonTimedOut, nil
	case "connectionrefused", "refused":
		return proto.NetworkErrorReasonConnectionRefused, nil
	case "aborted":
		return proto.NetworkErrorReasonAborted, nil
	case "internetdisconnected", "offline":
		return proto.NetworkErrorReasonInternetDisconnected, nil
	case "namenotresolved", "dns":
		return proto.NetworkErrorReasonNameNotResolved, nil
	default:
		return "", fmt.Errorf("unknown --abort reason %q (use failed, timedout, connectionrefused, aborted, offline, dns)", abort)
	}
}

func newMockID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "m" + hex.EncodeToString(b[:])[:6]
}

// ensureMockHelper ensures oko _mock is running for p and has applied
// generation wantGen. A helper that exits meanwhile (the last rule of another
// session was just cleared) is started again.
func ensureMockHelper(p *chrome.Profile, wantGen int64) error {
	if p.State.Extension {
		return errExtUnsupported("request mocking")
	}
	var spawned time.Time
	spawn := func() error {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		_ = os.Remove(mockReadyPath(p))
		logf, err := os.OpenFile(mockLogPath(p), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer logf.Close()
		c := exec.Command(self, "_mock", "--profile", p.Name)
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		c.Stdout, c.Stderr = logf, logf
		if err := c.Start(); err != nil {
			return err
		}
		go func() { _ = c.Wait() }()
		spawned = time.Now()
		return nil
	}
	if mockAlive(p) {
		chrome.SignalOwned(mockRecordPath(p), syscall.SIGUSR1)
	} else if err := spawn(); err != nil {
		return err
	}
	for i := 0; i < 60; i++ {
		if raw, err := os.ReadFile(mockReadyPath(p)); err == nil {
			if got, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && got >= wantGen {
				return nil
			}
		}
		// A fresh helper takes its lock first thing; give it that long
		// before deciding it is gone.
		if time.Since(spawned) > 1500*time.Millisecond && !mockAlive(p) {
			if err := spawn(); err != nil {
				return err
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("mock helper did not sync rules; see %s", mockLogPath(p))
}

// ---- _mock background daemon

type mockDaemon struct {
	prof *chrome.Profile
	b    *rod.Browser
	ctx  context.Context

	mu      sync.Mutex
	targets map[proto.TargetSessionID]*cdpTarget
	byTab   map[proto.TargetTargetID]*cdpTarget
	openers map[proto.TargetTargetID]proto.TargetTargetID
	store   mockStore
	applied int64

	// Which session owns or uses each tab, read from the profile's session
	// files at most every mockOwnersTTL.
	ownMu   sync.Mutex
	ownAt   time.Time
	owners  map[string]string
	current map[string][]string
}

const mockOwnersTTL = 250 * time.Millisecond

func (m *mockDaemon) refreshOwners(force bool) {
	m.ownMu.Lock()
	defer m.ownMu.Unlock()
	if !force && time.Since(m.ownAt) < mockOwnersTTL {
		return
	}
	if force && time.Since(m.ownAt) < 50*time.Millisecond {
		return
	}
	m.owners, m.current = m.prof.Owners(), m.prof.Current()
	m.ownAt = time.Now()
}

// tabSessions lists the sessions a tab's requests belong to: its owner, the
// sessions using it as their current tab, and those of the tab that opened it.
func (m *mockDaemon) tabSessions(tab proto.TargetTargetID) map[string]bool {
	lookup := func() map[string]bool {
		m.mu.Lock()
		opener := m.openers[tab]
		m.mu.Unlock()
		m.ownMu.Lock()
		defer m.ownMu.Unlock()
		out := map[string]bool{}
		for _, id := range []proto.TargetTargetID{tab, opener} {
			if id == "" {
				continue
			}
			if k := m.owners[string(id)]; k != "" {
				out[k] = true
			}
			for _, k := range m.current[string(id)] {
				out[k] = true
			}
		}
		return out
	}
	m.refreshOwners(false)
	keys := lookup()
	if len(keys) == 0 {
		// A tab claimed a moment ago may not be in the cached view yet.
		m.refreshOwners(true)
		keys = lookup()
	}
	return keys
}

func (m *mockDaemon) reload() bool {
	st := loadMockStore(m.prof)
	m.mu.Lock()
	changed := st.Gen != m.applied
	m.store = st
	if len(st.Rules) == 0 {
		targets := m.allTargetsLocked()
		m.applied = st.Gen
		m.mu.Unlock()
		for _, t := range targets {
			m.disableFetch(t)
		}
		return false
	}
	targets := m.allTargetsLocked()
	patterns := m.fetchPatternsLocked()
	m.applied = st.Gen
	m.mu.Unlock()

	if changed {
		for _, t := range targets {
			m.enableFetch(t, patterns)
		}
		_ = os.WriteFile(mockReadyPath(m.prof), []byte(strconv.FormatInt(st.Gen, 10)+"\n"), 0o600)
	}
	return true
}

func (m *mockDaemon) allTargetsLocked() []*cdpTarget {
	out := make([]*cdpTarget, 0, len(m.targets))
	for _, t := range m.targets {
		out = append(out, t)
	}
	return out
}

func (m *mockDaemon) fetchPatternsLocked() []*proto.FetchRequestPattern {
	seen := map[string]bool{}
	var out []*proto.FetchRequestPattern
	for _, r := range m.store.Rules {
		if seen[r.Pattern] {
			continue
		}
		seen[r.Pattern] = true
		out = append(out, &proto.FetchRequestPattern{URLPattern: r.Pattern})
	}
	return out
}

func (m *mockDaemon) enableFetch(t *cdpTarget, patterns []*proto.FetchRequestPattern) {
	if len(patterns) == 0 {
		m.disableFetch(t)
		return
	}
	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	defer cancel()
	tc := &cdpTarget{b: t.b, ctx: ctx, sid: t.sid, tab: t.tab}
	if err := (proto.FetchEnable{Patterns: patterns}).Call(tc); err != nil {
		fmt.Fprintf(os.Stderr, "fetch enable %s: %v\n", shortID(t.tab), err)
	}
}

func (m *mockDaemon) disableFetch(t *cdpTarget) {
	// Also called on the way out, after m.ctx is cancelled.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tc := &cdpTarget{b: t.b, ctx: ctx, sid: t.sid, tab: t.tab}
	_ = (proto.FetchDisable{}).Call(tc)
}

func (m *mockDaemon) attach(info *proto.TargetTargetInfo) {
	if info.Type != proto.TargetTargetInfoTypePage || strings.HasPrefix(info.URL, "devtools://") || strings.HasPrefix(info.URL, "chrome-extension://") {
		return
	}
	m.mu.Lock()
	if info.OpenerID != "" {
		m.openers[info.TargetID] = info.OpenerID
	}
	if _, ok := m.byTab[info.TargetID]; ok {
		m.mu.Unlock()
		return
	}
	patterns := m.fetchPatternsLocked()
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	defer cancel()
	res, err := proto.TargetAttachToTarget{TargetID: info.TargetID, Flatten: true}.Call(m.b.Context(ctx))
	if err != nil {
		return
	}
	t := &cdpTarget{b: m.b, ctx: m.ctx, sid: res.SessionID, tab: info.TargetID}
	m.mu.Lock()
	m.targets[t.sid] = t
	m.byTab[t.tab] = t
	m.mu.Unlock()
	if len(patterns) > 0 {
		m.enableFetch(t, patterns)
	}
}

func (m *mockDaemon) detach(sid proto.TargetSessionID, tab proto.TargetTargetID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sid != "" {
		if t, ok := m.targets[sid]; ok {
			delete(m.targets, sid)
			delete(m.byTab, t.tab)
		}
	}
	if tab != "" {
		delete(m.openers, tab)
		if t, ok := m.byTab[tab]; ok {
			delete(m.byTab, tab)
			delete(m.targets, t.sid)
		}
	}
}

func (m *mockDaemon) matchAndRecord(sessions map[string]bool, method, url string) *mockRule {
	var matched *mockRule
	_, _ = withMockStore(m.prof, func(st *mockStore) (bool, error) {
		for i := range st.Rules {
			r := &st.Rules[i]
			if !sessions[r.Session] {
				continue
			}
			if r.Times > 0 && r.Hits >= r.Times {
				continue
			}
			if r.Method != "" && !strings.EqualFold(r.Method, method) {
				continue
			}
			if !matchMockURL(r.Pattern, url) {
				continue
			}
			r.Hits++
			cp := *r
			matched = &cp
			return true, nil
		}
		return false, nil
	})
	return matched
}

func (m *mockDaemon) handlePaused(t *cdpTarget, e proto.FetchRequestPaused) {
	rule := m.matchAndRecord(m.tabSessions(t.tab), e.Request.Method, e.Request.URL)
	if rule == nil {
		ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
		defer cancel()
		tc := &cdpTarget{b: t.b, ctx: ctx, sid: t.sid, tab: t.tab}
		_ = (proto.FetchContinueRequest{RequestID: e.RequestID}).Call(tc)
		return
	}
	if rule.DelayMs > 0 {
		select {
		case <-m.ctx.Done():
			return
		case <-time.After(time.Duration(rule.DelayMs) * time.Millisecond):
		}
	}
	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	defer cancel()
	tc := &cdpTarget{b: t.b, ctx: ctx, sid: t.sid, tab: t.tab}
	if rule.Abort != "" {
		reason, err := mockErrorReason(rule.Abort)
		if err != nil {
			reason = proto.NetworkErrorReasonFailed
		}
		_ = (proto.FetchFailRequest{RequestID: e.RequestID, ErrorReason: reason}).Call(tc)
		return
	}
	code := rule.Status
	if code == 0 {
		code = 200
	}
	headers := buildMockHeaders(rule)
	phrase := http.StatusText(code)
	if phrase == "" {
		phrase = "OK"
	}
	_ = (proto.FetchFulfillRequest{
		RequestID:       e.RequestID,
		ResponseCode:    code,
		ResponsePhrase:  phrase,
		ResponseHeaders: headers,
		Body:            []byte(rule.Body),
	}).Call(tc)
}

func buildMockHeaders(r *mockRule) []*proto.FetchHeaderEntry {
	hasCT := false
	var out []*proto.FetchHeaderEntry
	for k, v := range r.Headers {
		if strings.EqualFold(k, "content-type") {
			hasCT = true
		}
		out = append(out, &proto.FetchHeaderEntry{Name: k, Value: v})
	}
	if !hasCT {
		ct := r.ContentType
		if ct == "" {
			tr := strings.TrimSpace(r.Body)
			if strings.HasPrefix(tr, "{") || strings.HasPrefix(tr, "[") {
				ct = "application/json"
			} else {
				ct = "text/plain; charset=utf-8"
			}
		}
		out = append(out, &proto.FetchHeaderEntry{Name: "Content-Type", Value: ct})
	}
	return out
}

func (m *mockDaemon) run(reloadCh <-chan os.Signal) error {
	events := m.b.Event()
	if err := (proto.TargetSetDiscoverTargets{Discover: true}).Call(m.b.Context(m.ctx)); err != nil {
		return err
	}
	if res, err := (proto.TargetGetTargets{}).Call(m.b.Context(m.ctx)); err == nil {
		for _, info := range res.TargetInfos {
			m.attach(info)
		}
	}
	if !m.reload() {
		return nil
	}

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-m.ctx.Done():
			m.mu.Lock()
			ts := m.allTargetsLocked()
			m.mu.Unlock()
			for _, t := range ts {
				m.disableFetch(t)
			}
			return nil
		case <-reloadCh:
			if !m.reload() {
				return nil
			}
		case <-ticker.C:
			if !m.reload() {
				return nil
			}
		case msg, ok := <-events:
			if !ok {
				return nil
			}
			switch msg.Method {
			case "Target.targetCreated":
				var e proto.TargetTargetCreated
				if msg.Load(&e) && e.TargetInfo != nil {
					go m.attach(e.TargetInfo)
				}
			case "Target.targetDestroyed":
				var e proto.TargetTargetDestroyed
				if msg.Load(&e) {
					m.detach("", e.TargetID)
				}
			case "Target.detachedFromTarget":
				var e proto.TargetDetachedFromTarget
				if msg.Load(&e) {
					m.detach(e.SessionID, "")
				}
			case "Fetch.requestPaused":
				var e proto.FetchRequestPaused
				if !msg.Load(&e) {
					continue
				}
				m.mu.Lock()
				t := m.targets[proto.TargetSessionID(msg.SessionID)]
				m.mu.Unlock()
				if t != nil {
					go m.handlePaused(t, e)
				}
			}
		}
	}
}

var mockHelperCmd = &cobra.Command{
	Use:    "_mock",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		p, err := chrome.Load(profileName)
		if err != nil {
			return err
		}
		if p.State.Extension {
			return errExtUnsupported("request mocking")
		}
		lf, err := os.OpenFile(mockLockPath(p), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		defer lf.Close()
		for i := 0; syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil; i++ {
			if i >= 20 {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s, err := connect(ctx, false)
		if err != nil {
			return err
		}
		_ = chrome.RecordProc(mockRecordPath(p), os.Getpid(), chrome.SelfExe(), time.Time{})
		defer os.Remove(mockRecordPath(p))
		defer os.Remove(mockReadyPath(p))

		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		go func() { <-sig; cancel() }()

		reloadCh := make(chan os.Signal, 1)
		signal.Notify(reloadCh, syscall.SIGUSR1)

		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Second):
				}
				pctx, pcancel := context.WithTimeout(ctx, 3*time.Second)
				_, err := proto.BrowserGetVersion{}.Call(s.b.Context(pctx))
				pcancel()
				if err != nil && ctx.Err() == nil {
					cancel()
					return
				}
			}
		}()

		d := &mockDaemon{
			prof:    p,
			b:       s.b,
			ctx:     ctx,
			targets: map[proto.TargetSessionID]*cdpTarget{},
			byTab:   map[proto.TargetTargetID]*cdpTarget{},
			openers: map[proto.TargetTargetID]proto.TargetTargetID{},
			applied: -1,
		}
		err = d.run(reloadCh)
		if ctx.Err() != nil {
			return nil
		}
		return err
	},
}

// ---- CLI commands

var (
	mockStatus      int
	mockBody        string
	mockBodyFile    string
	mockContentType string
	mockHeaders     []string
	mockDelay       time.Duration
	mockMethod      string
	mockAbort       string
	mockTimes       int
	mockClearAll    bool
)

func formatMockRule(r mockRule) string {
	method := r.Method
	if method == "" {
		method = "*"
	}
	action := fmt.Sprintf("status=%d", r.Status)
	if r.Abort != "" {
		action = "abort=" + r.Abort
	}
	if r.DelayMs > 0 {
		action += fmt.Sprintf(" delay=%dms", r.DelayMs)
	}
	if r.Times > 0 {
		action += fmt.Sprintf(" hits=%d/%d", r.Hits, r.Times)
	} else {
		action += fmt.Sprintf(" hits=%d", r.Hits)
	}
	return fmt.Sprintf("%s  %-6s %s  (%s, session %s)", r.ID, method, r.Pattern, action, shortSession(r.Session))
}

var mockCmd = &cobra.Command{
	Use:   "mock [pattern]",
	Short: "Intercept and mock HTTP requests in dedicated profiles (status, body, delay, abort)",
	Long: "Intercepts matching network requests via CDP Fetch on a dedicated Chrome profile\n" +
		"(not supported on extension profiles). A rule applies only to this session's\n" +
		"tabs and the tabs they open. Rules clear automatically on 'oko done' or\n" +
		"'oko down'.\n\n" +
		"  oko mock                                    list active mocks\n" +
		"  oko mock '/api/orders*' --status 500        return HTTP 500\n" +
		"  oko mock '/api/items' --body '[]' --delay 2s\n" +
		"  oko mock '/api/pay' --method POST --abort timedout\n" +
		"  oko mock rm <id>                            remove one mock\n" +
		"  oko mock clear [--all]                      clear session's mocks",
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return mockList()
		}
		pat, err := normalizeMockPattern(args[0])
		if err != nil {
			return err
		}
		if _, err := mockErrorReason(mockAbort); err != nil {
			return err
		}
		body := mockBody
		if mockBodyFile != "" {
			home, _ := os.UserHomeDir()
			real, err := checkUpload(mockBodyFile, uploadRoots(home), home)
			if err != nil {
				return err
			}
			b, err := os.ReadFile(real)
			if err != nil {
				return err
			}
			body = string(b)
		}
		hdrs := map[string]string{}
		for _, h := range mockHeaders {
			k, v, ok := strings.Cut(h, ":")
			if !ok || strings.TrimSpace(k) == "" {
				return fmt.Errorf("invalid --header %q (expected Name:Value)", h)
			}
			hdrs[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
		status := mockStatus
		if mockAbort == "" && (status < 100 || status > 599) {
			return fmt.Errorf("invalid --status %d (100..599)", status)
		}
		rule := mockRule{
			ID:          newMockID(),
			Session:     sessionKey(),
			Pattern:     pat,
			Method:      strings.ToUpper(strings.TrimSpace(mockMethod)),
			Status:      status,
			Body:        body,
			ContentType: mockContentType,
			Headers:     hdrs,
			DelayMs:     int(mockDelay / time.Millisecond),
			Abort:       strings.ToLower(strings.TrimSpace(mockAbort)),
			Times:       mockTimes,
		}
		return run(func(s *session) error {
			if s.prof.State.Extension {
				return errExtUnsupported("request mocking")
			}
			st, err := withMockStore(s.prof, func(st *mockStore) (bool, error) {
				st.Rules = append(st.Rules, rule)
				st.Gen++
				return true, nil
			})
			if err != nil {
				return err
			}
			if err := ensureMockHelper(s.prof, st.Gen); err != nil {
				// Not active, so not kept: drop the rule again.
				left, _ := withMockStore(s.prof, func(st *mockStore) (bool, error) {
					for i, r := range st.Rules {
						if r.ID == rule.ID {
							st.Rules = append(st.Rules[:i], st.Rules[i+1:]...)
							st.Gen++
							return true, nil
						}
					}
					return false, nil
				})
				if len(left.Rules) == 0 {
					stopMockHelperWait(s.prof)
				}
				return err
			}
			if jsonOutput {
				return printJSON(rule)
			}
			fmt.Fprintln(stdout, formatMockRule(rule))
			return nil
		})
	},
}

func mockList() error {
	p, err := chrome.Load(profileName)
	if err != nil {
		return err
	}
	if p.State.Extension {
		return errExtUnsupported("request mocking")
	}
	st := loadMockStore(p)
	if jsonOutput {
		return printJSON(map[string]any{"rules": st.Rules, "pid": mockPID(p)})
	}
	if len(st.Rules) == 0 {
		fmt.Fprintln(stdout, "no active mocks")
		return nil
	}
	for _, r := range st.Rules {
		fmt.Fprintln(stdout, formatMockRule(r))
	}
	return nil
}

var mockLsCmd = &cobra.Command{
	Use:   "ls",
	Short: "List active mocks on this profile",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return mockList()
	},
}

var mockRmCmd = &cobra.Command{
	Use:   "rm <id>",
	Short: "Remove one mock rule by ID",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		p, err := chrome.Load(profileName)
		if err != nil {
			return err
		}
		if p.State.Extension {
			return errExtUnsupported("request mocking")
		}
		id := strings.TrimSpace(args[0])
		found := false
		st, err := withMockStore(p, func(st *mockStore) (bool, error) {
			var kept []mockRule
			for _, r := range st.Rules {
				if r.ID == id {
					found = true
					continue
				}
				kept = append(kept, r)
			}
			if !found {
				return false, nil
			}
			st.Rules = kept
			st.Gen++
			return true, nil
		})
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("no mock rule %q (see 'oko mock ls')", id)
		}
		if len(st.Rules) == 0 {
			stopMockHelperWait(p)
		} else if mockAlive(p) {
			_ = ensureMockHelper(p, st.Gen)
		}
		fmt.Fprintf(stdout, "removed %s\n", id)
		return nil
	},
}

var mockClearCmd = &cobra.Command{
	Use:   "clear",
	Short: "Remove this session's mocks (or all sessions' with --all)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		p, err := chrome.Load(profileName)
		if err != nil {
			return err
		}
		if p.State.Extension {
			return errExtUnsupported("request mocking")
		}
		me := sessionKey()
		removed := 0
		st, err := withMockStore(p, func(st *mockStore) (bool, error) {
			var kept []mockRule
			for _, r := range st.Rules {
				if mockClearAll || r.Session == me {
					removed++
					continue
				}
				kept = append(kept, r)
			}
			if removed == 0 {
				return false, nil
			}
			st.Rules = kept
			st.Gen++
			return true, nil
		})
		if err != nil {
			return err
		}
		if removed == 0 {
			fmt.Fprintln(stdout, "no mocks to clear")
			return nil
		}
		if len(st.Rules) == 0 {
			stopMockHelperWait(p)
		} else if mockAlive(p) {
			_ = ensureMockHelper(p, st.Gen)
		}
		fmt.Fprintf(stdout, "cleared %d mock(s)\n", removed)
		return nil
	},
}

func init() {
	f := mockCmd.Flags()
	f.IntVar(&mockStatus, "status", 200, "HTTP status code to return")
	f.StringVar(&mockBody, "body", "", "response body string")
	f.StringVar(&mockBodyFile, "body-file", "", "read response body from a local file (same path rules as 'oko upload')")
	f.StringVar(&mockContentType, "content-type", "", "Content-Type header (default: application/json for JSON bodies, else text/plain)")
	f.StringArrayVar(&mockHeaders, "header", nil, "extra response header Name:Value (repeatable)")
	f.DurationVar(&mockDelay, "delay", 0, "delay before fulfilling/aborting (e.g. 2s, 500ms)")
	f.StringVar(&mockMethod, "method", "", "only match this HTTP method (GET, POST, …)")
	f.StringVar(&mockAbort, "abort", "", "fail the request instead of fulfilling: failed, timedout, connectionrefused, aborted, offline, dns")
	f.IntVar(&mockTimes, "times", 0, "match at most N requests (0 = unlimited)")
	mockClearCmd.Flags().BoolVar(&mockClearAll, "all", false, "clear mocks of every session on this profile")
	mockCmd.AddCommand(mockLsCmd, mockRmCmd, mockClearCmd)
	rootCmd.AddCommand(mockCmd, mockHelperCmd)
}

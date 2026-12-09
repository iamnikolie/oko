package e2e

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func startClickTraceServer(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var submissions atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/api/submit-ok", func(w http.ResponseWriter, r *http.Request) {
		submissions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/api/submit-422", func(w http.ResponseWriter, r *http.Request) {
		submissions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":"invalid email"}`))
	})
	mux.HandleFunc("/api/submit-slow", func(w http.ResponseWriter, r *http.Request) {
		submissions.Add(1)
		time.Sleep(3 * time.Second)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("slow-ok"))
	})
	mux.Handle("/", http.FileServer(http.Dir("testdata")))
	return serve("localhost", mux), &submissions
}

// Acceptance 1: Immediate 200, dialog closes -> trace includes 200, wait-gone succeeds, one submission.
func TestClickTraceImmediate200WaitGone(t *testing.T) {
	srv, subs := startClickTraceServer(t)
	oko(t, "open", srv+"/click-trace.html")
	out := oko(t, "click", "#btn-ok", "--trace", "--wait-gone", "#edit-dialog", "--timeout", "5s")
	must(t, out,
		"dispatch: sent",
		"wait: ok",
		"trace (observed during action):",
		"POST ",
		"/api/submit-ok",
		"200",
	)
	if got := subs.Load(); got != 1 {
		t.Fatalf("submissions = %d, want 1", got)
	}
}

// Acceptance 2: 422, inline validation error, dialog stays open -> nonzero timeout,
// sent click, 422 and visible validation signal retained, one submission.
func TestClickTrace422TimeoutRetainsReport(t *testing.T) {
	srv, subs := startClickTraceServer(t)
	oko(t, "open", srv+"/click-trace.html")
	out := oko(t, "!", "click", "#btn-422", "--trace", "--wait-gone", "#edit-dialog", "--timeout", "2s")
	must(t, out,
		"dispatch: sent",
		"wait: timeout",
		"Invalid email address",
		"/api/submit-422",
		"422",
	)
	if got := subs.Load(); got != 1 {
		t.Fatalf("submissions = %d, want 1", got)
	}

	// Verify --json retains partial report on timeout too, without headers or bodies.
	subs.Store(0)
	oko(t, "open", srv+"/click-trace.html")
	raw := oko(t, "!", "click", "#btn-422", "--trace", "--wait-gone", "#edit-dialog", "--timeout", "2s", "--json")
	mustNot(t, raw, "invalid email\"}") // response body excluded
	// Extract stdout JSON (stderr error line may follow in CombinedOutput).
	end := len(raw)
	for i := len(raw) - 1; i >= 0; i-- {
		if raw[i] == '}' {
			end = i + 1
			break
		}
	}
	var parsed struct {
		Dispatch    string `json:"dispatch"`
		Expectation struct {
			Kind   string `json:"kind"`
			Status string `json:"status"`
		} `json:"expectation"`
		Signals *struct {
			Messages []string `json:"messages"`
		} `json:"signals"`
		Trace *struct {
			Requests []struct {
				Method string `json:"method"`
				URL    string `json:"url"`
				Status int    `json:"status"`
				State  string `json:"state"`
			} `json:"requests"`
		} `json:"trace"`
	}
	if err := json.Unmarshal([]byte(raw[:end]), &parsed); err != nil {
		t.Fatalf("json parse failed: %v\n%s", err, raw)
	}
	if parsed.Dispatch != "sent" || parsed.Expectation.Status != "timeout" {
		t.Fatalf("unexpected json outcome: %+v", parsed)
	}
	if parsed.Trace == nil || len(parsed.Trace.Requests) != 1 || parsed.Trace.Requests[0].Status != 422 {
		t.Fatalf("unexpected trace requests: %+v", parsed.Trace)
	}
	if parsed.Signals == nil || len(parsed.Signals.Messages) == 0 {
		t.Fatalf("missing validation signal in json: %+v", parsed.Signals)
	}
	if got := subs.Load(); got != 1 {
		t.Fatalf("submissions = %d, want 1", got)
	}
}

// Acceptance 3: Short-lived Saved notification in click handler -> wait-text succeeds
// even after notification disappears; earlier transient match does not count.
func TestClickWaitTextTransient(t *testing.T) {
	srv, _ := startClickTraceServer(t)
	oko(t, "open", srv+"/click-trace.html")
	out := oko(t, "click", "#btn-flash", "--wait-text", "Saved", "--timeout", "5s")
	must(t, out, "dispatch: sent", "wait: ok")

	// Earlier transient match before dispatch must NOT satisfy --wait-text.
	oko(t, "open", srv+"/click-trace.html?pre_flash=1")
	time.Sleep(150 * time.Millisecond)
	out2 := oko(t, "!", "click", "#btn-noop", "--wait-text", "Saved", "--timeout", "1s")
	must(t, out2, "dispatch: sent", "wait: timeout")
}

// Acceptance 4: Navigation matches expected URL -> wait-url succeeds across document change.
func TestClickWaitURLAcrossNavigation(t *testing.T) {
	srv, _ := startClickTraceServer(t)
	oko(t, "open", srv+"/click-trace.html")
	out := oko(t, "click", "#btn-nav", "--wait-url", "/click-trace-done.html", "--timeout", "5s")
	must(t, out, "dispatch: sent", "wait: ok", "/click-trace-done.html")
}

// Acceptance 5: One console error before click, another during click -> only new error appears.
func TestClickTraceExcludesHistoricalConsoleError(t *testing.T) {
	srv, _ := startClickTraceServer(t)
	oko(t, "open", srv+"/click-trace.html?pre_error=1")
	out := oko(t, "click", "#btn-console", "--trace")
	must(t, out, "dispatch: sent", "new-during-click-error")
	mustNot(t, out, "historical-pre-click-error")
}

// Acceptance 6: Missing target or conflicting expectations -> nonzero exit, unsent click, zero submissions.
func TestClickMissingTargetOrConflictingExpectations(t *testing.T) {
	srv, subs := startClickTraceServer(t)
	oko(t, "open", srv+"/click-trace.html")

	out1 := oko(t, "!", "click", "#does-not-exist", "--trace", "--wait-text", "Saved")
	must(t, out1, "dispatch: unsent")

	out2 := oko(t, "!", "click", "#btn-ok", "--wait-text", "Saved", "--wait-gone", "#edit-dialog")
	must(t, out2, "dispatch: unsent", "at most one")

	if got := subs.Load(); got != 0 {
		t.Fatalf("submissions = %d, want 0", got)
	}
}

// Trace alone: HTTP error does not fail command, and unfinished requests are marked pending.
func TestClickTraceAlonePendingAndHTTPError(t *testing.T) {
	srv, subs := startClickTraceServer(t)
	oko(t, "open", srv+"/click-trace.html")

	// HTTP 422 with --trace alone succeeds (exit 0) and reports 422 as evidence.
	out422 := oko(t, "click", "#btn-422", "--trace")
	must(t, out422, "dispatch: sent", "/api/submit-422", "422")

	// Unfinished slow request with --trace alone stops at end of action and reports pending.
	outSlow := oko(t, "click", "#btn-slow", "--trace")
	must(t, outSlow, "dispatch: sent", "/api/submit-slow", "pending")
	if got := subs.Load(); got != 2 {
		t.Fatalf("submissions = %d, want 2", got)
	}
}

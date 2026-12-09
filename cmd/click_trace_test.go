package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/go-rod/rod/lib/proto"
)

func TestResolveClickExpectation(t *testing.T) {
	spec, err := resolveClickExpectation("", "", "")
	if err != nil || spec.kind != "" {
		t.Fatalf("empty = %+v, %v", spec, err)
	}
	spec, err = resolveClickExpectation("Saved", "", "")
	if err != nil || spec.kind != "text" || spec.value != "Saved" {
		t.Fatalf("text = %+v, %v", spec, err)
	}
	spec, err = resolveClickExpectation("", "#dlg", "")
	if err != nil || spec.kind != "gone" || spec.value != "#dlg" {
		t.Fatalf("gone = %+v, %v", spec, err)
	}
	spec, err = resolveClickExpectation("", "", "/done")
	if err != nil || spec.kind != "url" || spec.value != "/done" {
		t.Fatalf("url = %+v, %v", spec, err)
	}
	for _, pair := range [][3]string{
		{"Saved", "#dlg", ""},
		{"Saved", "", "/done"},
		{"", "#dlg", "/done"},
		{"Saved", "#dlg", "/done"},
	} {
		if _, err := resolveClickExpectation(pair[0], pair[1], pair[2]); err == nil {
			t.Errorf("conflicting %v accepted", pair)
		}
	}
}

func feedEvent(t *testing.T, tr *clickTracer, method string, payload any) {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	tr.handleEvent(method, func(e proto.Event) bool {
		return json.Unmarshal(b, e) == nil
	})
}

func TestClickTracerFiltering(t *testing.T) {
	tr := &clickTracer{
		reqs:  map[proto.NetworkRequestID]*tracedReq{},
		armed: false,
		armTS: 1000,
	}
	// Pre-arm events must be ignored.
	feedEvent(t, tr, "Network.requestWillBeSent", proto.NetworkRequestWillBeSent{
		RequestID: "r0",
		Type:      proto.NetworkResourceTypeFetch,
		Request:   &proto.NetworkRequest{Method: "POST", URL: "http://acme.test/old"},
	})
	tr.armed = true

	// Non-fetch/XHR (Image, Script) must be excluded.
	feedEvent(t, tr, "Network.requestWillBeSent", proto.NetworkRequestWillBeSent{
		RequestID: "img1",
		Type:      proto.NetworkResourceTypeImage,
		Request:   &proto.NetworkRequest{Method: "GET", URL: "http://acme.test/a.png"},
	})

	// Fetch completed with 422.
	feedEvent(t, tr, "Network.requestWillBeSent", proto.NetworkRequestWillBeSent{
		RequestID: "r1",
		Type:      proto.NetworkResourceTypeFetch,
		Request:   &proto.NetworkRequest{Method: "POST", URL: "http://acme.test/api/save"},
	})
	feedEvent(t, tr, "Network.responseReceived", proto.NetworkResponseReceived{
		RequestID: "r1",
		Type:      proto.NetworkResourceTypeFetch,
		Response:  &proto.NetworkResponse{Status: 422, URL: "http://acme.test/api/save"},
	})
	feedEvent(t, tr, "Network.loadingFinished", proto.NetworkLoadingFinished{RequestID: "r1"})

	// XHR left pending.
	feedEvent(t, tr, "Network.requestWillBeSent", proto.NetworkRequestWillBeSent{
		RequestID: "r2",
		Type:      proto.NetworkResourceTypeXHR,
		Request:   &proto.NetworkRequest{Method: "GET", URL: "http://acme.test/api/slow"},
	})

	// Fetch failed.
	feedEvent(t, tr, "Network.requestWillBeSent", proto.NetworkRequestWillBeSent{
		RequestID: "r3",
		Type:      proto.NetworkResourceTypeFetch,
		Request:   &proto.NetworkRequest{Method: "POST", URL: "http://acme.test/api/fail"},
	})
	feedEvent(t, tr, "Network.loadingFailed", proto.NetworkLoadingFailed{
		RequestID: "r3",
		ErrorText: "net::ERR_FAILED",
	})

	// Historical console error (Timestamp < armTS) must be excluded.
	feedEvent(t, tr, "Runtime.exceptionThrown", proto.RuntimeExceptionThrown{
		Timestamp:        900,
		ExceptionDetails: &proto.RuntimeExceptionDetails{Text: "old boom"},
	})
	// New exception (Timestamp >= armTS) must be included.
	feedEvent(t, tr, "Runtime.exceptionThrown", proto.RuntimeExceptionThrown{
		Timestamp:        1050,
		ExceptionDetails: &proto.RuntimeExceptionDetails{Text: "new boom"},
	})
	// Network-sourced Log.entryAdded is excluded (covered by requests).
	feedEvent(t, tr, "Log.entryAdded", proto.LogEntryAdded{
		Entry: &proto.LogLogEntry{Level: proto.LogLogEntryLevelError, Source: proto.LogLogEntrySourceNetwork, Text: "Failed to load resource", Timestamp: 1060},
	})

	if len(tr.order) != 3 {
		t.Fatalf("got %d requests, want 3", len(tr.order))
	}
	if tr.reqs["r1"].req.State != "completed" || tr.reqs["r1"].req.Status != 422 {
		t.Fatalf("r1 = %+v", tr.reqs["r1"].req)
	}
	if tr.reqs["r2"].req.State != "pending" {
		t.Fatalf("r2 = %+v", tr.reqs["r2"].req)
	}
	if tr.reqs["r3"].req.State != "failed" || tr.reqs["r3"].req.Error != "net::ERR_FAILED" {
		t.Fatalf("r3 = %+v", tr.reqs["r3"].req)
	}
	if len(tr.console) != 1 || tr.console[0].Text != "new boom" {
		t.Fatalf("console = %+v", tr.console)
	}
}

func TestFormatClickOutcome(t *testing.T) {
	rep := &clickOutcomeReport{
		Action:   `clicked button#save "Save"`,
		Dispatch: "sent",
		Expectation: &clickExpectationReport{
			Kind:   "gone",
			Value:  "#edit-dialog",
			Status: "timeout",
			Detail: "#edit-dialog still visible",
		},
		Signals: &signals{Messages: []string{"Email is invalid"}},
		Trace: &clickTraceReport{
			Requests: []clickTraceRequest{
				{Method: "POST", URL: "http://acme.test/api/save", State: "completed", Status: 422, MS: 12},
				{Method: "GET", URL: "http://acme.test/api/slow", State: "pending"},
			},
			ConsoleErrors: []consoleLine{{Level: "error", Text: "submit failed"}},
		},
	}
	out := formatClickOutcome(rep)
	for _, want := range []string{
		"dispatch: sent",
		"wait: timeout (#edit-dialog still visible)",
		`signals: message "Email is invalid"`,
		"trace (observed during action):",
		"POST http://acme.test/api/save  422  12ms",
		"GET http://acme.test/api/slow  pending",
		"console [error] submit failed",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestClickTracerDocumentsAndOrphans(t *testing.T) {
	tr := &clickTracer{reqs: map[proto.NetworkRequestID]*tracedReq{}, armed: true}
	// A response to a request sent before arming has no tracked start: dropped.
	feedEvent(t, tr, "Network.responseReceived", proto.NetworkResponseReceived{
		RequestID: "pre",
		Type:      proto.NetworkResourceTypeFetch,
		Response:  &proto.NetworkResponse{Status: 200, URL: "http://acme.test/api/earlier"},
	})
	// A form POST answered by a document is traced.
	feedEvent(t, tr, "Network.requestWillBeSent", proto.NetworkRequestWillBeSent{
		RequestID: "doc",
		Type:      proto.NetworkResourceTypeDocument,
		Request:   &proto.NetworkRequest{Method: "POST", URL: "http://acme.test/form"},
	})
	feedEvent(t, tr, "Network.responseReceived", proto.NetworkResponseReceived{
		RequestID: "doc",
		Type:      proto.NetworkResourceTypeDocument,
		Response:  &proto.NetworkResponse{Status: 422, URL: "http://acme.test/form"},
	})
	if len(tr.order) != 1 {
		t.Fatalf("traced %d requests, want only the document POST", len(tr.order))
	}
	got := tr.reqs["doc"].req
	if got.Method != "POST" || got.Status != 422 || got.Type != "document" {
		t.Fatalf("document request = %+v", got)
	}
}

func TestOpenedTab(t *testing.T) {
	before := []*proto.TargetTargetInfo{{TargetID: "A"}}
	after := []*proto.TargetTargetInfo{{TargetID: "A"}, {TargetID: "OTHER"}, {TargetID: "POP", OpenerID: "A"}}
	if got := openedTab(before, after, "A", "", false); got == nil || got.TargetID != "POP" {
		t.Fatalf("opened = %+v, want POP", got)
	}
	unrelated := []*proto.TargetTargetInfo{{TargetID: "A"}, {TargetID: "OTHER"}}
	if got := openedTab(before, unrelated, "A", "", false); got != nil {
		t.Fatalf("followed unrelated tab %s", got.TargetID)
	}
	if got := openedTab(before, unrelated, "A", "", true); got == nil || got.TargetID != "OTHER" {
		t.Fatalf("no-opener bridge: got %+v, want OTHER", got)
	}
}

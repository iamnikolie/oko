package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestQAPlanValidation(t *testing.T) {
	dir := qaWorkspace(t)
	file := filepath.Join(dir, "cases", "bad.yaml")
	qaPut(t, file, "id: BAD\ntitle: invalid\nsteps: [{action: assert, args: [unknown-check, main]}]\n")
	qaCLI(t, true, "qa", "plan", "BAD")
	qaCLI(t, true, "qa", "run", "--dry-run", "BAD")
}

func TestQAPrerequisites(t *testing.T) {
	dir := qaWorkspace(t)
	qaPut(t, filepath.Join(dir, "cases", "graph.yaml"), `id: CHILD
title: Waiting on sign in
depends_on: [LOGIN]
steps: [{action: open, target: /never}, {action: assert, args: [visible, main]}]
`)
	qaPut(t, filepath.Join(dir, "cases", "login.yaml"), `id: LOGIN
title: Readiness
steps: [{action: open, target: /qa-controls.html}, {action: assert, args: [no-console-errors]}, {action: assert, args: [response, GET, /missing, '200']}]
`)
	out := qaCLI(t, false, "qa", "plan", "CHILD")
	if strings.Index(out, "LOGIN") >= strings.Index(out, "CHILD") {
		t.Fatal(out)
	}
	out = qaCLI(t, true, "qa", "run", "CHILD")
	must(t, out, "BLOCKED", "blocked_by")
	must(t, qaCLI(t, false, "qa", "plan", "--failed"), "LOGIN", "CHILD")
	paths, _ := filepath.Glob(filepath.Join(dir, "runs", "*", "events.jsonl"))
	mustNot(t, qaFile(t, paths[0]), "/never")
}

func TestQAObservation(t *testing.T) {
	var count atomic.Int32
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.Dir("testdata")))
	mux.HandleFunc("/result", func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1)%2 == 0 {
			w.WriteHeader(500)
		}
		fmt.Fprint(w, "result")
	})
	mux.HandleFunc("/pending", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/invalid", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(422); fmt.Fprint(w, "Rejected") })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dir := qaWorkspace(t)
	qaPut(t, filepath.Join(dir, "config.yaml"), "base_url: "+srv.URL+"\nscreenshots: false\n")
	for id, body := range map[string]string{
		"SLOW":     " - {action: click, target: '#slow', wait_text: Finished}\n - {action: assert, args: [clean-trace]}",
		"TWICE":    " - {action: click, target: '#twice', wait_text: Finished}\n - {action: assert, args: [all-responses, GET, /ok, '200']}\n - {action: assert, args: [request-count, GET, /ok, '1']}",
		"INVALID":  " - {action: click, target: '#invalid', wait_text: Rejected}\n - {action: assert, args: [all-responses, GET, /invalid, '422']}",
		"NONE":     " - {action: assert, args: [all-responses, GET, /ok, '200']}",
		"ZPENDING": " - {action: click, target: '#pending'}\n - {action: assert, args: [clean-trace]}",
		"NOISE":    " - {action: click, target: '#noise'}\n - {action: click, target: '#clean', wait_text: Finished}\n - {action: assert, args: [no-console-errors]}\n - {action: assert, args: [case-no-console-errors]}",
		"DELAY":    " - {action: click, target: '#delayed'}\n - {action: assert, args: [text, Finished]}\n - {action: assert, args: [case-no-console-errors]}",
		"HTTP":     " - {action: click, target: '#send', wait_text: Finished}\n - {action: assert, args: [request-count, GET, /result, '2']}\n - {action: assert, args: [all-responses, GET, /result, '200']}",
		"OK":       " - {action: click, target: '#clean', wait_text: Finished}\n - {action: assert, args: [case-no-console-errors]}\n - {action: assert, args: [no-5xx]}",
	} {
		qaPut(t, filepath.Join(dir, "cases", id+".yaml"), "id: "+id+"\ntitle: "+id+"\nsteps:\n - {action: open, target: /qa-controls.html}\n"+body+"\n")
	}
	out := qaCLI(t, true, "qa", "run", "DELAY", "HTTP", "OK", "TWICE", "NONE", "INVALID", "SLOW", "NOISE", "ZPENDING")
	var result struct{ Cases []struct{ ID, Status string } }
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.Cases) != 9 {
		t.Fatal(out)
	}
	for _, c := range result.Cases {
		good := c.ID == "OK" || c.ID == "SLOW" || c.ID == "INVALID"
		if (good && c.Status != "PASS") || (!good && c.Status != "FAIL") {
			files, _ := filepath.Glob(filepath.Join(dir, "runs", "*", "events.jsonl"))
			for _, line := range strings.Split(qaFile(t, files[0]), "\n") {
				if strings.Contains(line, c.ID) {
					t.Log(line)
				}
			}
			t.Fatal(c)
		}
	}
	must(t, out, "FAIL", "PASS")
	if count.Load() != 2 {
		t.Fatal(count.Load())
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "runs", "*", "events.jsonl"))
	must(t, qaFile(t, paths[0]), "1 console errors", "500", "2 matching requests", "incomplete observation", "1 unexpected", "0 matching requests")
}

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Kill only our child CLI, after the loopback server saw the submission.
func TestQAInterrupt(t *testing.T) {
	dir := qaWorkspace(t)
	received := make(chan bool, 1)
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			if writes.Add(1) == 1 {
				received <- true
			}
			w.WriteHeader(204)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintln(w, `<main><button id="submit" onclick="fetch('/record',{method:'POST'})">Submit</button></main>`)
	}))
	defer server.Close()
	qaPut(t, filepath.Join(dir, "config.yaml"), "base_url: "+server.URL+"\nscreenshots: false\n")
	for i, id := range []string{"A", "B", "C"} {
		body := " - {action: assert, args: [visible, main]}"
		if i == 1 {
			body = " - {action: click, target: '#submit', wait_text: Never}"
		}
		qaPut(t, filepath.Join(dir, "cases", id+".yaml"), "id: "+id+"\ntitle: "+id+"\nsteps:\n - {action: open, target: /}\n"+body+"\n")
	}
	c := exec.Command(bin, "qa", "run", "--timeout", "30s")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-received:
	case <-time.After(25 * time.Second):
		_ = c.Process.Kill()
		_ = c.Wait()
		_ = exec.Command(bin, "qa", "run", "finish").Run()
		t.Fatal("write never dispatched")
	}
	start := time.Now()
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	status := qaCLI(t, false, "qa", "run", "status")
	t.Log("journal recovery", time.Since(start))
	qaCLI(t, true, "qa", "case", "finish")
	qaCLI(t, true, "click", "#submit")
	out := qaCLI(t, true, "qa", "run", "finish")
	must(t, status, "uncertain", "RUNNING")
	var result struct {
		Run   string
		Cases []struct{ ID, Status, Reason string }
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.Cases) != 3 || result.Cases[0].Status != "PASS" || result.Cases[1].Status != "INCOMPLETE" || result.Cases[2].Reason != "not started" {
		t.Fatal(out, err)
	}
	qaCLI(t, true, "qa", "run", "--failed", "--from-run", result.Run)
	if writes.Load() != 1 {
		t.Fatal("replayed write")
	}
}

func TestQACleanupAndTriage(t *testing.T) {
	dir := qaWorkspace(t)
	t.Setenv("OKO_QA_BUILD", "same")
	t.Setenv("OKO_QA_ENVIRONMENT", "test1")
	qaPut(t, filepath.Join(dir, "cases", "a.yaml"), `id: BOTH
title: Two failures
steps:
 - {action: open, target: /qa-controls.html}
 - {action: assert, args: [response, POST, /missing, '200']}
cleanup:
 - {action: assert, args: [response, POST, /missing, '200']}
 - {action: reload}
`)
	var r struct{ Run, Report string }
	parse := func(out string) {
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatal(err)
		}
	}
	parse(qaCLI(t, true, "qa", "run", "BOTH"))
	mustNot(t, qaCLI(t, false, "qa", "bugs", r.Run), "BOTH")
	parse(qaCLI(t, true, "qa", "run", "--failed", "--from-run", r.Run))
	must(t, qaCLI(t, false, "qa", "triage", r.Run), "product", "cleanup", "test data")
	must(t, qaCLI(t, false, "qa", "bugs", r.Run), "BOTH")
	must(t, qaFile(t, filepath.Join(filepath.Dir(r.Report), "events.jsonl")), `"action":"reload"`)
}

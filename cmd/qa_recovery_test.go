package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestQARecover(t *testing.T) {
	dir := t.TempDir()
	q := qaProject{root: dir, r: qaRun{ID: "pin", Automated: true, Schema: 2, Status: qaRunning, Roles: []string{"owner"}, Plan: []qaResult{{ID: "one"}, {ID: "two"}, {ID: "three"}}}}
	if err := os.MkdirAll(q.dir(), 0700); err != nil {
		t.Fatal(err)
	}
	mustSave := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	mustSave(q.save())
	mustSave(q.begin(qaCase{ID: "one"}))
	e := qaEvent{Case: "one", Number: 1, Status: qaPass, Step: qaSpec{Role: "owner", Action: "assert"}, Phase: "test"}
	mustSave(q.pending(e))
	mustSave(q.complete(e))
	q.r.Events = append(q.r.Events, e)
	mustSave(q.end())
	mustSave(q.begin(qaCase{ID: "two"}))
	e = qaEvent{Case: "two", Number: 2, Status: qaPending, Step: qaSpec{Role: "owner", Action: "click"}}
	mustSave(q.pending(e))
	f, err := os.OpenFile(filepath.Join(q.dir(), "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	mustSave(err)
	_, err = f.WriteString("{")
	mustSave(err)
	mustSave(f.Close())
	r, err := q.readRun("pin")
	mustSave(err)
	if len(r.Plan) != 3 || len(r.Cases) != 2 || r.Cases[0].Status != qaPass || r.Cases[1].Status != qaRunning || len(r.Events) != 2 || r.Events[1].Dispatch != "uncertain" {
		t.Fatal(r)
	}
	q.r = qaRun{ID: "pin", Status: qaPass, Events: []qaEvent{e}}
	mustSave(q.save())
	r, err = q.readRun("pin")
	if err != nil || len(r.Events) != 1 {
		t.Fatal(r, err)
	}
}
func TestQAAmounts(t *testing.T) {
	for _, x := range [][]string{{"0.005", "en-US", "half-even", "0"}, {"-0.005", "en-US", "half-up", "-1"}, {"1.234,565", "de-DE", "half-even", "123456"}, {"1,234.575", "en-US", "half-even", "123458"}, {"+08.50", "en-US", "half-up", "850"}} {
		n, err := qaAmount(x[0], x[1], "2", x[2])
		if err != nil || n.String() != x[3] {
			t.Fatal(x, n, err)
		}
	}
	for _, raw := range []string{"1,00", "NaN", "1e2", "-", "10,1234.99"} {
		if _, err := qaAmount(raw, "en-US", "2", "half-up"); err == nil {
			t.Fatal(raw)
		}
	}
}
func TestQACompareCauses(t *testing.T) {
	r := qaRun{Base: "http://localhost", Build: "one"}
	c := qaResult{ID: "X", Revision: "1", Status: qaFail, Failure: "first"}
	next := c
	next.Failure = "other"
	if qaChange(r, r, next, c) != "changed_failure" {
		t.Fatal(next)
	}
	next.Status = qaPass
	if qaChange(r, r, next, c) != "retry_pass" {
		t.Fatal(next)
	}
	next.Revision = "2"
	if qaChange(r, r, next, c) != "changed_test" {
		t.Fatal(next)
	}
	if _, err := qaDependencies([]qaCase{{ID: "X", Depends: []string{"Y"}}, {ID: "Y", Depends: []string{"X"}}}, []qaCase{{ID: "X"}}); err == nil {
		t.Fatal("cycle")
	}
}

func TestQAStalePointer(t *testing.T) {
	dir := t.TempDir()
	q := qaProject{root: dir, active: filepath.Join(dir, "active"), r: qaRun{ID: "done", Schema: 2, Status: qaPass}}
	if err := os.MkdirAll(q.dir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := q.save(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"done", "gone"} {
		if err := os.WriteFile(q.active, []byte(id), 0600); err != nil {
			t.Fatal(err)
		}
		if err := q.resume(); !errors.Is(err, errQAStale) {
			t.Fatal(id, err)
		}
		if _, err := os.Stat(q.active); !os.IsNotExist(err) {
			t.Fatal(id, "pointer kept")
		}
	}
}

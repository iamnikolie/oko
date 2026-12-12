package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQAExternal(t *testing.T) {
	now := time.Now().UTC()
	run := qaRun{ID: "pin", Build: "one", Environment: "seed", Started: now, Plan: []qaResult{{ID: "C", Roles: []string{"viewer"}}}}
	path := filepath.Join(t.TempDir(), "results.json")
	c := qaExternalCheck{Case: "C", Role: "viewer", Source: "reader", Time: now, Expected: "ready", Actual: "ready", Status: qaPass}
	check := func(ok bool, checks ...qaExternalCheck) {
		t.Helper()
		data, err := json.Marshal(qaExternal{Schema: 1, Run: "pin", Build: "one", Environment: "seed", Checks: checks})
		if err != nil || os.WriteFile(path, data, 0600) != nil {
			t.Fatal("cannot make test results")
		}
		if _, err = qaVerifyExternal(path, run, true); (err == nil) != ok {
			t.Fatal(checks, err)
		}
	}
	check(true, c)
	check(false)
	check(false, c, c)
	c.Actual = "failed"
	check(false, c)
	c.Status = qaFail
	check(false, c)
	c.Status = qaPass
	c.Actual = "ready"
	c.Time = now.Add(-time.Hour)
	check(false, c)
	c.Time = now
	c.Role = "owner"
	check(false, c)
}

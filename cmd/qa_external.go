package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type qaExternalCheck struct {
	Case     string    `json:"case"`
	Role     string    `json:"role"`
	Time     time.Time `json:"time"`
	Source   string    `json:"source_revision"`
	Expected string    `json:"expected"`
	Actual   string    `json:"actual"`
	Status   string    `json:"status"`
	Evidence string    `json:"evidence_id,omitempty"`
}
type qaExternal struct {
	Schema      int               `json:"schema"`
	Run         string            `json:"run"`
	Build       string            `json:"build"`
	Environment string            `json:"environment"`
	Checks      []qaExternalCheck `json:"checks"`
}

// Adapters emit comparable canonical strings. Only IDs and counts are
// returned to the caller. Never copy raw expected or actual values.
func qaVerifyExternal(path string, r qaRun, required bool) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, errors.New("missing external results")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	if err != nil || len(data) > 4<<20 {
		return 0, errors.New("cannot read external results")
	}
	var env qaExternal
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&env) != nil || d.Decode(new(any)) != io.EOF || env.Schema != 1 || env.Run != r.ID || env.Build != r.Build || env.Environment != r.Environment || len(env.Checks) == 0 {
		return 0, errors.New("invalid or mismatched external results")
	}
	need := map[string]bool{}
	for _, p := range r.Plan {
		for _, role := range p.Roles {
			need[p.ID+"/"+role] = true
		}
	}
	for _, c := range env.Checks {
		key := c.Case + "/" + c.Role
		if !need[key] || !qaID.MatchString(c.Source) || c.Evidence != "" && !qaID.MatchString(c.Evidence) || c.Time.Before(r.Started) || c.Time.After(time.Now().Add(time.Minute)) || strings.TrimSpace(c.Expected) == "" || strings.TrimSpace(c.Actual) == "" || c.Status != qaPass && c.Status != qaFail {
			return 0, errors.New("duplicate, stale or invalid external check")
		}
		if (c.Expected == c.Actual) != (c.Status == qaPass) {
			return 0, fmt.Errorf("contradictory external check %s", key)
		}
		if c.Status != qaPass {
			return len(env.Checks), fmt.Errorf("failed external check %s", key)
		}
		delete(need, key)
	}
	if required && len(need) > 0 {
		return len(env.Checks), fmt.Errorf("missing external checks for %s", strings.Join(qaKeys(need), ", "))
	}
	return len(env.Checks), nil
}

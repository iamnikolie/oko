package cmd

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

func qaBuild() string {
	if s := os.Getenv("OKO_QA_BUILD"); s != "" {
		return s
	}
	return os.Getenv("CI_COMMIT_SHA")
}
func qaKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
func qaHash(v any) string                   { b, _ := json.Marshal(v); return fingerprint(string(b)) }
func (q *qaProject) policy() string {
	return qaHash([]any{q.r.Roles, q.r.Screens, q.r.Video, q.r.Mask, q.r.Strict})
}

func qaExpandExamples(c qaCase) ([]qaCase, error) {
	if len(c.Examples) == 0 {
		return []qaCase{c}, nil
	}
	var out []qaCase
	for _, name := range qaKeys(c.Examples) {
		if !qaID.MatchString(name) {
			return nil, fmt.Errorf("invalid example ID %q", name)
		}
		row := c
		row.ID += "-" + name
		row.Title += " / " + name
		row.Examples = nil
		row.Params = map[string]string{}
		maps.Copy(row.Params, c.Params)
		maps.Copy(row.Params, c.Examples[name])
		out = append(out, row)
	}
	return out, nil
}

// Preserve the order of independent cases, including dependencies exactly once.
func qaDependencies(all, selected []qaCase) ([]qaCase, error) {
	index := map[string]qaCase{}
	for _, c := range all {
		if !c.Draft {
			index[c.ID] = c
		}
	}
	seen := map[string]int{}
	var result []qaCase
	var visit func(string) error
	visit = func(id string) error {
		switch seen[id] {
		case 1:
			return fmt.Errorf("dependency cycle at %s", id)
		case 2:
			return nil
		}
		c, ok := index[id]
		if !ok {
			return fmt.Errorf("unknown or draft prerequisite %s", id)
		}
		seen[id] = 1
		for _, dep := range c.Depends {
			if err := visit(dep); err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
		}
		seen[id] = 2
		result = append(result, c)
		return nil
	}
	for _, c := range selected {
		if err := visit(c.ID); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (q *qaProject) freeze(cases []qaCase) ([]qaResult, error) {
	// Conservative invalidation also covers acceptance criteria stored outside the map.
	inputs := map[string]string{}
	for _, name := range []string{"product-map.yaml", "requirements", "baselines"} {
		err := filepath.WalkDir(filepath.Join(q.root, name), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("invalid QA input %s", path)
			}
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			rel, _ := filepath.Rel(q.root, path)
			inputs[rel] = fingerprint(string(b))
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	shared := qaHash(inputs)
	revisions := map[string]string{}
	var out []qaResult
	for _, c := range cases {
		role := q.cfg.Roles[0]
		roles := map[string]bool{}
		for i, step := range slices.Concat(c.Setup, c.Steps) {
			if step.Role != "" {
				role = step.Role
			}
			if i >= len(c.Setup) && step.isCheck() {
				roles[role] = true
			}
		}
		var fixture string
		if c.Fixture != "" {
			if !qaID.MatchString(c.Fixture) {
				return nil, fmt.Errorf("invalid fixture ID")
			}
			b, err := os.ReadFile(filepath.Join(q.root, "fixtures", c.Fixture+".yaml"))
			if err != nil {
				return nil, err
			}
			fixture = fingerprint(string(b))
		}
		var deps []string
		for _, id := range c.Depends {
			deps = append(deps, revisions[id])
		}
		c.Source = ""
		rev := qaHash([]any{shared, c, fixture, deps, q.cfg.Roles})
		revisions[c.ID] = rev
		out = append(out, qaResult{Steps: len(c.Setup) + len(c.Steps) + len(c.Cleanup), ID: c.ID, Title: c.Title, Status: qaPending, Revision: rev, Roles: qaKeys(roles), Feature: c.Feature, Priority: c.Priority, Requirements: c.Requirements, Depends: c.Depends})
	}
	return out, nil
}

func (q *qaProject) blocked(c qaCase) bool {
	var blockers []string
	for _, dep := range c.Depends {
		if !slices.ContainsFunc(q.r.Cases, func(x qaResult) bool { return x.ID == dep && x.Status == qaPass }) {
			blockers = append(blockers, dep)
		}
	}
	if len(blockers) == 0 {
		return false
	}
	res := q.r.Plan[len(q.r.Cases)]
	res.Status = qaBlocked
	res.BlockedBy = blockers
	res.Reason = "prerequisite failed"
	q.classify(&res)
	q.r.Cases = append(q.r.Cases, res)
	return true
}

func qaCause(e qaEvent) string {
	switch {
	case e.Phase == "setup":
		return "setup"
	case e.Phase == "cleanup":
		return "cleanup"
	case e.Dispatch == "uncertain" || e.Dispatch == "unknown":
		return "uncertain dispatch"
	case strings.Contains(e.Actual, "timed out"):
		return "timeout"
	case strings.Contains(e.Actual, "evidence"):
		return "evidence"
	case e.Step.Action == "assert":
		return "expectation"
	case e.Step.Action == "open":
		return "navigation"
	default:
		return "interaction"
	}
}

var qaDuration = regexp.MustCompile(`\b[0-9]+ ms\b`)

func qaFailure(e qaEvent, index int) string {
	check := ""
	if len(e.Step.Args) > 0 {
		check = e.Step.Args[0]
	}
	return qaHash([]any{e.Phase, index, e.Step.Role, e.Step.Action, e.Step.Name, check, e.Step.Target, e.Step.Args, e.Dispatch, qaCause(e), qaDuration.ReplaceAllString(e.Actual, "<duration>")})
}
func qaChange(newer, older qaRun, c, was qaResult) string {
	switch {
	case originOf(newer.Base) != originOf(older.Base):
		return "different_origin"
	case c.Revision != was.Revision:
		return "changed_test"
	case newer.Inputs != older.Inputs:
		return "changed_inputs"
	case newer.Environment != older.Environment || newer.Policy != older.Policy || newer.Runner != older.Runner:
		return "changed_environment"
	case was.Status == qaFail && c.Status == qaFail && was.Failure != c.Failure:
		return "changed_failure"
	case was.Status == qaPass && c.Status == qaFail:
		return "regressed"
	case was.Status == qaFail && c.Status == qaPass:
		if newer.Build == older.Build {
			return "retry_pass"
		}
		return "candidate_fix"
	case was.Status != c.Status:
		return "changed"
	default:
		return "unchanged"
	}
}
func (q *qaProject) classify(c *qaResult) {
	if q.parent == nil {
		return
	}
	for _, old := range q.parent.Cases {
		if old.ID == c.ID {
			c.Prior = old.Status
			c.First = old.First
			if c.First == "" {
				c.First = old.Status
			}
			c.Change = qaChange(q.r, *q.parent, *c, old)
			return
		}
	}
	c.Change = "added"
}

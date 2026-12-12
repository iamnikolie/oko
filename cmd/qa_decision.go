package cmd

import (
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func qaPinned(id string) bool { return qaID.MatchString(id) && id != "last" && id != "previous" }

// Validate references before reading files for sharing or release review.
func qaEvidence(dir string, e qaEvent, name string) ([]byte, error) {
	if name == "" || filepath.Dir(name) != "evidence" || !slices.Contains([]string{".png", ".gif"}, filepath.Ext(name)) || filepath.Clean(name) != name {
		return nil, errors.New("invalid or absent evidence")
	}
	d, err := os.Lstat(filepath.Join(dir, "evidence"))
	if err != nil || !d.IsDir() {
		return nil, errors.New("missing evidence directory")
	}
	path := filepath.Join(dir, name)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > 64<<20 {
		return nil, errors.New("missing or oversized evidence")
	}
	data, err := os.ReadFile(path)
	if err != nil || fingerprint(string(data)) != e.Digests[name] {
		return nil, errors.New("unverified evidence")
	}
	return data, nil
}
func qaArtifacts(r qaRun, e qaEvent) []string {
	names := []string{}
	if r.Screens || r.Video {
		names = append(names, e.Before, e.After)
	}
	if r.Video {
		names = append(names, e.Clip)
	}
	if e.Diff != "" {
		names = append(names, e.Diff)
	}
	return names
}

func (q *qaProject) review(r qaRun, faults map[string]int) ([]string, error) {
	var issues []string
	add := func(s string) { issues = append(issues, s) }
	if !r.Automated || !r.Strict || r.Schema != 2 || r.Runner == "" || r.Finished == nil || len(r.Plan) == 0 || len(r.Plan) != len(r.Cases) {
		add("missing or incomplete strict plan")
		return issues, nil
	}
	if r.Build == "" || r.Build != qaBuild() || r.Environment == "" || os.Getenv("OKO_QA_ENVIRONMENT") != r.Environment || r.Base != q.cfg.Base {
		add("build, environment or base changed")
	}
	current := qaProject{r: qaRun{Roles: q.cfg.Roles, Screens: q.cfg.Screens, Video: q.cfg.Video || r.Video, Strict: true, Mask: q.cfg.Mask}}
	if r.Policy != current.policy() || r.Policy != (&qaProject{r: r}).policy() {
		add("evidence policy changed")
	}
	ids := make([]string, len(r.Plan))
	for i, c := range r.Plan {
		ids[i] = c.ID
	}
	cases, err := q.selectCases(ids, qaFilter{})
	if err != nil {
		return nil, err
	}
	plan, err := q.freeze(cases)
	if err != nil {
		return nil, err
	}
	if qaHash(plan) != qaHash(r.Plan) {
		add("reviewed plan changed")
	}
	if len(faults) == 0 {
		if r.Status != qaPass {
			add("unsuccessful run")
		}
		all, err := q.catalog()
		if err != nil {
			return nil, err
		}
		for _, candidate := range all {
			if !candidate.Draft && candidate.Priority == "critical" && !slices.Contains(ids, candidate.ID) {
				add("missing critical case " + candidate.ID)
			}
		}
		rows, err := q.coverageRows(r.ID)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			for _, id := range row.Unverified {
				add("unverified " + row.ID + "/" + id)
			}
		}
	} else if r.Status != qaFail {
		add("missed seeded faults")
	}
	for id := range faults {
		if !slices.Contains(ids, id) {
			add("unknown fault case " + id)
		}
	}
	evs := map[string][]qaEvent{}
	for i, e := range r.Events {
		if e.Number != i+1 || !slices.Contains(ids, e.Case) {
			add("unmatched journal event")
			break
		}
		evs[e.Case] = append(evs[e.Case], e)
	}
	for i, c := range r.Cases {
		p := r.Plan[i]
		if c.ID != p.ID || c.Revision == "" || c.Revision != p.Revision || c.Change == "retry_pass" {
			add(c.ID + " changed, unverified or unstable")
		}
		want := faults[c.ID]
		if want == 0 && c.Status != qaPass || want > 0 && c.Status != qaFail {
			add(c.ID + " unexpected " + c.Status)
		}
		trace, checked, used := map[string]bool{}, map[string]bool{}, map[string]bool{}
		matched := false
		steps := 0
		for j, e := range evs[c.ID] {
			if e.Dispatch == "uncertain" || e.Dispatch == "unknown" {
				add(c.ID + " uncertain dispatch")
			}
			if e.Status != qaPass {
				if want == j+1 && e.Status == qaFail && e.Phase == "test" && e.Step.Action == "assert" && e.Actual != "" && !strings.Contains(e.Actual, "incomplete observation") && c.Reason == "expectation" {
					matched = true
				} else {
					add(fmt.Sprintf("%s unexpected failure at step %d", c.ID, j+1))
				}
			}
			for _, name := range qaArtifacts(r, e) {
				if _, err := qaEvidence(filepath.Join(q.root, "runs", r.ID), e, name); err != nil {
					add(fmt.Sprintf("%s step %d missing or changed evidence", c.ID, j+1))
					break
				}
			}
			if e.Phase != "trace" {
				used[e.Step.Role] = true
			}
			if e.Phase == "trace" {
				if e.Status == qaPass && e.WindowStart > 0 && slices.Equal(e.Step.Args, []string{"clean-trace"}) {
					trace[e.Step.Role] = true
				}
			} else {
				steps++
				if e.Phase == "test" && e.Step.isCheck() && e.Status == qaPass {
					checked[e.Step.Role] = true
				}
			}
		}
		if want > 0 {
			if !matched {
				add(c.ID + " expected fault not observed at specified assertion")
			}
			continue
		}
		if p.Steps != steps || len(p.Roles) == 0 || c.Checks == 0 {
			add(c.ID + " incomplete steps or checks")
		}
		for _, role := range p.Roles {
			if !checked[role] {
				add(c.ID + " missing check for " + role)
			}
		}
		for role := range used {
			if !trace[role] {
				add(c.ID + " incomplete trace for " + role)
			}
		}
	}
	return issues, nil
}

func (q *qaProject) qaVerdict(runs []qaRun, issues []string, external int) error {
	var ids []string
	var results []map[string]any
	for _, r := range runs {
		ids = append(ids, r.ID)
		v := qaSummary(r)
		results = append(results, map[string]any{"run": r.ID, "report": filepath.Join(q.root, "runs", r.ID, "report.html"), "passed": v.Pass, "failed": v.Fail, "blocked": v.Blocked, "incomplete": v.Pending, "planned": len(r.Plan)})
	}
	eligible := len(issues) == 0
	if issues == nil {
		issues = []string{}
	}
	scope := "browser-only"
	if external > 0 {
		scope = "adapter-assisted"
	}
	if err := printJSON(map[string]any{"runs": ids, "results": results, "eligible": eligible, "scope": scope, "external_checks": external, "issues": issues}); err != nil {
		return err
	}
	if !eligible {
		return errors.New("release review required")
	}
	return nil
}
func qaDecisionCommands() {
	var external string
	var required bool
	decision := qaCommand("decision RUN", "Check one exact candidate against current requirements and evidence", cobra.ExactArgs(1), false, func(q *qaProject, args []string) error {
		if !qaPinned(args[0]) {
			return errors.New("provide an exact run ID")
		}
		r, err := q.readRun(args[0])
		if err != nil {
			return err
		}
		issues, err := q.review(r, nil)
		if err != nil {
			return err
		}
		n := 0
		if required || external != "" {
			n, err = qaVerifyExternal(external, r, required)
			if err != nil {
				issues = append(issues, err.Error())
			}
		}
		return q.qaVerdict([]qaRun{r}, issues, n)
	})
	decision.Flags().StringVar(&external, "external", "", "versioned independent checks for this run")
	decision.Flags().BoolVar(&required, "require-external", false, "require independent results for every planned case and checked role")
	var fault string
	var expect []string
	qualify := qaCommand("qualify FIRST SECOND THIRD", "Verify three consecutive clean executions and one fault control", cobra.ExactArgs(3), false, func(q *qaProject, args []string) error {
		faults := map[string]int{}
		for _, pair := range expect {
			id, step, ok := strings.Cut(pair, "@")
			var n int
			if _, err := fmt.Sscan(step, &n); err != nil || !ok || fmt.Sprint(n) != step || n < 1 || !qaID.MatchString(id) || faults[id] != 0 {
				return errors.New("use unique CASE@STEP fault expectations")
			}
			faults[id] = n
		}
		if len(faults) == 0 {
			return errors.New("provide --expect-fault CASE@STEP")
		}
		var issues []string
		var runs []qaRun
		ids := append(slices.Clone(args), fault)
		for i, id := range ids {
			if !qaPinned(id) || slices.Contains(ids[:i], id) {
				return errors.New("use four distinct exact run IDs")
			}
			r, err := q.readRun(id)
			if err != nil {
				return err
			}
			if i > 0 {
				first := runs[0]
				if qaHash(r.Plan) != qaHash(first.Plan) || r.Runner != first.Runner || r.Policy != first.Policy || r.Inputs != first.Inputs {
					issues = append(issues, "different plan, runner or policy")
				}
				if i < 3 && (runs[i-1].Finished == nil || r.Started.Before(*runs[i-1].Finished)) {
					issues = append(issues, "runs must be consecutive and ordered")
				}
			}
			var expected map[string]int
			if i == 3 {
				expected = faults
			}
			reasons, err := q.review(r, expected)
			if err != nil {
				return err
			}
			for _, msg := range reasons {
				issues = append(issues, id+" "+msg)
			}
			runs = append(runs, r)
		}
		files, err := os.ReadDir(filepath.Join(q.root, "runs"))
		if err != nil {
			return err
		}
		for _, f := range files {
			if !f.IsDir() || f.Name() <= ids[0] || f.Name() >= ids[2] || f.Name() == ids[1] {
				continue
			}
			other, err := q.readRun(f.Name())
			if err != nil {
				return err
			}
			if qaHash(other.Plan) == qaHash(runs[0].Plan) && other.Base == runs[0].Base {
				issues = append(issues, "intervening execution "+other.ID)
			}
		}
		return q.qaVerdict(runs, issues, 0)
	})
	qualify.Flags().StringVar(&fault, "fault-run", "", "exact fault-control run ID")
	qualify.Flags().StringSliceVar(&expect, "expect-fault", nil, "seeded failing case and 1-based assertion position including setup (CASE@STEP)")
	qaCmd.AddCommand(decision, qualify)
}

package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/go-rod/rod"
)

type qaFilter struct {
	From                      string
	Strict                    bool
	Suite, Tag, Changed, Name string
	Failed, Video, Dry        bool
	Set                       []string
}
type qaSuite struct {
	Cases []string `yaml:"cases"`
	Tags  []string `yaml:"tags"`
}
type qaFeature struct {
	ID           string   `yaml:"id" json:"id"`
	Title        string   `yaml:"title" json:"title"`
	Requirements []string `yaml:"requirements" json:"requirements"`
	Roles        []string `yaml:"roles" json:"roles"`
	Paths        []string `yaml:"paths" json:"paths"`
}
type qaMap struct {
	Features []qaFeature `yaml:"features"`
}

func (q *qaProject) features() ([]qaFeature, error) {
	var m qaMap
	if err := qaRead(filepath.Join(q.root, "product-map.yaml"), &m); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, f := range m.Features {
		if !qaID.MatchString(f.ID) || seen[f.ID] {
			return nil, fmt.Errorf("invalid or duplicate feature %q", f.ID)
		}
		seen[f.ID] = true
	}
	return m.Features, nil
}
func (q *qaProject) catalog() ([]qaCase, error) {
	var cases []qaCase
	seen := map[string]bool{}
	err := filepath.WalkDir(filepath.Join(q.root, "cases"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !(strings.HasSuffix(path, ".yaml") || strings.HasSuffix(path, ".yml")) {
			return nil
		}
		var c qaCase
		if err := qaRead(path, &c); err != nil {
			return err
		}
		if !qaID.MatchString(c.ID) || seen[c.ID] || c.Title == "" || len(c.Steps) == 0 {
			return fmt.Errorf("invalid, empty or duplicate case in %s", path)
		}
		seen[c.ID] = true
		c.Source = filepath.Base(path)
		expanded, err := qaExpandExamples(c)
		if err != nil {
			return err
		}
		cases = append(cases, expanded...)
		return nil
	})
	ids := map[string]bool{}
	for _, c := range cases {
		if !qaID.MatchString(c.ID) || ids[c.ID] {
			return nil, fmt.Errorf("duplicate or invalid expanded case %s", c.ID)
		}
		ids[c.ID] = true
	}
	return cases, err
}
func (q *qaProject) impact(base string) (map[string]bool, error) {
	if strings.HasPrefix(base, "-") {
		return nil, errors.New("invalid diff base")
	}
	if base == "mr" {
		base = os.Getenv("CI_MERGE_REQUEST_DIFF_BASE_SHA")
		if base == "" {
			return nil, errors.New("missing CI_MERGE_REQUEST_DIFF_BASE_SHA, use --changed BASE_SHA")
		}
	}
	cmd := exec.Command("git", "diff", "--name-only", "-z", base+"...HEAD", "--")
	cmd.Dir = filepath.Dir(q.root)
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("cannot diff %s...HEAD, fetch the base revision first", base)
	}
	features, err := q.features()
	if err != nil {
		return nil, err
	}
	matched := map[string]bool{}
	for _, path := range strings.Split(string(data), "\x00") {
		if path == "" {
			continue
		}
		found := false
		for _, feature := range features {
			for _, prefix := range feature.Paths {
				if prefix != "" && strings.HasPrefix(path, prefix) {
					found = true
					matched[feature.ID] = true
				}
			}
		}
		if !found {
			matched["*"] = true
		}
	}
	return matched, nil
}
func (q *qaProject) selectCases(ids []string, o qaFilter) ([]qaCase, error) {
	cases, err := q.catalog()
	if err != nil {
		return nil, err
	}
	var suite qaSuite
	if o.Suite != "" {
		if !qaID.MatchString(o.Suite) {
			return nil, errors.New("invalid suite name")
		}
		if err = qaRead(filepath.Join(q.root, "suites", o.Suite+".yaml"), &suite); err != nil {
			return nil, err
		}
		if len(suite.Cases)+len(suite.Tags) == 0 {
			return nil, errors.New("empty suite")
		}
	}
	var impact map[string]bool
	if o.Changed != "" {
		if impact, err = q.impact(o.Changed); err != nil {
			return nil, err
		}
	}
	var failed []string
	if o.From != "" && !qaPinned(o.From) {
		return nil, errors.New("use an exact source run ID")
	}
	if o.Failed || o.From != "" {
		last, err := q.readRun(o.From)
		if err != nil {
			return nil, err
		}
		if last.Finished == nil || originOf(last.Base) != originOf(q.cfg.Base) {
			return nil, errors.New("source run must be finished and from this origin")
		}
		if o.Failed && !o.Dry && slices.ContainsFunc(last.Events, func(e qaEvent) bool { return e.Dispatch == "uncertain" || e.Dispatch == "unknown" }) {
			return nil, errors.New("uncertain dispatch in source run, reconcile committed state before starting a new run")
		}
		q.parent = &last
		for _, c := range last.Cases {
			if o.Failed && (c.Status == qaFail || c.Status == qaBlocked || c.Status == qaPending) {
				failed = append(failed, c.ID)
			}
		}
	}
	for _, id := range slices.Concat(ids, suite.Cases, failed) {
		if !slices.ContainsFunc(cases, func(c qaCase) bool { return c.ID == id && !c.Draft }) {
			return nil, fmt.Errorf("unknown or draft case %s", id)
		}
	}
	var selected []qaCase
	for _, c := range cases {
		if c.Draft || len(ids) > 0 && !slices.Contains(ids, c.ID) || o.Failed && !slices.Contains(failed, c.ID) {
			continue
		}
		if o.Tag != "" && !slices.Contains(c.Tags, o.Tag) && o.Tag != c.Priority {
			continue
		}
		if o.Suite != "" && !slices.Contains(suite.Cases, c.ID) && !slices.ContainsFunc(suite.Tags, func(tag string) bool { return tag == "*" || slices.Contains(c.Tags, tag) }) {
			continue
		}
		if impact != nil && !impact["*"] && !impact[c.Feature] && !slices.Contains(c.Tags, "smoke") {
			continue
		}
		selected = append(selected, c)
	}
	if len(selected) == 0 {
		return nil, errors.New("no reviewed cases match this selection")
	}
	return qaDependencies(cases, selected)
}

type qaAction struct {
	src, live qaSpec
	phase     string
}

func qaExpand(text string, params map[string]string) (string, error) {
	var err error
	s := qaParam.ReplaceAllStringFunc(text, func(token string) string {
		key := token[2 : len(token)-2]
		val, ok := params[key]
		if !ok {
			err = fmt.Errorf("provide --set %s=VALUE or OKO_QA_PARAM_%s", key, key)
		}
		return val
	})
	if strings.Contains(qaParam.ReplaceAllString(s, ""), "{{") {
		return "", errors.New("unresolved template value")
	}
	return s, err
}
func (q *qaProject) compile(c qaCase, overrides map[string]string, used map[string]bool) ([]qaAction, error) {
	params := map[string]string{}
	if c.Fixture != "" {
		if !qaID.MatchString(c.Fixture) {
			return nil, errors.New("invalid fixture name")
		}
		if err := qaRead(filepath.Join(q.root, "fixtures", c.Fixture+".yaml"), &params); err != nil {
			return nil, err
		}
	}
	for k, v := range c.Params {
		params[k] = v
	}
	params["run_id"] = q.r.ID
	params["case_id"] = c.ID
	captures := map[string]bool{}
	var out []qaAction
	checks := 0
	for _, block := range []struct {
		name  string
		steps []qaSpec
	}{{"setup", c.Setup}, {"test", c.Steps}, {"cleanup", c.Cleanup}} {
		for i, src := range block.steps {
			st := src
			st.Args = slices.Clone(src.Args)
			fields := []*string{&st.Target, &st.Value, &st.WaitText, &st.WaitGone, &st.WaitURL}
			for i := range st.Args {
				fields = append(fields, &st.Args[i])
			}
			for _, field := range fields {
				for _, m := range qaParam.FindAllStringSubmatch(*field, -1) {
					key := m[1]
					if captures[key] {
						if !(field == &st.Value && (st.Action == "fill" || st.Action == "type") || st.Action == "assert" && len(st.Args) > 2 && field == &st.Args[len(st.Args)-1] && slices.Contains([]string{"value", "blur-value", "exact-text", "cell"}, st.Args[0])) {
							return nil, errors.New("output can only supply an input or exact expectation")
						}
						params[key] = "{{" + key + "}}"
						continue
					}
					if key == "run_id" || key == "case_id" {
						continue
					}
					if val, ok := os.LookupEnv("OKO_QA_PARAM_" + key); ok {
						params[key] = val
					}
					if val, ok := overrides[key]; ok {
						params[key] = val
						used[key] = true
					}
					if strings.Contains(params[key], "{{") {
						return nil, errors.New("nested parameter value")
					}
					if _, ok := params[key]; !ok && q.preview {
						q.unresolved[key] = true
						params[key] = "1"
					}
				}
				val, err := qaExpand(*field, params)
				if err != nil {
					return nil, err
				}
				*field = val
			}
			if st.Role != "" && !slices.Contains(q.r.Roles, st.Role) {
				return nil, fmt.Errorf("unconfigured role %q", st.Role)
			}
			if st.WaitText != "" || st.WaitURL != "" || st.WaitGone != "" {
				if _, err := resolveClickExpectation(st.WaitText, st.WaitGone, st.WaitURL); err != nil {
					return nil, err
				}
				if st.Action != "click" && st.Action != "press" && st.Action != "fill" && !(st.Action == "type" && len(st.Args) > 0) {
					return nil, errors.New("invalid wait on " + st.Action)
				}
				if block.name == "test" {
					checks++
				}
			}
			if !qaAllow && (st.Destructive || st.Action == "click" && qaRisk.MatchString(st.Name+" "+st.Target+" "+st.Label)) {
				return nil, errors.New("destructive step requires --allow-destructive")
			}
			if st.Action != "assert" && st.Action != "press" && st.Action != "wait" && st.Action != "type" && st.Action != "capture" && len(st.Args) > 0 {
				return nil, errors.New("unexpected args for " + st.Action)
			}
			if st.Value != "" && st.Action != "fill" && st.Action != "type" {
				return nil, errors.New("unexpected value for " + st.Action)
			}
			switch st.Action {
			case "capture":
				if len(st.Args) != 2 || !paramName.MatchString(st.Args[0]) || !slices.Contains([]string{"text", "value", "checked", "decimal"}, st.Args[1]) || st.Target == "" {
					return nil, errors.New("capture requires target and [name, text|value|checked|decimal]")
				}
				if _, ok := params[st.Args[0]]; ok || captures[st.Args[0]] {
					return nil, errors.New("duplicate output name")
				}
				captures[st.Args[0]] = true
			case "viewport":
				if _, _, err := qaViewport(st.Target); err != nil {
					return nil, err
				}
			case "network":
				if st.Target != "offline" && st.Target != "online" {
					return nil, errors.New("network requires offline or online")
				}
			case "assert":
				if err := qaValidateAssert(st.Args); err != nil {
					return nil, fmt.Errorf("%s step %d: %w", block.name, i+1, err)
				}
				if block.name == "test" {
					checks++
				}
			case "open":
				if st.Target == "" {
					return nil, errors.New("missing navigation target")
				}
				resolved, err := q.resolve(st.Target)
				if err != nil {
					return nil, err
				}
				st.Target = resolved
			case "click", "fill", "hover":
				if st.Target == "" {
					return nil, errors.New("target required")
				}
			case "press":
				if len(st.Args) == 0 {
					return nil, errors.New("missing key")
				}
				if _, err := parseCombos(st.Args); err != nil {
					return nil, err
				}
			case "type":
				if len(st.Args) > 0 && !slices.Equal(st.Args, []string{"submit"}) {
					return nil, errors.New("type accepts only [submit]")
				}
			case "wait":
				if len(st.Args) == 0 {
					st.Args = []string{"", "", ""}
				}
				if len(st.Args) != 3 || st.Target+strings.Join(st.Args, "") == "" {
					return nil, errors.New("wait needs target or [text, url, gone]")
				}
			case "reload", "snap", "check":
			default:
				return nil, fmt.Errorf("unsupported case action %q", st.Action)
			}
			out = append(out, qaAction{src, st, block.name})
		}
	}
	if checks == 0 {
		return nil, errors.New("case needs an explicit assertion in steps")
	}
	if len(out) > 1000 {
		return nil, errors.New("too many steps")
	}
	return out, nil
}
func (q *qaProject) perform(st qaSpec) error {
	if err := q.bindOutputs(&st); err != nil {
		return err
	}
	return run(func(s *session) error {
		p, err := s.page()
		if err != nil {
			return err
		}
		until, _ := s.ctx.Deadline()
		switch st.Action {
		case "viewport", "network":
			return q.emulate(p, st)
		case "capture":
			return q.captureValue(p, st)
		case "open", "reload":
			if st.Action == "open" {
				err = p.Navigate(st.Target)
			} else {
				err = p.Reload()
			}
			if err != nil {
				return err
			}
			if err = p.WaitLoad(); err != nil {
				return err
			}
			settleUntil(p, until)
			return nil
		case "assert":
			actual, e := qaAssert(p, st.Args, q)
			qaActive.e.Actual = actual
			return e
		case "snap":
			_, err := collectSnapshot(p, snapOpts{max: 400})
			return err
		case "check":
			actual, e := qaAssert(p, []string{"no-layout-issues"}, q)
			qaActive.e.Actual = actual
			return e
		case "wait":
			var targets []string
			if st.Target != "" {
				targets = []string{st.Target}
			}
			for _, t := range []string{st.Target, st.Args[2]} {
				if e := validateSelector(p, t); e != nil {
					return e
				}
			}
			for time.Now().Before(until) {
				ok, _ := waitCheck(p, targets, st.Args[0], st.Args[1], st.Args[2])
				if ok {
					return nil
				}
				time.Sleep(80 * time.Millisecond)
			}
			return errors.New("wait timed out")
		case "hover":
			el, e := element(p, st.Target)
			if e != nil {
				return e
			}
			pt, e := interactable(el)
			if e != nil {
				return e
			}
			return el.Page().Mouse.MoveTo(*pt)
		}
		a := actionRequest{name: st.Action, target: st.Target, text: st.Value, submit: st.Action == "type" && len(st.Args) > 0}
		if st.Action == "press" {
			combos, e := parseCombos(st.Args)
			if e != nil {
				return e
			}
			a.perform = func(s *session, p *rod.Page) (string, error) {
				for _, combo := range combos {
					if err := s.pressKeys(p, nil, combo.mods, combo.keys); err != nil {
						return "", err
					}
				}
				return "pressed", nil
			}
		}
		exp, _ := resolveClickExpectation(st.WaitText, st.WaitGone, st.WaitURL)
		opts := actionOptions{deadline: until, expect: exp, sequence: true, structured: true, confirm: func() error { return checkOrigin(p, originOf(q.r.Base)) }}
		return executeAction(s, p, a, opts, &clickOutcomeReport{})
	})
}
func (q *qaProject) execute(ids []string, o qaFilter) error {
	cases, err := q.selectCases(ids, o)
	if err != nil {
		return err
	}
	q.preview = o.Dry
	overrides, used := map[string]string{}, map[string]bool{}
	for _, pair := range o.Set {
		key, val, ok := strings.Cut(pair, "=")
		if !ok || !paramName.MatchString(key) {
			return errors.New("expected --set name=value")
		}
		if _, ok = overrides[key]; ok {
			return errors.New("duplicate --set")
		}
		overrides[key] = val
	}
	q.r = qaRun{Base: q.cfg.Base, Roles: q.cfg.Roles, ID: qaRunID()}
	prepared := make(map[string][]qaAction, len(cases))
	var preview []map[string]any
	for _, c := range cases {
		q.unresolved = map[string]bool{}
		steps, e := q.compile(c, overrides, used)
		if e != nil {
			return fmt.Errorf("%s (%s): %w", c.ID, c.Source, e)
		}
		prepared[c.ID] = steps
		preview = append(preview, map[string]any{"id": c.ID, "title": c.Title, "steps": len(c.Steps), "feature": c.Feature, "priority": c.Priority, "requirements": c.Requirements, "preconditions": c.Preconditions, "depends_on": c.Depends, "setup": len(c.Setup), "cleanup": len(c.Cleanup), "unresolved": qaKeys(q.unresolved)})
	}
	for key := range overrides {
		if !used[key] {
			return fmt.Errorf("unused parameter %q", key)
		}
	}
	if o.Dry {
		return printJSON(preview)
	}
	if o.Strict && (qaBuild() == "" || os.Getenv("OKO_QA_ENVIRONMENT") == "") {
		return errors.New("strict runs require OKO_QA_BUILD (or CI_COMMIT_SHA) and OKO_QA_ENVIRONMENT")
	}
	plan, err := q.freeze(cases)
	if err != nil {
		return err
	}
	if o.Name == "" {
		o.Name = "Regression"
	}
	if err = q.startRun(o.Name, o.Video, q.r.ID); err != nil {
		return err
	}
	q.r.Automated = true
	if len(overrides) > 0 {
		q.r.Inputs = qaHash(overrides)
	}
	q.r.Plan = plan
	q.r.Strict = o.Strict
	q.r.Policy = q.policy()
	if q.parent != nil {
		q.r.Parent = q.parent.ID
	}
	if err = q.save(); err != nil {
		return err
	}
	defer q.closeObservers()
	for _, c := range cases {
		if q.blocked(c) {
			if err = q.saveAttempt(); err != nil {
				return err
			}
			continue
		}
		steps := prepared[c.ID]
		if err = q.begin(c); err != nil {
			return err
		}
		q.needsObserver = o.Strict
		roles := map[string]bool{}
		role := q.r.Roles[0]
		for _, a := range steps {
			if a.live.Role != "" {
				role = a.live.Role
			}
			roles[role] = true
			if a.live.Action == "network" || a.live.Action == "viewport" || a.live.Action == "assert" && qaWindow(a.live.Args[0]) {
				q.needsObserver = true
			}
		}
		if o.Strict {
			var extra []qaAction
			order := qaKeys(roles)
			order = slices.DeleteFunc(order, func(r string) bool { return r == role })
			order = append(order, role)
			for _, r := range order {
				st := qaSpec{Action: "assert", Role: r, Name: "Verify complete case trace", Args: []string{"clean-trace"}}
				extra = append(extra, qaAction{st, st, "trace"})
			}
			steps = append(steps, extra...)
		}
		failed := false
		for _, step := range steps {
			if failed && step.phase != "cleanup" && step.phase != "trace" {
				continue
			}
			if step.phase == "trace" && failed && q.observers[step.live.Role] == nil {
				continue
			}
			err = q.recordStep(step.src, step.live, step.phase, qaAllow, func() error { return q.perform(step.live) })
			if err != nil {
				if q.r.Events == nil || q.r.Events[len(q.r.Events)-1].Status != qaFail {
					return err
				}
				fmt.Fprintf(stderr, "%s step %d: %s\n", c.ID, len(q.r.Events), qaError(err))
				failed = true
			}
		}
		if err = q.end(); err != nil {
			return err
		}
	}
	return q.finish()
}
func (q *qaProject) promote(id, from, caseID string) error {
	r, err := q.readRun(from)
	if err != nil {
		return err
	}
	if caseID == "" && len(r.Cases) == 1 {
		caseID = r.Cases[0].ID
	}
	if caseID == "" {
		return errors.New("choose --case ID from the source run")
	}
	if id == "" {
		id = caseID
	}
	if !qaID.MatchString(id) {
		return errors.New("invalid case ID")
	}
	c := qaCase{ID: id, Title: caseID, Draft: true}
	for _, res := range r.Cases {
		if res.ID == caseID {
			c.Title = res.Title
			c.Feature = res.Feature
			c.Requirements = res.Requirements
		}
	}
	for _, e := range r.Events {
		if e.Case != caseID {
			continue
		}
		st := e.Step
		if e.Locator != "" {
			if st.Action == "assert" && len(st.Args) > 1 {
				st.Args[1] = e.Locator
			} else {
				st.Target = e.Locator
			}
		}
		switch st.Action {
		case "assert", "open", "reload", "click", "press", "type", "fill", "hover", "wait", "snap", "check":
		default:
			continue
		}
		switch e.Phase {
		case "setup":
			c.Setup = append(c.Setup, st)
		case "cleanup":
			c.Cleanup = append(c.Cleanup, st)
		default:
			c.Steps = append(c.Steps, st)
		}
	}
	if len(c.Steps) == 0 {
		return errors.New("no replayable steps")
	}
	path := filepath.Join(q.root, "cases", id+".yaml")
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		return errors.New("case already exists")
	}
	if err = qaWriteYAML(path, c); err != nil {
		return err
	}
	return printJSON(map[string]any{"draft": path, "steps": len(c.Steps), "review": "review selectors, expectations and parameters before removing draft"})
}

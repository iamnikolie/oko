package cmd

import (
	"bytes"
	_ "embed"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

//go:embed qa_report.html
var qaHTML string

type qaReport struct {
	Media                        map[string]qaMedia
	Images                       []qaMedia
	Portable                     bool
	Warnings                     []string
	Run                          qaRun
	Pass, Fail, Pending, Blocked int
	Duration                     string
	Events                       map[string][]qaEvent
}
type qaJUnit struct {
	XMLName  xml.Name      `xml:"testsuite"`
	Name     string        `xml:"name,attr"`
	Tests    int           `xml:"tests,attr"`
	Failures int           `xml:"failures,attr"`
	Skipped  int           `xml:"skipped,attr"`
	Cases    []qaJUnitCase `xml:"testcase"`
}
type qaJUnitCase struct {
	ID      string  `xml:"classname,attr"`
	Name    string  `xml:"name,attr"`
	Time    string  `xml:"time,attr"`
	Failure *string `xml:"failure,omitempty"`
	Skipped *string `xml:"skipped,omitempty"`
}

func qaSummary(r qaRun) qaReport {
	out := qaReport{Run: r, Events: map[string][]qaEvent{}}
	end := time.Now()
	if r.Finished != nil {
		end = *r.Finished
	}
	out.Duration = end.Sub(r.Started).Round(time.Millisecond).String()
	for _, c := range r.Cases {
		switch c.Status {
		case qaPass:
			out.Pass++
		case qaBlocked:
			out.Blocked++
		case qaFail:
			out.Fail++
		default:
			out.Pending++
		}
	}
	for _, e := range r.Events {
		out.Events[e.Case] = append(out.Events[e.Case], e)
	}
	return out
}
func qaDescribe(st qaSpec) string {
	return strings.TrimSpace(strings.Join([]string{st.Action, st.Target, st.Value, strings.Join(st.Args, " ")}, " "))
}
func qaMarkdown(v qaReport) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n%s · %s · %s\n\n%d passed · %d failed · %d blocked · %d incomplete\n\n", v.Run.Name, v.Run.ID, v.Run.Status, v.Duration, v.Pass, v.Fail, v.Blocked, v.Pending)
	fmt.Fprintf(&b, "Build %s · Environment %s · Oko %s\n\n", v.Run.Build, v.Run.Environment, v.Run.Runner)
	for _, c := range v.Run.Cases {
		fmt.Fprintf(&b, "## %s · %s · %s\n\n", c.ID, c.Title, c.Status)
		if c.Reason != "" || c.Change != "" {
			fmt.Fprintf(&b, "Outcome %s %s %s %s\n\n", c.Phase, c.Reason, strings.Join(c.BlockedBy, ", "), c.Change)
			if c.Prior != "" {
				fmt.Fprintf(&b, "First %s · Previous %s\n\n", c.First, c.Prior)
			}
		}
		for _, e := range v.Events[c.ID] {
			fmt.Fprintf(&b, "%d. **%s** %s (%s, %d ms) — %s. %s", e.Number, e.Status, e.Step.Name, e.Step.Role, e.MS, qaDescribe(e.Step), e.Actual)
			if e.After != "" {
				fmt.Fprintf(&b, " [Screenshot](%s)", e.After)
			}
			if e.Clip != "" {
				fmt.Fprintf(&b, " [Clip](%s)", e.Clip)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return []byte(b.String())
}
func qaIssue(v qaReport, c qaResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s · %s\n\nRun %s on %s, build %s\n\nPriority %s\n\n## Steps to reproduce\n\n", c.ID, c.Title, v.Run.ID, v.Run.Base, v.Run.Build, c.Priority)
	for _, e := range v.Events[c.ID] {
		fmt.Fprintf(&b, "%d. %s · %s · %s\n", e.Number, e.Step.Role, e.Step.Name, qaDescribe(e.Step))
		if e.Status != qaPass {
			expected := e.Expected
			if expected == "" {
				expected = "Command completes successfully"
			}
			fmt.Fprintf(&b, "\n## Expected\n\n%s\n\n## Actual\n\n%s\n\n## Evidence\n\nStep %d, %s\n", expected, e.Actual, e.Number, e.URL)
			for _, name := range []string{e.Before, e.After, e.Clip, e.Diff} {
				if name != "" {
					fmt.Fprintf(&b, "\n- [%s](../%s)", name, name)
				}
			}
			if e.WindowStart > 0 {
				fmt.Fprintf(&b, "\n- Observed from step %d", e.WindowStart)
			}
			for _, req := range e.Requests {
				fmt.Fprintf(&b, "\n- %s %s %d", req.Method, req.URL, req.Status)
			}
			fmt.Fprintf(&b, "\n- %d console errors\n", len(e.Errors))
			if e.Suggestion != "" {
				fmt.Fprintf(&b, "\nInspect proposed selector %s before editing the case.\n", e.Suggestion)
			}
			continue
		}
	}
	return b.String()
}

func (q *qaProject) reports() error {
	v := qaSummary(q.r)
	tpl, err := qaTemplate()
	if err != nil {
		return err
	}
	var html bytes.Buffer
	if err = tpl.Execute(&html, v); err != nil {
		return err
	}
	suite := qaJUnit{Name: q.r.Name, Tests: len(q.r.Cases), Failures: v.Fail, Skipped: v.Pending + v.Blocked}
	for _, c := range q.r.Cases {
		t := qaJUnitCase{ID: c.ID, Name: c.Title}
		var ms int64
		for _, e := range v.Events[c.ID] {
			ms += e.MS
			if e.Status != qaPass && t.Failure == nil {
				reason := fmt.Sprintf("step %d, %s: %s", e.Number, qaDescribe(e.Step), e.Actual)
				t.Failure = &reason
			}
		}
		t.Time = fmt.Sprintf("%.3f", float64(ms)/1000)
		if c.Status == qaFail {
			if t.Failure == nil {
				reason := c.Reason
				t.Failure = &reason
			}
			if !qaID.MatchString(c.ID) {
				return errors.New("invalid case ID")
			}
			path := filepath.Join(q.dir(), "bugs", c.ID+".md")
			if err = writeActions(path, []byte(qaIssue(v, c))); err != nil {
				return err
			}
		} else if c.Status != qaPass {
			reason := "No completed assertion"
			if c.Reason != "" {
				reason = c.Reason + " " + strings.Join(c.BlockedBy, ", ")
			}
			t.Skipped = &reason
			t.Failure = nil
		}
		suite.Cases = append(suite.Cases, t)
	}
	data, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return err
	}
	for name, body := range map[string][]byte{"report.html": html.Bytes(), "report.md": qaMarkdown(v), "junit.xml": append([]byte(xml.Header), data...)} {
		if err = writeActions(filepath.Join(q.dir(), name), body); err != nil {
			return err
		}
	}
	return nil
}
func qaCompare(newer, older qaRun) map[string]any {
	result := map[string]any{"run": newer.ID, "base": older.ID, "same_origin": originOf(newer.Base) == originOf(older.Base)}
	old := map[string]qaResult{}
	for _, c := range older.Cases {
		old[c.ID] = c
	}
	changes := map[string][]string{}
	for _, c := range newer.Cases {
		was, ok := old[c.ID]
		delete(old, c.ID)
		kind := "added"
		if ok {
			kind = qaChange(newer, older, c, was)
		}
		changes[kind] = append(changes[kind], c.ID)
	}
	for id := range old {
		changes["not_run"] = append(changes["not_run"], id)
	}
	slices.Sort(changes["not_run"])
	result["cases"] = changes
	return result
}

type qaCoverageRow struct {
	ID         string   `json:"id"`
	Total      int      `json:"total"`
	Passed     int      `json:"passed"`
	Failed     int      `json:"failed"`
	Untested   []string `json:"untested"`
	Uncovered  []string `json:"uncovered_requirements"`
	Unverified []string `json:"unverified_requirements"`
}

func (q *qaProject) coverage(runID string) error {
	rows, err := q.coverageRows(runID)
	if err != nil {
		return err
	}
	return printJSON(rows)
}
func (q *qaProject) coverageRows(runID string) ([]qaCoverageRow, error) {
	features, err := q.features()
	if err != nil {
		return nil, err
	}
	cases, err := q.catalog()
	if err != nil {
		return nil, err
	}
	status := map[string]string{}
	var reviewed []qaCase
	for _, c := range cases {
		if !c.Draft {
			reviewed = append(reviewed, c)
		}
	}
	ordered, err := qaDependencies(reviewed, reviewed)
	if err != nil {
		return nil, err
	}
	plan, err := q.freeze(ordered)
	if err != nil {
		return nil, err
	}
	revisions := map[string]string{}
	for _, r := range plan {
		revisions[r.ID] = r.Revision
	}
	if runID == "" {
		entries, err := os.ReadDir(filepath.Join(q.root, "runs"))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		for _, f := range entries {
			if f.IsDir() && qaID.MatchString(f.Name()) {
				runID = f.Name()
			}
		}
	}
	if runID != "" {
		r, err := q.readRun(runID)
		if err != nil {
			return nil, err
		}
		if originOf(r.Base) != originOf(q.cfg.Base) {
			return nil, errors.New("coverage origin differs from project")
		}
		if r.Finished == nil {
			return nil, errors.New("coverage requires a completed run")
		}
		for _, c := range r.Cases {
			if c.Revision != "" && c.Revision == revisions[c.ID] && r.Build == qaBuild() && r.Environment == os.Getenv("OKO_QA_ENVIRONMENT") {
				status[c.ID] = c.Status
			}
		}
	}
	rows := []qaCoverageRow{}
	for _, c := range cases {
		id := c.Feature
		if id == "" {
			id = "unmapped"
		}
		if !c.Draft && !slices.ContainsFunc(features, func(f qaFeature) bool { return f.ID == id }) {
			features = append(features, qaFeature{ID: id})
		}
	}
	for _, f := range features {
		r := qaCoverageRow{ID: f.ID, Untested: []string{}, Uncovered: []string{}, Unverified: []string{}}
		covered, missing := map[string]bool{}, map[string]bool{}
		verified := map[string]bool{}
		for _, c := range cases {
			if c.Draft || c.Feature != f.ID && !(c.Feature == "" && f.ID == "unmapped") {
				continue
			}
			r.Total++
			switch status[c.ID] {
			case qaPass:
				r.Passed++
			case qaFail:
				r.Failed++
			default:
				r.Untested = append(r.Untested, c.ID)
			}
			for _, id := range c.Requirements {
				covered[id] = true
				if status[c.ID] == qaPass {
					for _, pc := range plan {
						if pc.ID == c.ID {
							for _, role := range pc.Roles {
								verified[id+"\x00"+role] = true
							}
						}
					}
				}
				if status[c.ID] != qaPass {
					missing[id] = true
				}
			}
		}
		for _, id := range f.Requirements {
			if !covered[id] {
				r.Uncovered = append(r.Uncovered, id)
			}
			if !covered[id] || missing[id] || slices.ContainsFunc(f.Roles, func(role string) bool { return !verified[id+"\x00"+role] }) {
				r.Unverified = append(r.Unverified, id)
			}
		}
		rows = append(rows, r)
	}
	return rows, nil
}
func qaReportCommands() {
	var html, md, junit, portable bool
	report := qaCommand("report [RUN]", "Regenerate HTML, Markdown and JUnit reports", cobra.MaximumNArgs(1), false, func(q *qaProject, args []string) error {
		r, err := q.readRun(strings.Join(args, ""))
		if err != nil {
			return err
		}
		q.r = r
		if portable {
			if !qaPinned(r.ID) || r.Finished == nil {
				return errors.New("need a completed run")
			}
			if err = q.portable(); err != nil {
				return err
			}
		} else if err = q.reports(); err != nil {
			return err
		}
		file := "report.html"
		if portable {
			file = "portable.html"
		} else if md {
			file = "report.md"
		} else if junit {
			file = "junit.xml"
		}
		path := filepath.Join(q.dir(), file)
		if jsonOutput {
			return printJSON(map[string]string{"path": path})
		}
		fmt.Fprintln(stdout, path)
		return nil
	})
	report.Flags().BoolVar(&html, "html", false, "print HTML path (default)")
	report.Flags().BoolVar(&md, "markdown", false, "print Markdown path")
	report.Flags().BoolVar(&junit, "junit", false, "print JUnit path")
	report.Flags().BoolVar(&portable, "portable", false, "save a single offline HTML file up to 16 MiB")
	report.MarkFlagsMutuallyExclusive("html", "markdown", "junit", "portable")
	var format string
	var all bool
	bugs := qaCommand("bugs [RUN]", "List failure drafts or export GitLab and Fibery data", cobra.MaximumNArgs(1), false, func(q *qaProject, args []string) error {
		r, err := q.readRun(strings.Join(args, ""))
		if err != nil {
			return err
		}
		if !slices.Contains([]string{"local", "gitlab", "fibery"}, format) {
			return errors.New("expected local, gitlab or fibery")
		}
		var issues = []map[string]string{}
		repeated := q.repeated(r)
		for _, c := range r.Cases {
			if c.Status != qaFail || format == "local" && !all && !repeated[c.ID] {
				continue
			}
			title := c.ID + " " + c.Title
			body := qaIssue(qaSummary(r), c)
			issue := map[string]string{"id": c.ID, "title": title, "path": filepath.Join(q.root, "runs", r.ID, "bugs", c.ID+".md")}
			if format == "gitlab" {
				issue = map[string]string{"title": title, "description": body}
			}
			if format == "fibery" {
				issue = map[string]string{"Name": title, "Description": body}
			}
			issues = append(issues, issue)
		}
		return printJSON(issues)
	})
	bugs.Flags().BoolVar(&all, "all", false, "include all local failure drafts")
	bugs.Flags().StringVar(&format, "format", "local", "local, gitlab or fibery (no publication)")
	qaCmd.AddCommand(report, bugs,
		qaCommand("coverage [RUN]", "Show declared requirements and case coverage", cobra.MaximumNArgs(1), false, func(q *qaProject, args []string) error { return q.coverage(strings.Join(args, "")) }),
		qaCommand("compare [NEWER OLDER]", "Compare two runs by case ID", cobra.RangeArgs(0, 2), false, func(q *qaProject, args []string) error {
			if len(args) == 0 {
				args = []string{"last", "previous"}
			}
			if len(args) != 2 {
				return errors.New("provide two run IDs")
			}
			a, err := q.readRun(args[0])
			if err != nil {
				return err
			}
			b, err := q.readRun(args[1])
			if err != nil {
				return err
			}
			return printJSON(qaCompare(a, b))
		}),
	)
}

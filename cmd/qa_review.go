package cmd

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"html/template"
	"image"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type qaMedia struct {
	ID            string
	Source        template.URL
	Width, Height int
}

func qaTemplate() (*template.Template, error) {
	return template.New("report").Funcs(template.FuncMap{"describe": qaDescribe}).Parse(qaHTML)
}
func (q *qaProject) portable() error {
	const limit = 16 << 20
	r := q.r
	v := qaSummary(r)
	v.Portable = true
	v.Media = map[string]qaMedia{}
	unique := map[string]qaMedia{}
	total := 0
	for _, e := range r.Events {
		for _, name := range qaArtifacts(r, e) {
			data, err := qaEvidence(q.dir(), e, name)
			if err != nil {
				return fmt.Errorf("step %d: %w", e.Number, err)
			}
			digest := e.Digests[name]
			if previous, exists := unique[digest]; exists {
				v.Media[name] = previous
				continue
			}
			cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
			if err != nil {
				return errors.New("invalid image evidence")
			}
			total += base64.StdEncoding.EncodedLen(len(data))
			if total > limit {
				return errors.New("portable report exceeds 16 MiB, use a smaller suite or disable clips")
			}
			mime := "image/png"
			if strings.HasSuffix(name, ".gif") {
				mime = "image/gif"
			}
			item := qaMedia{ID: "img-" + digest, Width: cfg.Width, Height: cfg.Height, Source: template.URL("data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data))}
			unique[digest] = item
			v.Media[name] = item
			v.Images = append(v.Images, item)
		}
	}
	if r.Environment != os.Getenv("OKO_QA_ENVIRONMENT") || r.Build != qaBuild() {
		v.Warnings = append(v.Warnings, "Build or environment differs from the current project.")
	}
	tpl, err := qaTemplate()
	if err != nil {
		return err
	}
	var html bytes.Buffer
	if err = tpl.Execute(&html, v); err != nil {
		return err
	}
	if html.Len() > limit {
		return errors.New("portable report exceeds 16 MiB")
	}
	return writeActions(filepath.Join(q.dir(), "portable.html"), html.Bytes())
}

func (q *qaProject) repeated(r qaRun) map[string]bool {
	ids := map[string]bool{}
	if !qaPinned(r.Parent) {
		return ids
	}
	old, err := q.readRun(r.Parent)
	if err != nil || r.Build == "" || r.Build != old.Build || r.Environment == "" || r.Runner != old.Runner {
		return ids
	}
	for _, c := range r.Cases {
		if c.Reason != "expectation" || c.Phase != "test" || c.Status != qaFail || c.Failure == "" {
			continue
		}
		for _, prev := range old.Cases {
			if c.ID == prev.ID && prev.Failure == c.Failure && qaChange(r, old, c, prev) == "unchanged" {
				ids[c.ID] = true
			}
		}
	}
	return ids
}

type qaFinding struct {
	Cases      []string `json:"cases"`
	Steps      []int    `json:"steps"`
	Phase      string   `json:"phase"`
	Reason     string   `json:"reason"`
	Key        string   `json:"failure_key"`
	Likely     string   `json:"likely"`
	Confidence string   `json:"confidence"`
	Evidence   []string `json:"evidence,omitempty"`
}

func (q *qaProject) triage(r qaRun) error {
	groups := map[string]*qaFinding{}
	repeated := q.repeated(r)
	summary := qaSummary(r)
	for _, c := range r.Cases {
		for i, e := range summary.Events[c.ID] {
			if e.Status == qaPass {
				continue
			}
			key := qaFailure(e, i+1)
			g := groups[key]
			if g == nil {
				g = &qaFinding{Phase: e.Phase, Reason: qaCause(e), Key: key, Confidence: "low", Likely: "unknown"}
				switch {
				case strings.Contains(e.Actual, "observation") || g.Reason == "evidence":
					g.Likely = "runner"
				case e.Phase == "setup" || e.Step.Action == "open":
					g.Likely = "environment"
				case e.Phase == "cleanup":
					g.Likely = "test data"
				case e.Suggestion != "" || c.Change == "changed_test":
					g.Likely = "test definition"
				case g.Reason == "expectation" && repeated[c.ID] && key == c.Failure:
					g.Likely = "product"
					g.Confidence = "medium"
				}
				groups[key] = g
			}
			g.Cases = append(g.Cases, c.ID)
			g.Steps = append(g.Steps, e.Number)
			if e.After != "" {
				g.Evidence = append(g.Evidence, e.After)
			}
		}
	}
	return printJSON(map[string]any{"run": r.ID, "groups": groups, "cases": r.Cases, "reproduced": qaKeys(repeated)})
}
func qaReviewCommands() {
	var days int
	retention := qaCommand("retention", "Preview completed run folders older than the retention period", cobra.NoArgs, false, func(q *qaProject, _ []string) error {
		if days < 1 {
			return errors.New("choose at least one day")
		}
		entries, err := os.ReadDir(filepath.Join(q.root, "runs"))
		if err != nil {
			return err
		}
		var ids []string
		for _, f := range entries {
			if !f.IsDir() || !qaPinned(f.Name()) {
				continue
			}
			r, err := q.readRun(f.Name())
			if err != nil {
				return err
			}
			if r.Finished != nil && r.Finished.Before(time.Now().AddDate(0, 0, -days)) {
				ids = append(ids, r.ID)
			}
		}
		return printJSON(map[string]any{"preview": true, "days": days, "expired": ids})
	})
	retention.Flags().IntVar(&days, "days", 30, "retention period for local review")
	qaCmd.AddCommand(retention, qaCommand("triage RUN", "Group symptoms and retain separate cleanup failures", cobra.ExactArgs(1), false, func(q *qaProject, args []string) error {
		if !qaPinned(args[0]) {
			return errors.New("provide an exact run ID")
		}
		r, err := q.readRun(args[0])
		if err != nil {
			return err
		}
		return q.triage(r)
	}))
}

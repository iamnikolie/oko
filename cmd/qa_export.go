package cmd

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

//go:embed qa_playwright.js
var qaPlaywright string

func (q *qaProject) playwright(c qaCase) (string, error) {
	// Export templates, never resolved environment or fixture values.
	q.r = qaRun{Base: q.cfg.Base, Roles: q.cfg.Roles, ID: "preview"}
	if len(c.Depends) > 0 {
		return "", errors.New("use native QA for case dependencies")
	}
	params := map[string]string{}
	steps := slices.Concat(c.Setup, c.Steps, c.Cleanup)
	for i, st := range steps {
		before := i + 1
		if !slices.Contains([]string{"open", "reload", "click", "press", "fill", "type", "assert", "wait", "hover"}, st.Action) {
			return "", fmt.Errorf("step %d: use native QA for %s", before, st.Action)
		}
		if st.Destructive || st.Action == "click" && qaRisk.MatchString(st.Target+" "+st.Name) {
			return "", fmt.Errorf("step %d: destructive steps cannot be exported", before)
		}
		if st.WaitGone+st.WaitText+st.WaitURL != "" {
			return "", fmt.Errorf("step %d: inline waits need native QA replay, use explicit assertions for export", before)
		}
		if refRe.MatchString(st.Target) {
			return "", fmt.Errorf("step %d: replace transient refs before export", before)
		}
		if st.Action == "assert" && len(st.Args) > 0 {
			if !slices.Contains([]string{"text", "url", "visible", "hidden", "checked", "unchecked", "value", "count", "enabled", "disabled"}, st.Args[0]) {
				return "", fmt.Errorf("step %d: use native QA for %s", before, st.Args[0])
			}
			if len(st.Args) > 1 && st.Args[0] != "text" && st.Args[0] != "url" && refRe.MatchString(st.Args[1]) {
				return "", fmt.Errorf("step %d: replace transient refs before export", before)
			}
		}
		for _, f := range append([]string{st.Target, st.Value}, st.Args...) {
			for _, m := range qaParam.FindAllStringSubmatch(f, -1) {
				params[m[1]] = "1"
			}
		}
	}
	if _, err := q.compile(c, params, map[string]bool{}); err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(map[string]any{"id": c.ID, "timeout": timeout.Milliseconds(), "title": c.ID + " " + c.Title, "base": q.cfg.Base, "role": q.cfg.Roles[0], "steps": steps, "cleanup": len(c.Setup) + len(c.Steps)}, "", "  ")
	if err != nil {
		return "", err
	}
	risk := "/" + strings.TrimPrefix(qaRisk.String(), "(?i)") + "/i"
	return strings.NewReplacer("__SPEC__", string(raw), "__RISK__", risk, "__OPTION__", optionIndexJS).Replace(qaPlaywright), nil
}
func qaExportCommand() {
	var path, format string
	c := qaCommand("export CASE", "Export a reviewed browser case to Playwright", cobra.ExactArgs(1), false, func(q *qaProject, args []string) error {
		if format != "playwright" {
			return errors.New("expected --to playwright")
		}
		selected, err := q.selectCases(args, qaFilter{})
		if err != nil {
			return err
		}
		if len(selected) != 1 {
			return errors.New("use native QA for case dependencies")
		}
		src, err := q.playwright(selected[0])
		if err != nil {
			return err
		}
		if path != "" {
			if _, e := os.Lstat(path); !os.IsNotExist(e) {
				return errors.New("choose a new output file")
			}
		}
		return writeActions(path, []byte(src))
	})
	c.Flags().StringVar(&format, "to", "playwright", "export format")
	c.Flags().StringVarP(&path, "out", "o", "", "write a new spec file")
	qaCmd.AddCommand(c)
}

package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

var qaCmd = &cobra.Command{Use: "qa", Short: "Run browser test cases and record step evidence", Long: `Run browser tests from a .qa project or record an exploratory session.
Use qa init, qa run start, qa case start ID, qa step NAME, then ordinary
browser commands and assertions. Finish with qa case finish and qa run finish.
Use qa run --suite regression for reviewed YAML cases. See 'oko skill'.`}

func qaInit(base string, roles []string, screens bool) error {
	if err := qaBase(base); err != nil {
		return err
	}
	for _, r := range roles {
		if !qaID.MatchString(r) {
			return errors.New("invalid role name")
		}
	}
	q := qaNewProject()
	if _, err := os.Stat(q.root); !os.IsNotExist(err) {
		return fmt.Errorf("QA project path already exists: %s", q.root)
	}
	if err := os.MkdirAll(q.root, 0700); err != nil {
		return err
	}
	for _, d := range []string{"cases", "requirements", "suites", "baselines", "fixtures", "runs", "bugs"} {
		if err := os.Mkdir(filepath.Join(q.root, d), 0700); err != nil {
			return err
		}
	}
	for path, body := range map[string]string{
		".gitignore":             "/runs/\n/bugs/\n/fixtures/*.local.yaml\n",
		"product-map.yaml":       "features: []\n",
		"suites/smoke.yaml":      "tags: [smoke]\n",
		"suites/regression.yaml": "tags: ['*']\n",
		"cases/example.yaml": `id: EXAMPLE
title: Replace with a product requirement
draft: true
tags: [smoke]
steps:
  - {action: open, target: /}
  - action: assert
    args: [visible, main]
`,
	} {
		if err := os.WriteFile(filepath.Join(q.root, path), []byte(body), 0600); err != nil {
			return err
		}
	}
	if err := qaWriteYAML(filepath.Join(q.root, "config.yaml"), qaConfig{Base: base, Roles: roles, Screens: screens}); err != nil {
		return err
	}
	return printJSON(map[string]string{"project": q.root, "base_url": base})
}

type qaHandler func(*qaProject, []string) error

func qaCommand(use, short string, args cobra.PositionalArgs, resume bool, fn qaHandler) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: args, RunE: func(command *cobra.Command, args []string) error {
		q := qaNewProject()
		unlock, err := q.lock()
		if err != nil {
			return err
		}
		defer unlock()
		if resume {
			err = q.resume()
		} else {
			err = q.load()
		}
		if err != nil {
			return err
		}
		if q.r.Automated && !(command.Parent().Name() == "run" && (command.Name() == "status" || command.Name() == "finish")) {
			return errors.New("interrupted automated run, use qa run status or qa run finish")
		}
		return fn(q, args)
	}}
}
func qaFilters(cmd *cobra.Command, o *qaFilter) {
	f := cmd.PersistentFlags()
	f.StringVar(&o.From, "from-run", "", "pin source run ID for comparison or failed-only selection")
	f.BoolVar(&o.Strict, "strict", false, "require candidate metadata, complete observations and evidence")
	f.StringVar(&o.Suite, "suite", "", "suite from .qa/suites")
	f.StringVar(&o.Tag, "tag", "", "case tag or priority")
	f.BoolVar(&o.Failed, "failed", false, "only cases that failed in the last run")
	f.StringVar(&o.Changed, "changed", "", "select smoke and affected features from BASE...HEAD (mr for GitLab CI)")
}
func init() {
	rootCmd.AddCommand(qaCmd, qaAssertCmd)
	rootCmd.PersistentFlags().BoolVar(&qaAllow, "allow-destructive", false, "allow explicitly authorized destructive QA steps")
	var base string
	var roles []string
	var screens bool
	initCmd := &cobra.Command{Use: "init", Short: "Create a .qa project", Args: cobra.NoArgs, RunE: func(_ *cobra.Command, _ []string) error { return qaInit(base, roles, screens) }}
	initCmd.Flags().StringVar(&base, "base-url", "http://localhost:3000", "single test origin")
	initCmd.Flags().StringSliceVar(&roles, "roles", []string{"default"}, "isolated browser roles")
	initCmd.Flags().BoolVar(&screens, "screenshots", true, "save masked before/after screenshots")
	var opts, planOpts qaFilter
	runCmd := qaCommand("run [CASE...]", "Run selected reviewed cases, or manage an exploratory run", cobra.ArbitraryArgs, false, func(q *qaProject, args []string) error { return q.execute(args, opts) })
	qaFilters(runCmd, &opts)
	runCmd.PersistentFlags().StringVar(&opts.Name, "name", "", "run title")
	runCmd.PersistentFlags().BoolVar(&opts.Video, "video", false, "also capture short per-step GIF clips")
	runCmd.Flags().StringArrayVar(&opts.Set, "set", nil, "supply a non-sensitive case parameter name=value")
	runCmd.Flags().BoolVar(&opts.Dry, "dry-run", false, "list the selection without browser actions")
	runCmd.AddCommand(
		qaCommand("start", "Start recording commands in this project and session", cobra.NoArgs, false, func(q *qaProject, _ []string) error {
			if opts.Name == "" {
				opts.Name = "Exploratory"
			}
			if err := q.start(opts.Name, opts.Video); err != nil {
				return err
			}
			return printJSON(q.r)
		}),
		qaCommand("status", "Inspect the active run", cobra.NoArgs, true, func(q *qaProject, _ []string) error { return printJSON(q.r) }),
		qaCommand("finish", "Close isolated browsers and generate reports", cobra.NoArgs, true, func(q *qaProject, _ []string) error { return q.finish() }),
	)
	planCmd := qaCommand("plan [CASE...]", "List selected tests and preconditions", cobra.ArbitraryArgs, false, func(q *qaProject, args []string) error { planOpts.Dry = true; return q.execute(args, planOpts) })
	qaFilters(planCmd, &planOpts)
	planCmd.Flags().StringArrayVar(&planOpts.Set, "set", nil, "supply a non-sensitive case parameter name=value")
	cases := &cobra.Command{Use: "case", Short: "Manage exploratory cases and create reviewed-test drafts"}
	var from, source, title string
	start := qaCommand("start ID", "Begin a test case", cobra.ExactArgs(1), true, func(q *qaProject, args []string) error {
		if title == "" {
			title = args[0]
		}
		return q.begin(qaCase{ID: args[0], Title: title})
	})
	start.Flags().StringVar(&title, "title", "", "case title")
	save := qaCommand("save [ID]", "Save recorded steps as a draft for review", cobra.MaximumNArgs(1), false, func(q *qaProject, args []string) error {
		return q.promote(strings.Join(args, ""), from, source)
	})
	save.Flags().StringVar(&from, "from-run", "last", "source run ID, last or previous")
	save.Flags().StringVar(&source, "case", "", "case ID inside the run")
	cases.AddCommand(start, save, qaCommand("finish", "Finish the current case", cobra.NoArgs, true, func(q *qaProject, _ []string) error {
		if err := q.end(); err != nil {
			return err
		}
		return printJSON(q.r.Cases[len(q.r.Cases)-1])
	}))
	qaCmd.AddCommand(initCmd, runCmd, planCmd, cases,
		qaCommand("step NAME", "Label subsequent commands until the next step", cobra.MinimumNArgs(1), true, func(q *qaProject, args []string) error {
			if q.current() == nil {
				return errors.New("start a QA case first")
			}
			q.r.Label = strings.Join(args, " ")
			return q.save()
		}),
		qaCommand("role NAME", "Switch to an isolated role in the current case", cobra.ExactArgs(1), true, func(q *qaProject, args []string) error {
			if err := q.role(args[0]); err != nil {
				return err
			}
			return q.save()
		}),
	)
	qaReportCommands()
	qaDecisionCommands()
	qaReviewCommands()
	qaTargetCommands()
	qaExportCommand()
}

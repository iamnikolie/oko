package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-rod/rod"
	"github.com/spf13/cobra"
)

type sequenceReport struct {
	Passed       bool                 `json:"passed"`
	Steps        int                  `json:"steps"`
	FailedStep   int                  `json:"failed_step,omitempty"`
	Results      []clickOutcomeReport `json:"results"`
	Alternatives map[int]string       `json:"alternatives"`
}

func (r sequenceReport) write() error {
	jsonWritten = true
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	return enc.Encode(r)
}

func checkOrigin(p *rod.Page, origin string) error {
	info, err := p.Info()
	if err != nil {
		return err
	}
	if originOf(info.URL) != origin {
		return errors.New("left starting origin")
	}
	return nil
}

// A sequence never retries an input or changes tabs. The report covers
// attempted steps only, including a failed step even before dispatch.
func runSequence(s *session, p *rod.Page, base string, count int, step func(int, actionOptions, *clickOutcomeReport) (string, error)) error {
	deadline, _ := s.ctx.Deadline()
	report := sequenceReport{Steps: count, Alternatives: map[int]string{}}
	guard := func() error { return checkOrigin(p, originOf(base)) }
	opts := actionOptions{deadline: deadline, sequence: true, structured: true, confirm: guard}
	for i := 0; i < count; i++ {
		rep := clickOutcomeReport{Dispatch: "unsent"}
		err := guard()
		if err == nil {
			var alt string
			alt, err = step(i, opts, &rep)
			if alt != "" {
				report.Alternatives[i+1] = alt
			}
		}
		if err == nil {
			err = guard()
		}
		rep.URL, rep.Title = "", ""
		if err != nil {
			rep.Error = err.Error()
		}
		report.Results = append(report.Results, rep)
		if err != nil {
			report.FailedStep = i + 1
			if writeErr := report.write(); writeErr != nil {
				return writeErr
			}
			return fmt.Errorf("step %d: %w", i+1, err)
		}
	}
	report.Passed = true
	return report.write()
}

type batchStep struct {
	Action      string  `json:"action"`
	Target      string  `json:"target"`
	Value       *string `json:"value"`
	Submit      bool    `json:"submit"`
	WaitText    string  `json:"wait_text"`
	WaitGone    string  `json:"wait_gone"`
	WaitURL     string  `json:"wait_url"`
	Text        string  `json:"text"`
	URL         string  `json:"url"`
	Gone        string  `json:"gone"`
	Max         *int    `json:"max"`
	Offset      int     `json:"offset"`
	Viewport    bool    `json:"viewport"`
	Within      string  `json:"in"`
	IncludeText bool    `json:"include_text"`
	request     actionRequest
	expect      clickExpectationSpec
}

var batchFields = map[string]string{
	"fill":  "target value wait_text wait_gone wait_url",
	"click": "target wait_text wait_gone wait_url",
	"type":  "target value submit wait_text wait_gone wait_url",
	"press": "value wait_text wait_gone wait_url",
	"wait":  "target text gone url",
	"snap":  "max offset viewport in include_text",
}

func (b *batchStep) prepare(raw json.RawMessage) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errors.New("expected a step object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		key := token.(string)
		if _, ok := fields[key]; ok {
			return fmt.Errorf("duplicate field %q", key)
		}
		var value json.RawMessage
		if err = dec.Decode(&value); err != nil {
			return err
		}
		fields[key] = value
	}
	if err := json.Unmarshal(raw, b); err != nil {
		return err
	}
	allowed, ok := batchFields[b.Action]
	if !ok {
		return fmt.Errorf("unsupported action %q", b.Action)
	}
	for k, v := range fields {
		if (k != "action" && !slices.Contains(strings.Fields(allowed), k)) || string(v) == "null" {
			return fmt.Errorf("invalid field %q for %s", k, b.Action)
		}
	}
	if _, present := fields["target"]; present && strings.TrimSpace(b.Target) == "" {
		return errors.New("empty target")
	}
	if (b.Action == "click" || b.Action == "fill") && b.Target == "" {
		return errors.New("target required")
	}
	if (b.Action == "fill" || b.Action == "press" || b.Action == "type") && b.Value == nil {
		return errors.New("value required")
	}
	if b.Action == "wait" && b.Target == "" && b.Text == "" && b.Gone == "" && b.URL == "" {
		return errors.New("wait requires a condition")
	}
	if b.Offset < 0 || b.Max != nil && *b.Max < 0 {
		return errors.New("max and offset must be non-negative")
	}
	exp, err := resolveClickExpectation(b.WaitText, b.WaitGone, b.WaitURL)
	if err != nil {
		return err
	}
	if b.Action == "type" && !b.Submit && exp.kind != "" {
		return errors.New("type with a wait requires submit")
	}
	b.expect = exp
	a := actionRequest{name: b.Action, target: b.Target, submit: b.Submit}
	if b.Value != nil {
		a.text = *b.Value
	}
	if b.Action == "press" {
		combos, err := parseCombos([]string{a.text})
		if err != nil {
			return err
		}
		c := combos[0]
		a.perform = func(s *session, p *rod.Page) (string, error) { return "pressed", s.pressKeys(p, nil, c.mods, c.keys) }
	}
	b.request = a
	return nil
}

func readBatch(r io.Reader) ([]batchStep, error) {
	raw, err := io.ReadAll(io.LimitReader(r, actionSizeLimit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > actionSizeLimit || !utf8.Valid(raw) {
		return nil, errors.New("batch must be valid UTF-8 within 8 MiB")
	}
	var items []json.RawMessage
	if err = json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if len(items) < 1 || len(items) > 1000 {
		return nil, errors.New("need 1–1000 batch steps")
	}
	steps := make([]batchStep, len(items))
	for i, item := range items {
		if err = steps[i].prepare(item); err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}
	}
	return steps, nil
}

func (b batchStep) execute(s *session, p *rod.Page, opts actionOptions, rep *clickOutcomeReport) error {
	rep.Action = b.Action
	switch b.Action {
	case "snap":
		rep.Dispatch = ""
		limit := 400
		if b.Max != nil {
			limit = *b.Max
		}
		var err error
		rep.Snapshot, err = collectSnapshot(p, snapOpts{max: limit, offset: b.Offset, text: b.IncludeText, viewport: b.Viewport, within: b.Within})
		return err
	case "wait":
		rep.Dispatch = ""
		var targets []string
		if b.Target != "" {
			targets = []string{b.Target}
		}
		detail := "condition not met"
		for time.Now().Before(opts.deadline) {
			var ok bool
			ok, detail = waitCheck(p, targets, b.Text, b.URL, b.Gone)
			if ok {
				return nil
			}
			time.Sleep(min(100*time.Millisecond, time.Until(opts.deadline)))
		}
		return fmt.Errorf("wait timed out: %s", detail)
	default:
		opts.expect = b.expect
		return executeAction(s, p, b.request, opts, rep)
	}
}

func batch(args []string) error {
	r := os.Stdin
	if len(args) > 0 && args[0] != "-" {
		f, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer f.Close()
		r = f
	}
	steps, err := readBatch(r)
	if err != nil {
		return err
	}
	return run(func(s *session) error {
		if s.prof.State.Extension {
			return errExtUnsupported("batch")
		}
		s.writes = true
		p, err := s.page()
		if err != nil {
			return err
		}
		info, err := p.Info()
		if err != nil {
			return err
		}
		for i, b := range steps {
			for _, target := range []string{b.Target, b.Gone, b.WaitGone, b.Within} {
				if err := validateSelector(p, target); err != nil {
					return fmt.Errorf("step %d: %w", i+1, err)
				}
			}
		}
		return runSequence(s, p, info.URL, len(steps), func(i int, opts actionOptions, rep *clickOutcomeReport) (string, error) {
			return "", steps[i].execute(s, p, opts, rep)
		})
	})
}

func init() {
	rootCmd.AddCommand(&cobra.Command{
		Use:   "batch [FILE|-]",
		Short: "Run a JSON array of actions on one tab, reading stdin by default",
		Long: `Run click, fill, type, press, wait and snap steps in dedicated Chrome.
The entire sequence shares one timeout. An error stops subsequent steps.
Inspect failed_step and results before retrying. Earlier effects remain.
Run 'oko skill' for the input fields and output format.`,
		Example: `  oko batch steps.json --timeout 30s
  echo '[{"action":"wait","target":"#order"},{"action":"snap","max":10}]' | oko batch -`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			jsonOutput = true
			return batch(args)
		},
	})
}

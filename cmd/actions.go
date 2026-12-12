package cmd

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/spf13/cobra"
)

//go:embed actions.js
var actionsJS string

var recActions bool
var recExpect string
var paramName = regexp.MustCompile("^[A-Za-z0-9_]{1,64}$")

type actionStep struct {
	Action    string   `json:"action"`
	Selectors []string `json:"selectors"`
	Tag       string   `json:"tag"`
	Label     string   `json:"label,omitempty"`
	Param     string   `json:"param,omitempty"`
	Path      string   `json:"path"`
	Expect    string   `json:"expect,omitempty"`
}
type actionFlow struct {
	Version int          `json:"version"`
	URL     string       `json:"url"`
	Steps   []actionStep `json:"steps"`
}

func (flow *actionFlow) add(st actionStep) {
	if st.Param != "" && len(flow.Steps) > 0 {
		last := flow.Steps[len(flow.Steps)-1]
		if last.Action == st.Action && last.Path == st.Path && last.Selectors[0] == st.Selectors[0] {
			return
		}
		base := st.Param
		for i := 2; ; i++ {
			used := false
			for _, old := range flow.Steps {
				if old.Param == st.Param {
					used = true
					break
				}
			}
			if !used {
				break
			}
			st.Param = fmt.Sprintf("%s_%d", base, i)
		}
	}
	flow.Steps = append(flow.Steps, st)
}
func actionURL(raw string) (*url.URL, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("actions require an HTTP(S) page")
	}
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u, nil
}
func (flow actionFlow) validate() error {
	u, e := actionURL(flow.URL)
	if e != nil {
		return e
	}
	if u.String() != flow.URL {
		return errors.New("recorded URL cannot include query or fragment")
	}
	names := map[string]bool{}
	if flow.Version != 1 || len(flow.Steps) == 0 || len(flow.Steps) > 1000 {
		return errors.New("need 1–1000 steps in a version 1 recording")
	}
	for i, x := range flow.Steps {
		for _, selector := range x.Selectors {
			if strings.TrimSpace(selector) == "" || len(selector) > 4096 {
				return fmt.Errorf("invalid selector at step %d", i+1)
			}
		}
		if len(x.Selectors) > 12 || len(x.Label) > 1000 || len(x.Path) > 8192 || len(x.Expect) > 8192 || len(x.Tag) > 128 || len(x.Selectors) == 0 || x.Selectors[0] == "" || x.Tag == "" || !strings.HasPrefix(x.Path, "/") {
			return fmt.Errorf("invalid target at step %d", i+1)
		}
		switch x.Action {
		case "click", "check", "uncheck":
			if x.Param != "" {
				return errors.New("unexpected parameter")
			}
		case "fill", "select":
			if !paramName.MatchString(x.Param) || names[x.Param] {
				return errors.New("invalid or duplicate parameter name")
			}
			names[x.Param] = true
		default:
			return fmt.Errorf("unsupported action %q", x.Action)
		}
	}
	return nil
}
func captureActions(s *session, p *rod.Page, dir string) error {
	info, err := p.Info()
	if err != nil {
		return err
	}
	u, err := actionURL(info.URL)
	if err != nil {
		return err
	}
	flow := actionFlow{Version: 1, URL: u.String()}
	origin, _ := json.Marshal(u.Scheme + "://" + u.Host)
	world := "oko-actions-" + nonce()
	events := s.b.Event()
	if err = (proto.RuntimeEnable{}).Call(p); err != nil {
		return err
	}
	binding := proto.RuntimeAddBinding{Name: "__okoAction", ExecutionContextName: world}
	if err = binding.Call(p); err != nil {
		return err
	}
	script := proto.PageAddScriptToEvaluateOnNewDocument{Source: strings.Replace(actionsJS, "__ORIGIN__", string(origin), 1), WorldName: world, RunImmediately: true}
	installed, err := script.Call(p)
	if err != nil {
		return err
	}
	defer func() {
		_ = proto.PageRemoveScriptToEvaluateOnNewDocument{Identifier: installed.Identifier}.Call(p)
		if ctx, e := (proto.PageCreateIsolatedWorld{FrameID: proto.PageFrameID(p.TargetID), WorldName: world}).Call(p); e == nil {
			_, _ = proto.RuntimeEvaluate{ContextID: ctx.ExecutionContextID, Expression: "self.__okoActionsStop?.()"}.Call(p)
		}
		_ = proto.RuntimeRemoveBinding{Name: "__okoAction"}.Call(p)
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sig)
	if err = os.WriteFile(filepath.Join(dir, "actions-mode"), []byte(world), 0600); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(dir, "ready"), nil, 0600); err != nil {
		return err
	}
	until := time.NewTimer(30 * time.Minute)
	defer until.Stop()
	for {
		select {
		case <-sig:
			return saveActions(filepath.Join(dir, "actions.json"), flow)
		case <-until.C:
			return errors.New("recording timed out, incomplete checkpoint retained")
		case msg, ok := <-events:
			if !ok {
				return errors.New("browser closed during capture")
			}
			if msg.SessionID != p.SessionID || msg.Method != "Runtime.bindingCalled" {
				continue
			}
			var e proto.RuntimeBindingCalled
			if !msg.Load(&e) || e.Name != "__okoAction" {
				continue
			}
			var st actionStep
			if json.Unmarshal([]byte(e.Payload), &st) == nil && len(st.Selectors) > 0 {
				before := len(flow.Steps)
				flow.add(st)
				if len(flow.Steps) != before && len(flow.Steps) <= 1000 {
					if err = flow.validate(); err != nil {
						return err
					}
					if err = saveActions(filepath.Join(dir, "actions.partial"), flow); err != nil {
						return err
					}
				}
				if len(flow.Steps) > 1000 {
					return errors.New("too many actions")
				}
			}
		}
	}
}
func saveActions(path string, flow actionFlow) error {
	b, err := json.MarshalIndent(flow, "", "  ")
	if err != nil {
		return err
	}
	if len(b) >= actionSizeLimit {
		return errors.New("action recording exceeds 8 MiB")
	}
	return writeActions(path, append(b, '\n'))
}

//go:embed action_resolve.js
var resolveActionJS string

// Check the exact element handle again after waiting for visibility or enablement.
func confirmTarget(el *rod.Element, st actionStep, css string, base string) error {
	check, err := el.Eval("function(st,css,base){const match=("+resolveActionJS+")(st);return location.origin===new URL(base).origin&&location.pathname===st.path&&match?.css===css&&document.querySelector(css)===this&&this.isConnected}", st, css, base)
	if err != nil || !check.Value.Bool() {
		return errors.New("target changed before dispatch")
	}
	return nil
}

type actionMatch struct {
	CSS   string
	Index int
}

func waitTarget(p *rod.Page, st actionStep, base string, until time.Time) (actionMatch, error) {
	var match actionMatch
	for {
		info, e := p.Info()
		if e != nil {
			return match, e
		}
		if originOf(info.URL) != originOf(base) {
			return match, errors.New("left recorded origin")
		}
		u, e := actionURL(info.URL)
		if e != nil {
			return match, e
		}
		if u.EscapedPath() == st.Path {
			b, e := evalJSON(p, resolveActionJS, st)
			if e != nil && !contextGone(e) {
				return match, e
			}
			if e == nil {
				if e = json.Unmarshal(b, &match); e != nil {
					return match, e
				}
				if match.CSS != "" {
					return match, nil
				}
			}
		}
		if time.Now().After(until) {
			return match, fmt.Errorf("path or unique target missing at %s", st.Path)
		}
		select {
		case <-p.GetContext().Done():
			return match, p.GetContext().Err()
		case <-time.After(80 * time.Millisecond):
		}
	}
}
func replayAction(s *session, p *rod.Page, st actionStep, params map[string]string, base string, heal bool, opts actionOptions, rep *clickOutcomeReport) (string, error) {
	rep.Action = st.Action
	match, err := waitTarget(p, st, base, opts.deadline)
	if err != nil {
		return "", err
	}
	if match.Index < 0 && !heal {
		return "", fmt.Errorf("selector changed, suggested %s (inspect before --heal)", match.CSS)
	}
	el, err := p.Sleeper(rod.NotFoundSleeper).Element(match.CSS)
	if err != nil {
		return "", err
	}
	if err = el.WaitVisible(); err != nil {
		return "", err
	}
	opts.element = el
	opts.confirm = func() error { return confirmTarget(el, st, match.CSS, base) }
	if st.Expect != "" {
		opts.expect = clickExpectationSpec{kind: "text", value: st.Expect}
	}
	a := actionRequest{name: "click", target: match.CSS}
	if st.Action != "click" {
		a.name = "fill"
		a.text = params[st.Param]
		switch st.Action {
		case "check":
			a.text = "true"
		case "uncheck":
			a.text = "false"
		}
	}
	err = executeAction(s, p, a, opts, rep)
	rep.Action = st.Action
	if match.Index != 0 {
		return match.CSS, err
	}
	return "", err
}

func replayFlow(flow actionFlow, params map[string]string, heal, here bool) error {
	expected := 0
	for _, step := range flow.Steps {
		if step.Param != "" {
			expected++
			if _, ok := params[step.Param]; !ok {
				return fmt.Errorf("missing --set %s=VALUE", step.Param)
			}
		}
	}
	if expected != len(params) {
		return errors.New("unknown replay parameter")
	}
	return run(func(s *session) error {
		if s.prof.State.Extension {
			return errExtUnsupported("replay")
		}
		s.writes = true
		p, e := s.page()
		if e != nil {
			return e
		}
		info, e := p.Info()
		if e != nil {
			return e
		}
		if originOf(info.URL) != originOf(flow.URL) {
			return fmt.Errorf("open the recorded site in this tab first")
		}
		if here {
			if info.URL != flow.URL {
				return errors.New("--here needs the exact starting URL")
			}
		} else {
			if e = p.Navigate(flow.URL); e != nil {
				return e
			}
			settle(p)
		}
		return runSequence(s, p, flow.URL, len(flow.Steps), func(i int, opts actionOptions, rep *clickOutcomeReport) (string, error) {
			return replayAction(s, p, flow.Steps[i], params, flow.URL, heal, opts, rep)
		})
	})
}
func exportActions(flow actionFlow, format string) (string, error) {
	var b strings.Builder
	switch format {
	case "skill":
		b.WriteString("---\nname: replay-actions\ndescription: Repeat a reviewed browser flow with oko.\n---\n\nReview actions.json and confirm the intended site and effects. Open the starting page in dedicated Chrome. Put actions.json next to this file. Supply each parameter below via --set. Do not feed passwords or secrets.\n\n    oko replay actions.json")
		for _, st := range flow.Steps {
			if st.Param != "" {
				fmt.Fprintf(&b, " --set %s=VALUE", st.Param)
			}
		}
		b.WriteString("\n\nStop on a mismatch. Inspect any proposed selector before enabling --heal.\n")
	case "playwright":
		data, _ := json.MarshalIndent(flow, "", "  ")
		fmt.Fprintf(&b, "import { test, expect } from '@playwright/test';\nconst flow = %s;\n", data)
		b.WriteString(`test('recorded browser actions', async ({page})=>{
  const resolve = ` + resolveActionJS + `;
  const watchText = ` + clickTextWatchJS + `;
  const seenText = ` + clickTextSeenJS + `;
  const stopWatching = ` + clickTextUnwatchJS + `;
  for (const st of flow.steps) if (st.param && process.env['OKO_'+st.param] === undefined)
    throw Error('Provide OKO_'+st.param);
  await page.goto(flow.url);
  for (const st of flow.steps) {
    await expect.poll(()=>new URL(page.url()).origin+new URL(page.url()).pathname).toBe(new URL(flow.url).origin+st.path);
    await expect.poll(async()=>!!await page.evaluate(resolve,st)).toBe(true);
    const match=await page.evaluate(resolve,st);
    if(!match || match.index<0) throw Error('Inspect changed selector');
    const el=page.locator('css='+match.css);
    await expect(el).toBeVisible();
    expect(new URL(page.url()).origin+new URL(page.url()).pathname).toBe(new URL(flow.url).origin+st.path);
    if(st.expect) await page.evaluate(watchText, st.expect);
    if(st.action==='click') await el.click();
    else if(st.action==='fill') await el.fill(process.env['OKO_'+st.param]);
    else if(st.action==='select') await el.selectOption(process.env['OKO_'+st.param]);
    else if(st.action==='check') await el.check();
    else await el.uncheck();
    if(st.action==='fill') await expect(el).toHaveValue(process.env['OKO_'+st.param]);
    if(st.action==='select') await expect.poll(()=>el.evaluate((node,value)=>
      node.value===value || node.selectedOptions[0]?.label===value,process.env['OKO_'+st.param])).toBe(true);
    if(st.action==='check'||st.action==='uncheck')await expect(el).toBeChecked({checked:st.action==='check'});
    if(st.expect) {
      await page.waitForFunction(seenText, st.expect);
      await page.evaluate(stopWatching);
    }
    expect(new URL(page.url()).origin).toBe(new URL(flow.url).origin);
  }
});
`)
	default:
		return "", errors.New("use --to skill or playwright")
	}
	return b.String(), nil
}
func init() {
	var values []string
	var heal, here bool
	var format, out string
	replay := &cobra.Command{Use: "replay FILE", Short: "Replay a reviewed action recording on the current site", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		jsonOutput = true
		flow, err := readActions(args[0])
		if err != nil {
			return err
		}
		params := map[string]string{}
		for _, pair := range values {
			k, v, ok := strings.Cut(pair, "=")
			if !ok || !paramName.MatchString(k) {
				return errors.New("expected --set name=value")
			}
			if _, exists := params[k]; exists {
				return errors.New("duplicate --set parameter")
			}
			params[k] = v
		}
		return replayFlow(flow, params, heal, here)
	}}
	replay.Flags().StringArrayVar(&values, "set", nil, "supply a recorded field by name=value")
	replay.Flags().BoolVar(&here, "here", false, "start on the current page if its URL matches exactly")
	replay.Flags().BoolVar(&heal, "heal", false, "allow a unique label and tag match when recorded locators fail")
	export := &cobra.Command{Use: "export FILE", Short: "Generate a Playwright test or skill from actions", Args: cobra.ExactArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		flow, e := readActions(args[0])
		if e != nil {
			return e
		}
		result, e := exportActions(flow, format)
		if e != nil {
			return e
		}
		if out != "" {
			a, _ := filepath.Abs(args[0])
			b, _ := filepath.Abs(out)
			if a == b {
				return errors.New("export output must differ from its source")
			}
		}
		return writeActions(out, []byte(result))
	}}
	export.Flags().StringVar(&format, "to", "playwright", "playwright or skill")
	export.Flags().StringVarP(&out, "out", "o", "", "write generated source to a file")
	rootCmd.AddCommand(replay, export)
}

// Native date and select setters dispatch synthetic DOM events. Pass only
// the exact DOM node to the isolated recorder, never the entered value.
func (s *session) recordNativeEdit(p *rod.Page, el *rod.Element) error {
	if active, _ := s.recordingOf(p); !active {
		return nil
	}
	if _, child := targetFrames[el]; child {
		return nil
	}
	world, err := os.ReadFile(filepath.Join(recordDir(s.prof, p.TargetID), "actions-mode"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	node, err := backendNode(el)
	if err != nil {
		return err
	}
	ctx, err := (proto.PageCreateIsolatedWorld{FrameID: proto.PageFrameID(p.TargetID), WorldName: string(world)}).Call(p)
	if err != nil {
		return err
	}
	obj, err := (proto.DOMResolveNode{BackendNodeID: node, ExecutionContextID: ctx.ExecutionContextID}).Call(p)
	if err != nil {
		return err
	}
	res, err := (proto.RuntimeCallFunctionOn{ObjectID: obj.Object.ObjectID, FunctionDeclaration: "function(){ if(this.ownerDocument===document) self.__okoRecordEdit?.(this) }"}).Call(p)
	if err != nil {
		return err
	}
	if res.ExceptionDetails != nil {
		return errors.New("native edit could not be recorded")
	}
	return nil
}

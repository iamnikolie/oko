package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

var qaChecks = map[string]int{
	"cell": 5, "money": 5, "exact-text": 2, "blur-value": 2, "ready": 1, "focus-within": 1,
	"case-no-console-errors": 0, "no-5xx": 0, "no-network-errors": 0, "clean-trace": 0, "request-count": 3, "all-responses": 3,
	"visible": 1, "hidden": 1, "enabled": 1, "disabled": 1, "checked": 1, "unchecked": 1,
	"text": 1, "url": 1, "value": 2, "count": 2, "response": 3, "no-console-errors": 0,
	"no-layout-issues": 0, "accessible-names": 0, "load-under": 1, "visual": 2,
}

func qaValidateAssert(a []string) error {
	if len(a) == 0 {
		return errors.New("missing assertion")
	}
	n, ok := qaChecks[a[0]]
	if !ok || len(a) != n+1 {
		return fmt.Errorf("invalid assertion or argument count for %q", a[0])
	}
	if n > 0 && strings.TrimSpace(a[1]) == "" {
		return errors.New("empty assertion target")
	}
	switch a[0] {
	case "count", "load-under", "response", "request-count", "all-responses":
		v, err := strconv.Atoi(a[n])
		if err != nil || v < 0 {
			return errors.New("expected a nonnegative integer")
		}
		if n == 3 && (!strings.HasPrefix(a[2], "/") || strings.ContainsAny(a[2], "?#")) {
			return errors.New("use an exact request path")
		}
		if (a[0] == "all-responses" || a[0] == "response") && (v < 100 || v > 599 || !strings.HasPrefix(a[2], "/")) {
			return errors.New("use response METHOD /path STATUS")
		}
	case "money":
		if !qaParam.MatchString(a[2]) {
			_, err := qaAmount(a[2], a[3], a[4], a[5])
			return err
		}
	case "visual":
		if !qaID.MatchString(a[1]) {
			return errors.New("invalid visual baseline ID")
		}
		if _, err := qaPercent(a[2]); err != nil {
			return err
		}
	}
	return nil
}
func qaPercent(raw string) (float64, error) {
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || !(v >= 0 && v <= 100) {
		return 0, errors.New("expected 0–100 percent")
	}
	return v, nil
}

func (q *qaProject) previousAction() *qaEvent {
	if q == nil || q.current() == nil {
		return nil
	}
	for i := len(q.r.Events) - 1; i >= 0; i-- {
		e := &q.r.Events[i]
		if e.Case != q.current().ID {
			break
		}
		if e.Step.Role != q.r.Role {
			continue
		}
		switch e.Step.Action {
		case "open", "reload", "click", "press", "type", "fill", "hover", "scroll":
			return e
		}
	}
	return nil
}

func qaCheck(p *rod.Page, a []string, q *qaProject) (bool, string, error) {
	kind := a[0]
	if qaWindow(kind) {
		return q.window(p, a)
	}
	switch kind {
	case "cell", "money", "exact-text", "blur-value", "ready", "focus-within":
		return qaValueCheck(p, a)
	case "response", "no-console-errors":
		e := q.previousAction()
		if e == nil || e.Status != qaPass {
			return false, "", errors.New("requires a successful traced action in the current QA case and role")
		}
		if kind == "no-console-errors" {
			return len(e.Errors) == 0, fmt.Sprintf("%d console errors", len(e.Errors)), nil
		}
		actual := "no matching response"
		for _, r := range e.Requests {
			u, err := url.Parse(r.URL)
			if err != nil || originOf(r.URL) != originOf(q.r.Base) || !strings.EqualFold(r.Method, a[1]) || u.EscapedPath() != a[2] {
				continue
			}
			actual = fmt.Sprintf("%s %s %d", r.Method, a[2], r.Status)
			if strconv.Itoa(r.Status) == a[3] {
				return true, actual, nil
			}
		}
		return false, actual, nil
	case "url":
		info, err := p.Info()
		if err != nil {
			return false, "", err
		}
		return strings.Contains(info.URL, a[1]), qaSafeURL(info.URL), nil
	case "text":
		res, err := p.Eval(`t=>!!document.body && document.body.innerText.includes(t)`, a[1])
		if err != nil {
			return false, "", err
		}
		if res.Value.Bool() {
			return true, "text present", nil
		}
		return false, "text missing", nil
	case "count":
		r, err := p.Eval(`s=>document.querySelectorAll(s).length`, a[1])
		if err != nil {
			return false, "", err
		}
		n, _ := strconv.Atoi(a[2])
		return r.Value.Int() == n, strconv.Itoa(r.Value.Int()), nil
	case "no-layout-issues":
		data, err := evalJSON(p, chrome.CheckJS)
		if err != nil {
			return false, "", err
		}
		var report checkResult
		if err = json.Unmarshal(data, &report); err != nil {
			return false, "", err
		}
		n := report.issueCount()
		return n == 0, fmt.Sprintf("%d layout issues", n), nil
	case "accessible-names":
		r, err := p.Eval(`()=>[...document.querySelectorAll('button,a[href],input:not([type=hidden]),select,textarea,[role=button]')].filter(el=>{
    if(!el.getClientRects().length || el.closest('[aria-hidden=true]'))return false;
    const refs=(el.getAttribute('aria-labelledby')||'').split(/\s+/).map(id=>document.getElementById(id)?.textContent).join(' ');
    return ![el.innerText,el.title,el.getAttribute('aria-label'),refs,el.alt,el.querySelector('img')?.alt, ...Array.from(el.labels||[],l=>l.innerText),/^(submit|reset|button)$/.test(el.type)?el.value:''].some(s=>s?.trim());
  }).length`)
		if err != nil {
			return false, "", err
		}
		return r.Value.Int() == 0, fmt.Sprintf("%d controls without an apparent name", r.Value.Int()), nil
	case "load-under":
		r, err := p.Eval(`()=>Math.ceil(performance.getEntriesByType('navigation')[0]?.loadEventEnd||0)`)
		if err != nil {
			return false, "", err
		}
		n, _ := strconv.Atoi(a[1])
		ms := r.Value.Int()
		return ms > 0 && ms < n, fmt.Sprintf("%d ms", ms), nil
	case "visual":
		if q == nil {
			return false, "", errors.New("visual assertion requires an active QA case")
		}
		png, err := q.png(p)
		if err != nil {
			return false, "", err
		}
		limit, _ := qaPercent(a[2])
		cmp, diff, err := compareShotPNG(filepath.Join(q.root, "baselines", a[1]+".png"), png, 8)
		if err != nil {
			return false, "", err
		}
		if len(diff) > 0 && qaActive != nil {
			qaActive.e.Diff = qaActive.store("diff.png", diff)
			if qaActive.e.Diff == "" {
				return false, "", errors.New("missing diff evidence")
			}
		}
		return !cmp.Resized && cmp.Percent <= limit, fmt.Sprintf("%.4f%% changed, resized=%t", cmp.Percent, cmp.Resized), nil
	}
	el, err := element(p, a[1])
	if isTargetGone(err) {
		return kind == "hidden", "absent", nil
	}
	if err != nil {
		return false, "", err
	}
	switch kind {
	case "visible", "hidden":
		v, err := el.Visible()
		return v == (kind == "visible"), fmt.Sprintf("visible=%t", v), err
	case "value":
		r, err := el.Eval(`function(v){return (this.isContentEditable?this.innerText:this.value)===v}`, a[2])
		if err != nil {
			return false, "", err
		}
		return r.Value.Bool(), fmt.Sprintf("value matches=%t", r.Value.Bool()), nil
	default:
		r, err := el.Eval(`function(check){
   if(check){
    if(this.matches('input[type=checkbox],input[type=radio]'))return this.indeterminate?'mixed':String(this.checked);
    return this.getAttribute('aria-checked')||'unsupported';
   }
   return String(this.matches(':disabled') || !!this.closest('[aria-disabled=true],[inert]'));
  }`, kind == "checked" || kind == "unchecked")
		if err != nil {
			return false, "", err
		}
		state := r.Value.Str()
		if kind == "checked" || kind == "unchecked" {
			return state == strconv.FormatBool(kind == "checked"), "checked=" + state, nil
		}
		return state == strconv.FormatBool(kind == "disabled"), "disabled=" + state, nil
	}
}

func qaAssert(p *rod.Page, a []string, q *qaProject) (string, error) {
	if err := qaValidateAssert(a); err != nil {
		return "", err
	}
	end, ok := p.GetContext().Deadline()
	if !ok {
		end = time.Now().Add(timeout)
	}
	for {
		pass, actual, err := qaCheck(p, a, q)
		if err != nil {
			return actual, err
		}
		if pass {
			return actual, nil
		}
		if qaWindow(a[0]) {
			return actual, errors.New("assertion failed")
		}
		switch a[0] {
		case "response", "no-console-errors", "visual", "load-under", "no-layout-issues", "accessible-names":
			return actual, errors.New("assertion failed")
		}
		if time.Until(end) < 100*time.Millisecond || q != nil && time.Until(end) < 450*time.Millisecond {
			return actual, errors.New("assertion failed")
		}
		time.Sleep(80 * time.Millisecond)
	}
}

var qaAssertCmd = &cobra.Command{
	Use: "assert CHECK [ARGS...]", Short: "Check a browser condition and return nonzero on mismatch", Args: cobra.MinimumNArgs(1),
	Long: `Check visible, hidden, enabled, disabled, checked or unchecked TARGET,
text STRING, url SUBSTRING, value TARGET VALUE, count CSS N, no-layout-issues,
accessible-names or load-under MS. In a QA case also use response METHOD /path
STATUS, no-console-errors and visual BASELINE MAX_CHANGED_PERCENT.
Use exact-text CSS TEXT, blur-value CSS VALUE, ready CSS, focus-within CSS,
cell TABLE KEY_HEADER KEY COLUMN EXPECTED, money CSS EXPECTED LOCALE PRECISION ROUNDING.
Reviewed runs also support clean-trace, case-no-console-errors, no-5xx,
no-network-errors, request-count METHOD /path COUNT, all-responses METHOD /path STATUS.`,
	RunE: func(_ *cobra.Command, args []string) error {
		if err := qaValidateAssert(args); err != nil {
			return err
		}
		return run(func(s *session) error {
			p, err := s.page()
			if err != nil {
				return err
			}
			var q *qaProject
			if qaActive != nil {
				q = qaActive.q
			}
			actual, err := qaAssert(p, args, q)
			if qaActive != nil {
				qaActive.e.Actual = actual
			}
			if jsonOutput {
				if e := printJSON(map[string]any{"passed": err == nil, "check": args[0], "actual": actual}); e != nil {
					return e
				}
			} else if actual != "" {
				fmt.Fprintln(stdout, actual)
			}
			return err
		})
	},
}

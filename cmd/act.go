package cmd

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/proto"
	"github.com/spf13/cobra"
)

var (
	actSnap bool
	noDiff  bool
)

const maxDiffLines = 25

func itemLines(items []snapItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, renderItem(it))
	}
	return out
}

func countEls(items []snapItem) int {
	n := 0
	for _, it := range items {
		if it.Kind == "el" {
			n++
		}
	}
	return n
}

const describeJS = `function () {
  const t = this.tagName ? this.tagName.toLowerCase() : 'node';
  const id = this.id ? '#' + this.id : '';
  const txt = (this.innerText || this.value || this.getAttribute && (this.getAttribute('aria-label') || this.getAttribute('placeholder')) || '')
    .replace(/\s+/g, ' ').trim();
  return t + id + (txt ? ' "' + (txt.length > 50 ? txt.slice(0, 49) + '…' : txt) + '"' : '');
}`

func describe(el *rod.Element) string {
	res, err := el.Eval(describeJS)
	if err != nil {
		return "element"
	}
	return res.Value.Str()
}

// act uses the same outcome renderer as clicks and keyboard submissions.
func act(name string, fn func(*session, *rod.Page) (string, error)) error {
	return runAction(actionRequest{name: name, perform: fn})
}

// scrollIntoView scrolls the element into view without waiting for an
// animation frame. rod's ScrollIntoView (and Click/Hover/Focus, which call it)
// first waits for requestAnimationFrame, which never fires in a hidden tab:
// a background tab of headless Chrome, a minimized window.
func scrollIntoView(el *rod.Element) {
	_ = proto.DOMScrollIntoViewIfNeeded{ObjectID: el.Object.ObjectID}.Call(el)
}

// interactable scrolls the element into view and waits (bounded) until a
// click would land on it; it returns the point to click.
func interactable(el *rod.Element) (*proto.Point, error) {
	return interactableUntil(el, time.Now().Add(timeout))
}

// interactableUntil is interactable bounded by deadline as well as its own
// three seconds.
func interactableUntil(el *rod.Element, deadline time.Time) (*proto.Point, error) {
	if capEnd := time.Now().Add(3 * time.Second); capEnd.Before(deadline) {
		deadline = capEnd
	}
	for {
		scrollIntoView(el)
		pt, err := el.Interactable()
		if err == nil {
			return pt, nil
		}
		if !time.Now().Before(deadline) {
			var cov *rod.CoveredError
			if errors.As(err, &cov) {
				return nil, fmt.Errorf("element is covered by %s (close the overlay, or use --js to click through)", describe(cov.Element))
			}
			return nil, fmt.Errorf("element is not clickable: %v (use --js to click through)", err)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

var (
	clickAt_    string
	clickJS     bool
	clickDouble bool
	clickRight  bool
)

var clickCmd = &cobra.Command{
	Use:   "click <target>",
	Short: "Click an element (ref, text=…, or CSS selector); optional --trace and --wait-*",
	Long: "Clicks an element once and reports signals and visible changes.\n" +
		"With --trace and/or one post-click expectation (--wait-text, --wait-gone,\n" +
		"--wait-url), observation is armed before input and shares one --timeout across\n" +
		"target resolution, dispatch and waiting. On timeout it exits nonzero and keeps\n" +
		"the partial report (dispatch status, signals, changes and trace).\n\n" +
		"Examples:\n" +
		"  oko click e12 --trace\n" +
		"  oko click e12 --wait-gone '#edit-dialog' --timeout 5s\n" +
		"  oko click e12 --trace --wait-text 'Saved' --timeout 5s\n\n" +
		"Success output includes: dispatch: sent, wait: ok (...), signals/changes, trace.\n" +
		"Timeout output exits nonzero with: dispatch: sent, wait: timeout (...),\n" +
		"retained signals/changes and trace (e.g. POST /api/save 422).",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runAction(actionRequest{name: "click", target: args[0]})
	},
}

var hoverCmd = &cobra.Command{
	Use:   "hover <target>",
	Short: "Move the mouse over an element",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return act(cmd.Name(), func(s *session, p *rod.Page) (string, error) {
			el, err := element(p, args[0])
			if err != nil {
				return "", err
			}
			if s.human() {
				if err := s.humanHover(p, el); err != nil {
					return "", err
				}
				return "hovered " + describe(el) + " (human)", nil
			}
			pt, err := interactable(el)
			if err != nil {
				return "", err
			}
			if s.bound(p) {
				if err := boundHover(p, el); err != nil {
					return "", err
				}
				return "hovered " + describe(el), nil
			}
			if err := el.Page().Mouse.MoveTo(*pt); err != nil {
				return "", err
			}
			return "hovered " + describe(el), nil
		})
	},
}

const fieldKindJS = `function () {
  if (!this.isConnected || this.matches(':disabled,[aria-disabled=true]')) return 'disabled';
  if (this.readOnly || this.matches('[aria-readonly=true]')) return 'read-only';
  if (this.tagName === 'SELECT') return 'select';
  if (this.tagName === 'TEXTAREA') return 'text';
  if (this.tagName === 'INPUT') {
    const t = (this.type || 'text').toLowerCase();
    if (t === 'checkbox' || t === 'radio') return 'check';
    if (['button','submit','reset','image','hidden'].includes(t)) return 'unsupported';
    if (t === 'file') return 'file';
    if (['date', 'time', 'month', 'week', 'datetime-local', 'color', 'range'].includes(t)) return 'native';
    return 'text';
  }
  const r = this.getAttribute('role');
  if (r === 'checkbox' || r === 'switch' || r === 'radio') return 'aria-check';
  if (this.isContentEditable) return 'editable';
  return 'unsupported';
}`

// setNativeJS sets a value the way a framework expects it: through the
// prototype setter, then input + change events.
const setNativeJS = `function (v) {
  const proto = this.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype :
    this.tagName === 'SELECT' ? HTMLSelectElement.prototype : HTMLInputElement.prototype;
  const probe=this.cloneNode();
  probe.value=v;
  if (v && !probe.value) throw Error('browser rejected the requested value');
  Object.getOwnPropertyDescriptor(proto, 'value').set.call(this, v);
  this.dispatchEvent(new Event('input', { bubbles: true }));
  this.dispatchEvent(new Event('change', { bubbles: true }));
  return this.value;
}`

const selectAllJS = `function () {
  let host=this;
  while (host.isContentEditable && host.parentElement?.isContentEditable) host=host.parentElement;
  host.focus();
  if (host.getRootNode().activeElement !== host) return;
  if (typeof this.select === 'function') { this.select(); return; }
  const r = document.createRange();
  r.selectNodeContents(this);
  const s = window.getSelection();
  s.removeAllRanges();
  s.addRange(r);
}`

func parseBool(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on", "checked", "y":
		return true, nil
	case "0", "false", "no", "off", "unchecked", "n":
		return false, nil
	}
	return false, fmt.Errorf("checkbox value must be true/false, got %q", v)
}

var errFocusChanged = errors.New("focus changed or target is no longer editable")

func checkFocus(el *rod.Element) error {
	if el == nil {
		return nil
	}
	r, err := el.Eval(`function(){
  if(!this.isConnected || this.matches(':disabled,[aria-disabled=true],[readonly],[aria-readonly=true]'))return false
  let node=this
  while (node.isContentEditable && node.parentElement?.isContentEditable) node=node.parentElement
  for(;;){
   const root=node.getRootNode()
   if(root.activeElement!==node)return false
   node=root.host || root.defaultView?.frameElement
   if(!node) return true
  }
 }`)
	if err != nil {
		return err
	}
	if !r.Value.Bool() {
		return errFocusChanged
	}
	if frame := targetFrames[el]; frame != nil {
		active, err := frame.Eval(`function(){ return this.isConnected && this.getRootNode().activeElement===this }`)
		if err != nil {
			return err
		}
		if !active.Value.Bool() {
			return errFocusChanged
		}
	}
	return nil
}

func editableKind(el *rod.Element) (string, error) {
	r, err := el.Eval(fieldKindJS)
	if err != nil {
		return "", err
	}
	kind := r.Value.Str()
	switch kind {
	case "disabled", "read-only", "unsupported":
		return "", fmt.Errorf("cannot edit %s element", kind)
	case "file":
		return "", errors.New("file input: use 'oko upload <target> <file>'")
	}
	return kind, nil
}

func fill(s *session, p *rod.Page, el *rod.Element, value string) (string, error) {
	kind, err := editableKind(el)
	if err != nil {
		return "", err
	}
	d := describe(el)
	switch kind {
	case "select":
		index, err := el.Eval(optionIndexJS, value)
		if err != nil {
			return "", err
		}
		i := index.Value.Int()
		if i == -2 {
			return "", errors.New("option is disabled")
		}
		if i < 0 {
			return "", fmt.Errorf("no option %q in %s", value, d)
		}
		chosen := func() (bool, error) {
			r, err := el.Eval(`function(i){return this.isConnected && !!this.options[i]?.selected}`, i)
			if err != nil {
				return false, err
			}
			return r.Value.Bool(), nil
		}
		msg := fmt.Sprintf("selected %q in %s", value, d)
		if ok, err := chosen(); err != nil || ok {
			return msg, err
		}
		picked := false
		if s.inPageSelects(p) {
			note, reason, err := s.pickOption(p, el, value, d)
			if err != nil {
				return "", err
			}
			if note != "" {
				picked = true
				msg = note
			}
			if reason != "" {
				msg += "\nnote: " + reason + "; set the value directly"
			}
		}
		if !picked {
			_, err = el.Eval(`function(i) {
    const o=this.options[i]
    if(!this.isConnected || this.matches(':disabled') || !o || o.matches(':disabled'))throw Error("option unavailable")
    o.selected=true
    for(const name of ['input','change']) this.dispatchEvent(new Event(name,{bubbles:true}))
   }`, i)
			if err != nil {
				return "", err
			}
		}
		if ok, err := chosen(); err != nil {
			return "", err
		} else if !ok {
			return "", errors.New("option selection was rejected")
		}
		if !picked {
			return msg, s.recordNativeEdit(p, el)
		}
		return msg, nil
	case "check", "aria-check":
		want, err := parseBool(value)
		if err != nil {
			return "", err
		}
		r, err := el.Eval(`function(want){
   const checked=()=>this.tagName==='INPUT'?this.checked:this.getAttribute('aria-checked')==='true'
   if(checked()!==want){
    if (!want && (this.type==='radio'||this.getAttribute('role')==='radio')) return false
    this.click()
   }
   return this.isConnected && checked()===want
  }`, want)
		if err != nil {
			return "", err
		}
		if !r.Value.Bool() {
			return "", errors.New("control did not accept the requested checked state")
		}
		return fmt.Sprintf("set %s to %v", d, want), nil
	case "native":
		r, err := el.Eval(setNativeJS, value)
		if err != nil {
			return "", err
		}
		if r.Value.Str() != "" || value == "" {
			if err := s.recordNativeEdit(p, el); err != nil {
				return "", err
			}
		}
		if r.Value.Str() != value {
			if r.Value.Str() == "" {
				return "", errors.New("browser rejected the requested value")
			}
			return fmt.Sprintf("filled %s (normalized by browser)", d), nil
		}
		return fmt.Sprintf("filled %s = %q", d, value), nil
	default:
		allowed, err := el.Eval(`function(value){return this.maxLength==null || this.maxLength<0 || value.length<=this.maxLength}`, value)
		if err != nil {
			return "", err
		}
		if !allowed.Value.Bool() {
			return "", errors.New("requested value exceeds maxlength")
		}
		if s.human() {
			if err := s.humanClick(p, el, proto.InputMouseButtonLeft, 1); err != nil {
				return "", err
			}
			pause(100*time.Millisecond, 300*time.Millisecond)
		}
		if _, err := el.Eval(selectAllJS); err != nil {
			return "", err
		}
		if err := checkFocus(el); err != nil {
			return "", err
		}
		if value == "" {
			err = s.pressKeys(p, el, nil, []input.Key{input.Backspace})
		} else if s.human() {
			err = s.humanType(p, el, value)
		} else {
			err = s.insertText(p, el, value)
		}
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("filled %s = %q", d, trunc(value, 60)), nil
	}
}

// Read the original control again after settling. A framework may restore
// its old value or replace the node after the input handler returns.
func verifyFill(el *rod.Element, value string) (string, error) {
	want, _ := parseBool(value)
	r, err := el.Eval(`function(value,want){
   if (!this.isConnected) return 'detached';
   if (this.tagName==='SELECT') {
     const i=(`+optionIndexJS+`).call(this,value);
     return i>=0 && this.options[i].selected ? 'exact' : 'mismatch';
   }
   if (this.matches('input[type=checkbox],input[type=radio]'))
     return this.checked===want ? 'exact' : 'mismatch';
   if (this.matches('[role=checkbox],[role=radio],[role=switch]'))
     return this.getAttribute('aria-checked')===String(want) ? 'exact' : 'mismatch';
   const actual=this.isContentEditable ? this.innerText : this.value;
   if (actual===value || (this.isContentEditable && !value && !actual.trim())) return 'exact';
   if (this.matches('input[type=range],input[type=date],input[type=time],input[type=month],input[type=week],input[type=datetime-local],input[type=color]')) {
     const probe=this.cloneNode();
     probe.value=value;
     if (actual && probe.value===actual) return 'normalized';
   }
   // Masks, grouping, currency symbols and case changes keep the same
   // letters and digits. A trailing all-zero fraction ("1234" -> "1,234.00")
   // is the same number. Truncation or a rewritten value stays a mismatch.
   const bare=s=>s.normalize('NFKC').toLowerCase().replace(/[^\p{L}\p{N}]/gu,'');
   if (bare(value) && bare(actual)===bare(value)) return 'formatted';
   const num=s=>/^[^\p{L}]*$/u.test(s) && /\d/.test(s) ? s.replace(/[^\d.-]/g,'') : null;
   if (num(value)!==null && num(actual)!==null && Number(num(actual))===Number(num(value)) && !Number.isNaN(Number(num(value)))) return 'formatted';
   return 'mismatch';
 }`, value, want)
	if err != nil {
		return "", err
	}
	switch status := r.Value.Str(); status {
	case "exact", "formatted", "normalized":
		return status, nil
	case "detached":
		return "", errors.New("original field was replaced after input")
	default:
		return "", errors.New("field did not retain the requested value after input")
	}
}

var fillCmd = &cobra.Command{
	Use:   "fill <target> <value>",
	Short: "Replace an input's value; also selects options and sets checkboxes (true/false)",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runAction(actionRequest{name: "fill", target: args[0], text: args[1]})
	},
}

var (
	typeInto   string
	typeSubmit bool
)

var typeCmd = &cobra.Command{
	Use:   "type <text>",
	Short: "Type text at the cursor (focused element), without clearing",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if clickObserved() && !typeSubmit {
			return errors.New("--trace and --wait-* require type --submit")
		}
		return runAction(actionRequest{name: "type", target: typeInto, text: args[0], submit: typeSubmit})
	},
}

var keyNames = map[string]input.Key{
	"enter": input.Enter, "return": input.Enter, "tab": input.Tab, "escape": input.Escape, "esc": input.Escape,
	"backspace": input.Backspace, "delete": input.Delete, "del": input.Delete, "space": input.Space,
	"arrowup": input.ArrowUp, "up": input.ArrowUp, "arrowdown": input.ArrowDown, "down": input.ArrowDown,
	"arrowleft": input.ArrowLeft, "left": input.ArrowLeft, "arrowright": input.ArrowRight, "right": input.ArrowRight,
	"home": input.Home, "end": input.End, "pageup": input.PageUp, "pagedown": input.PageDown, "insert": input.Insert,
	"shift": input.ShiftLeft, "control": input.ControlLeft, "ctrl": input.ControlLeft,
	"alt": input.AltLeft, "option": input.AltLeft, "meta": input.MetaLeft, "cmd": input.MetaLeft, "command": input.MetaLeft,
	"f1": input.F1, "f2": input.F2, "f3": input.F3, "f4": input.F4, "f5": input.F5, "f6": input.F6,
	"f7": input.F7, "f8": input.F8, "f9": input.F9, "f10": input.F10, "f11": input.F11, "f12": input.F12,
}

func parseKey(name string) (input.Key, error) {
	if k, ok := keyNames[strings.ToLower(name)]; ok {
		return k, nil
	}
	r := []rune(name)
	if len(r) == 1 {
		k := input.Key(r[0])
		if r[0] >= 'A' && r[0] <= 'Z' {
			k = input.Key(r[0] + ('a' - 'A'))
		}
		if _, err := safeInfo(k); err == nil {
			return k, nil
		}
	}
	return 0, fmt.Errorf("unknown key %q", name)
}

// safeInfo guards Key.Info, which panics on keys missing from rod's keymap.
func safeInfo(k input.Key) (info input.KeyInfo, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("no such key")
		}
	}()
	return k.Info(), nil
}

type combo struct{ mods, keys []input.Key }

func parseCombos(args []string) ([]combo, error) {
	var combos []combo
	for _, a := range args {
		parts := strings.Split(a, "+")
		if strings.HasSuffix(a, "++") { // "Control++"
			parts = append(strings.Split(strings.TrimSuffix(a, "++"), "+"), "+")
		}
		var c combo
		for i, part := range parts {
			k, err := parseKey(part)
			if err != nil {
				return nil, err
			}
			if i < len(parts)-1 {
				c.mods = append(c.mods, k)
			} else {
				c.keys = append(c.keys, k)
			}
		}
		combos = append(combos, c)
	}
	return combos, nil
}

var pressCmd = &cobra.Command{
	Use:   "press <keys>...",
	Short: "Press keys or combos in order: Enter, Tab, Escape, Control+a, Shift+Tab, Meta+Enter",
	Args:  cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 && (strings.EqualFold(args[0], "Enter") || strings.EqualFold(args[0], "Return")) {
			return runAction(actionRequest{name: "press", submit: true})
		}
		if clickObserved() {
			return errors.New("--trace and --wait-* require press Enter")
		}
		combos, err := parseCombos(args)
		if err != nil {
			return err
		}
		return act(cmd.Name(), func(s *session, p *rod.Page) (string, error) {
			for _, c := range combos {
				if err := s.pressKeys(p, nil, c.mods, c.keys); err != nil {
					return "", err
				}
			}
			return "pressed " + strings.Join(args, " "), nil
		})
	},
}

var scrollCmd = &cobra.Command{
	Use:   "scroll [down|up|top|bottom|<target>] [px]",
	Short: "Scroll the page (default: one screen down) or scroll an element into view",
	Args:  cobra.MaximumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		where := "down"
		if len(args) > 0 {
			where = args[0]
		}
		px := 0
		if len(args) > 1 {
			n, err := strconv.Atoi(args[1])
			if err != nil {
				return fmt.Errorf("px must be a number")
			}
			px = n
		}
		return act(cmd.Name(), func(s *session, p *rod.Page) (string, error) {
			if s.human() && (where == "down" || where == "up" || where == "top" || where == "bottom") {
				return humanScrollCmd(s, p, where, px)
			}
			var js string
			switch where {
			case "down":
				js = fmt.Sprintf(`() => { window.scrollBy(0, %d || Math.round(innerHeight * 0.85)); }`, px)
			case "up":
				js = fmt.Sprintf(`() => { window.scrollBy(0, -(%d || Math.round(innerHeight * 0.85))); }`, px)
			case "top":
				js = `() => { window.scrollTo(0, 0); }`
			case "bottom":
				js = `() => { window.scrollTo(0, document.scrollingElement.scrollHeight); }`
			default:
				el, err := element(p, where)
				if err != nil {
					return "", err
				}
				if s.human() {
					if err := s.humanScrollTo(p, el); err != nil {
						return "", err
					}
				} else if _, err := el.Eval(`function () { this.scrollIntoView({block: 'center'}) }`); err != nil {
					return "", err
				}
				return "scrolled to " + describe(el), nil
			}
			if _, err := p.Eval(js); err != nil {
				return "", err
			}
			res, err := p.Eval(`() => Math.round(scrollY) + '/' + document.scrollingElement.scrollHeight`)
			if err != nil {
				return "", err
			}
			return "scroll " + res.Value.Str(), nil
		})
	},
}

var uploadCmd = &cobra.Command{
	Use:   "upload <target> <file>...",
	Short: "Set files on a file input",
	Args:  cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		var files []string
		home, _ := os.UserHomeDir()
		for _, f := range args[1:] {
			real, err := checkUpload(f, uploadRoots(home), home)
			if err != nil {
				return err
			}
			files = append(files, real)
		}
		return act(cmd.Name(), func(s *session, p *rod.Page) (string, error) {
			el, err := element(p, args[0])
			if err != nil {
				return "", err
			}
			if err := el.SetFiles(files); err != nil {
				return "", err
			}
			return fmt.Sprintf("uploaded %d file(s) to %s", len(files), describe(el)), nil
		})
	},
}

var (
	waitText string
	waitURL  string
	waitGone string
)

var waitCmd = &cobra.Command{
	Use:   "wait [target]",
	Short: "Wait until an element is visible, or --text appears, --url matches, --gone disappears",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 && waitText == "" && waitURL == "" && waitGone == "" {
			return errors.New("give a target, --text, --url or --gone")
		}
		return run(func(s *session) error {
			p, err := s.page()
			if err != nil {
				return err
			}
			deadline, _ := s.ctx.Deadline()
			for _, target := range append(args, waitGone) {
				if err := validateSelector(p, target); err != nil {
					return err
				}
			}
			last := "condition not met"
			for time.Now().Before(deadline) {
				ok, detail := waitCheck(p, args, waitText, waitURL, waitGone)
				if ok {
					if jsonOutput {
						return printJSON(map[string]string{"status": "ok"})
					}
					fmt.Fprintln(stdout, "ok")
					return nil
				}
				last = detail
				time.Sleep(min(100*time.Millisecond, time.Until(deadline)))
			}
			err = fmt.Errorf("timed out after %s: %s", timeout, last)
			if jsonOutput {
				_ = printJSON(map[string]string{"status": "timeout", "error": err.Error()})
			}
			return err
		})
	},
}

// Reject malformed CSS before any input. A document changing while a
// selector is evaluated does not establish that the selector is invalid.
func validateSelector(p *rod.Page, target string) error {
	if target == "" || refRe.MatchString(target) || strings.HasPrefix(target, "text=") {
		return nil
	}
	r, err := p.Eval(`t=>{try{document.querySelector(t);return true}catch{return false}}`, target)
	if err == nil && !r.Value.Bool() {
		return fmt.Errorf("invalid CSS selector %q", target)
	}
	return nil
}

func targetGone(p *rod.Page, target string) (bool, string) {
	el, err := element(p, target)
	if isTargetGone(err) {
		return true, target + " gone"
	}
	if err == nil {
		visible, err := el.Visible()
		if err == nil {
			if !visible {
				return true, target + " hidden"
			}
			return false, target + " still visible"
		}
	}
	return false, target + " state unclear during navigation"
}

func waitCheck(p *rod.Page, args []string, waitText, waitURL, waitGone string) (bool, string) {
	if len(args) == 1 {
		el, err := element(p, args[0])
		if err != nil {
			return false, args[0] + " not present"
		}
		if v, err := el.Visible(); err != nil || !v {
			return false, args[0] + " not visible"
		}
	}
	if waitText != "" {
		res, err := p.Eval(`(t)=>document.body && document.body.innerText.toLowerCase().includes(t.toLowerCase())`, waitText)
		if err != nil || !res.Value.Bool() {
			return false, fmt.Sprintf("text %q not on page", waitText)
		}
	}
	if waitURL != "" {
		info, err := p.Info()
		if err != nil || !strings.Contains(info.URL, waitURL) {
			return false, fmt.Sprintf("url does not contain %q", waitURL)
		}
	}
	if waitGone != "" {
		return targetGone(p, waitGone)
	}
	return true, "ok"
}

func init() {
	for _, c := range []*cobra.Command{clickCmd, hoverCmd, fillCmd, typeCmd, pressCmd, scrollCmd, uploadCmd} {
		c.Flags().BoolVarP(&actSnap, "snap", "s", false, "print a full snapshot of the page afterwards (instead of the change report)")
		c.Flags().BoolVar(&noDiff, "no-diff", false, "skip the signals/changes report")
		c.Flags().IntVar(&snapMax, "max", 400, "snapshot item limit (with --snap)")
	}
	clickCmd.Flags().BoolVar(&clickJS, "js", false, "dispatch element.click() in JS (ignores overlays, no real pointer)")
	clickCmd.Flags().BoolVar(&clickDouble, "double", false, "double click")
	clickCmd.Flags().BoolVar(&clickRight, "right", false, "right click")
	clickCmd.Flags().StringVar(&clickAt_, "at", "", "click this point inside the element, as fractions of its box: 0.5,0.4 (canvases, images, maps)")
	registerClickTraceFlags(clickCmd)
	registerClickTraceFlags(typeCmd)
	registerClickTraceFlags(pressCmd)
	typeCmd.Flags().StringVar(&typeInto, "into", "", "focus this element first")
	typeCmd.Flags().BoolVar(&typeSubmit, "submit", false, "press Enter after typing")
	waitCmd.Flags().StringVar(&waitText, "text", "", "page text contains (case-insensitive)")
	waitCmd.Flags().StringVar(&waitURL, "url", "", "page URL contains")
	waitCmd.Flags().StringVar(&waitGone, "gone", "", "element (ref or selector) is absent or hidden")
	rootCmd.AddCommand(clickCmd, hoverCmd, fillCmd, typeCmd, pressCmd, scrollCmd, uploadCmd, waitCmd)
}

// humanScrollCmd scrolls with the wheel. "bottom" keeps going while the page
// grows (infinite lists), so lazy content gets loaded the way a reader would.
func humanScrollCmd(s *session, p *rod.Page, where string, px int) (string, error) {
	pos := func() (float64, float64, float64) {
		res, err := p.Eval(`() => [scrollY, document.scrollingElement.scrollHeight, innerHeight]`)
		if err != nil {
			return 0, 0, 0
		}
		a := res.Value.Arr()
		return a[0].Num(), a[1].Num(), a[2].Num()
	}
	y, h, vh := pos()
	switch where {
	case "down", "up":
		d := float64(px)
		if d == 0 {
			d = vh * (0.6 + rand.Float64()*0.3)
		}
		if where == "up" {
			d = -d
		}
		if err := s.humanWheel(p, d); err != nil {
			return "", err
		}
	case "top":
		if err := s.humanWheel(p, -y); err != nil {
			return "", err
		}
	case "bottom":
		stuck := 0
		for i := 0; i < 60 && stuck < 3; i++ {
			if err := s.humanWheel(p, vh*(0.6+rand.Float64()*0.3)); err != nil {
				return "", err
			}
			pause(300*time.Millisecond, 900*time.Millisecond)
			ny, nh, _ := pos()
			if ny+vh >= nh-2 && nh == h {
				stuck++
			} else {
				stuck = 0
			}
			y, h = ny, nh
		}
	}
	y, h, _ = pos()
	return fmt.Sprintf("scroll %d/%d (human)", int(y), int(h)), nil
}

// parseAt parses --at "fx,fy" (fractions of the element box, 0..1).
func parseAt(v string) (*[2]float64, error) {
	if v == "" {
		return nil, nil
	}
	a, b, ok := strings.Cut(v, ",")
	if !ok {
		return nil, fmt.Errorf("--at %q: want fx,fy fractions, e.g. 0.5,0.4", v)
	}
	fx, err1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
	fy, err2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
	if err1 != nil || err2 != nil || fx < 0 || fx > 1 || fy < 0 || fy > 1 {
		return nil, fmt.Errorf("--at %q: want fx,fy fractions within 0..1", v)
	}
	return &[2]float64{fx, fy}, nil
}

func atNote(at *[2]float64) string {
	if at == nil {
		return ""
	}
	return fmt.Sprintf(" at %.2f,%.2f", at[0], at[1])
}

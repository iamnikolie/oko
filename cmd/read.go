package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

type snapItem struct {
	Kind  string                 `json:"kind"`
	Ref   string                 `json:"ref,omitempty"`
	Role  string                 `json:"role,omitempty"`
	Name  string                 `json:"name,omitempty"`
	Level int                    `json:"level,omitempty"`
	Attrs map[string]interface{} `json:"attrs,omitempty"`
	Ctx   string                 `json:"ctx,omitempty"`
}

type snapResult struct {
	Skipped    int        `json:"skipped,omitempty"`
	Incomplete bool       `json:"incomplete,omitempty"`
	Title      string     `json:"title"`
	URL        string     `json:"url"`
	ScrollY    int        `json:"scrollY"`
	ScrollH    int        `json:"scrollH"`
	VW         int        `json:"vw"`
	VH         int        `json:"vh"`
	Seq        int        `json:"seq"`
	Modal      bool       `json:"modal,omitempty"`
	Items      []snapItem `json:"items"`
	Scope      string     `json:"scope"`
	Signals    *signals   `json:"signals,omitempty"`
	Prev       *struct {
		Scope string     `json:"scope"`
		Items []snapItem `json:"items"`
	} `json:"prev,omitempty"`
}

type signals struct {
	Messages []string `json:"messages"`
	Invalid  []struct {
		Ref   string `json:"ref"`
		Name  string `json:"name"`
		Error string `json:"error"`
	} `json:"invalid"`
	Loading int `json:"loading"`
}

// line renders signals as one compact line ("" when there are none).
func (sg *signals) line() string {
	if sg == nil {
		return ""
	}
	var parts []string
	for _, m := range sg.Messages {
		parts = append(parts, fmt.Sprintf("message %q", m))
	}
	for _, iv := range sg.Invalid {
		p := fmt.Sprintf("invalid [%s] %q", iv.Ref, iv.Name)
		if iv.Error != "" {
			p += fmt.Sprintf(": %q", iv.Error)
		}
		parts = append(parts, p)
	}
	if sg.Loading > 0 {
		parts = append(parts, fmt.Sprintf("loading (%d indicators)", sg.Loading))
	}
	return strings.Join(parts, " | ")
}

// itemKey identifies an item across snapshots: refs for elements, content
// for headings and markers (they have no refs).
func itemKey(it snapItem) string {
	if it.Kind == "el" {
		return it.Ref
	}
	return it.Kind + "\x00" + it.Role + "\x00" + it.Name
}

// diffLines compares the previous full snapshot with the current one.
func diffLines(prev, cur []snapItem) []string {
	old := map[string]snapItem{}
	for _, it := range prev {
		if it.Kind != "text" {
			old[itemKey(it)] = it
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, it := range cur {
		if it.Kind == "text" {
			continue
		}
		k := itemKey(it)
		seen[k] = true
		o, ok := old[k]
		if !ok {
			out = append(out, "+ "+renderItem(it))
			continue
		}
		// Focus moves on every click; it is not a change worth reporting.
		a := strings.Replace(renderItem(o), " focused", "", 1)
		b := strings.Replace(renderItem(it), " focused", "", 1)
		if a != b {
			out = append(out, "~ "+b+"   (was: "+strings.TrimPrefix(a, "["+it.Ref+"] ")+")")
		}
	}
	for _, it := range prev {
		if it.Kind == "text" || seen[itemKey(it)] {
			continue
		}
		out = append(out, "- "+renderItem(it))
	}
	return out
}

type snapOpts struct {
	key, prefix string
	clip        *[4]float64
	text        bool
	viewport    bool
	within      string
	max, offset int
}

var (
	snapText     bool
	snapViewport bool
	snapWithin   string
	snapMax      int
	snapOffset   int
	snapDiff     bool
)

// Allocate refs in the same critical section used by the element picker.
func takeSnapshot(p *rod.Page, o snapOpts, diff bool) (*snapResult, error) {
	prof, err := chrome.Load(profileName)
	if err != nil {
		return nil, err
	}
	key := o.key
	if key == "" {
		key = string(p.TargetID)
	}
	var el *rod.Element
	if o.within != "" {
		el, err = element(p, o.within)
		if err != nil {
			return nil, err
		}
		if m := refRe.FindStringSubmatch(o.within); m != nil && m[2] != "" {
			o.prefix = "f" + m[2]
			key += "#" + o.prefix
		}
	}
	var r snapResult
	err = prof.WithRefSequence(p.GetContext(), key, func(base int) (int, error) {
		args := map[string]any{"offset": o.offset, "text": o.text, "viewport": o.viewport, "seqBase": base, "diff": diff, "clip": o.clip, "prefix": o.prefix}
		var raw []byte
		var err error
		if el != nil {
			res, e := el.Eval(chrome.SnapshotJS, args)
			if e != nil {
				return base, e
			}
			raw, err = json.Marshal(res.Value)
		} else {
			raw, err = evalJSON(p, chrome.SnapshotJS, args)
		}
		if err != nil {
			return base, err
		}
		if err = json.Unmarshal(raw, &r); err != nil {
			return base, err
		}
		return r.Seq, nil
	})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

type snapshotReport struct {
	Baseline   bool            `json:"baseline,omitempty"`
	NextOffset int             `json:"next_offset,omitempty"`
	Tab        string          `json:"tab"`
	Page       *snapResult     `json:"page"`
	Frames     []frameSnapshot `json:"frames,omitempty"`
	Truncated  int             `json:"truncated"`
	Incomplete bool            `json:"incomplete,omitempty"`
}

func collectSnapshot(p *rod.Page, o snapOpts) (*snapshotReport, error) {
	r, err := takeSnapshot(p, o, false)
	if err != nil {
		return nil, err
	}
	out := &snapshotReport{Tab: shortID(p.TargetID), Page: r}
	if o.within == "" && !r.Incomplete {
		fo := o
		fo.offset -= r.Skipped
		out.Frames, err = frameSnapshots(p, fo, r.Modal)
		if err != nil {
			return nil, err
		}
	}
	remaining := o.max
	count := 0
	limit := func(page *snapResult) {
		if page == nil {
			return
		}
		out.Incomplete = out.Incomplete || page.Incomplete
		n := len(page.Items)
		if o.max > 0 {
			n = min(n, remaining)
		}
		count += n
		out.Truncated += len(page.Items) - n
		page.Items = page.Items[:n]
		remaining -= n
	}
	limit(r)
	for _, fr := range out.Frames {
		limit(fr.Page)
	}
	if out.Truncated > 0 || out.Incomplete {
		out.NextOffset = o.offset + count
	}
	return out, nil
}

func snapshot(p *rod.Page, o snapOpts) error {
	out, err := collectSnapshot(p, o)
	if err != nil {
		return err
	}
	if jsonOutput {
		return printJSON(out)
	}
	renderSnapshot(out)
	return nil
}

func renderSnapshot(out *snapshotReport) {
	r, more := out.Page, out.Truncated
	fmt.Fprintf(stdout, "page: %s\nurl: %s\nview: %dx%d, scroll %d/%d\n", r.Title, r.URL, r.VW, r.VH, r.ScrollY, r.ScrollH)
	if r.Modal {
		fmt.Fprintln(stdout, "modal open: showing only the dialog (Escape or its close button to leave)")
	}
	if l := r.Signals.line(); l != "" {
		fmt.Fprintln(stdout, "signals: "+l)
	}
	fmt.Fprintln(stdout)
	for _, it := range r.Items {
		fmt.Fprintln(stdout, renderItem(it))
	}
	if len(r.Items) == 0 && len(out.Frames) == 0 {
		fmt.Fprintln(stdout, "(no interactive elements; try --text, or 'oko text')")
	}
	for _, fr := range out.Frames {
		if fr.Page != nil && len(fr.Page.Items) == 0 && !fr.Page.Incomplete {
			continue
		}
		fmt.Fprintf(stdout, "-- frame %s %q (%s) --\n", fr.ID, fr.Title, fr.Origin)
		if fr.Page == nil {
			fmt.Fprintf(stdout, "  (%s)\n", fr.Why)
			continue
		}
		for _, it := range fr.Page.Items {
			fmt.Fprintln(stdout, renderItem(it))
		}
	}
	renderSnapshotTail(out, more)
}

func renderSnapshotTail(out *snapshotReport, more int) {
	if out.Incomplete {
		fmt.Fprintln(stdout, "… incomplete scan (5000 item limit per document; narrow with --in or --viewport)")
	}
	if more > 0 && out.Incomplete {
		fmt.Fprintf(stdout, "… at least %d more items\n", more)
	} else if more > 0 {
		fmt.Fprintf(stdout, "… %d more (narrow with --in <ref|selector>, --viewport, or raise --max)\n", more)
	}
	if out.NextOffset > 0 {
		fmt.Fprintf(stdout, "… continue with --offset %d\n", out.NextOffset)
	}
}

func renderItem(it snapItem) string {
	switch it.Kind {
	case "heading":
		lvl := it.Level
		if lvl < 1 || lvl > 6 {
			lvl = 2
		}
		return strings.Repeat("#", lvl) + " " + it.Name
	case "marker":
		if it.Name != "" {
			return fmt.Sprintf("-- %s %q --", it.Role, it.Name)
		}
		return "-- " + it.Role + " --"
	case "text":
		return "  " + it.Name
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[%s] %s", it.Ref, it.Role)
	if it.Name != "" {
		fmt.Fprintf(&b, " %q", it.Name)
	}
	a := it.Attrs
	if v, ok := a["value"].(string); ok {
		fmt.Fprintf(&b, " = %q", v)
	}
	if v, ok := a["checked"].(bool); ok {
		if v {
			b.WriteString(" checked")
		} else {
			b.WriteString(" unchecked")
		}
	}
	if v, ok := a["expanded"].(bool); ok {
		if v {
			b.WriteString(" expanded")
		} else {
			b.WriteString(" collapsed")
		}
	}
	for _, k := range []string{"selected", "disabled", "focused"} {
		if v, ok := a[k].(bool); ok && v {
			b.WriteString(" " + k)
		}
	}
	if v, ok := a["href"].(string); ok {
		b.WriteString(" → " + v)
	}
	if it.Ctx != "" {
		fmt.Fprintf(&b, " (in: %s)", it.Ctx)
	}
	return b.String()
}

var snapCmd = &cobra.Command{
	Use:   "snap",
	Short: "Compact page snapshot: interactive elements with refs, plus headings",
	Long: "Prints one line per interactive element as [ref] role \"name\" plus state, and\n" +
		"headings as markdown. Refs (e12) address elements in click/fill/… and stay valid\n" +
		"while the element lives. --text adds the readable text between them.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if snapMax < 0 || snapOffset < 0 {
			return fmt.Errorf("--max and --offset must be non-negative")
		}
		return run(func(s *session) error {
			p, err := s.readyPage()
			if err != nil {
				return err
			}
			return explicitSnapshot(p, snapOpts{text: snapText, viewport: snapViewport, within: snapWithin, max: snapMax, offset: snapOffset}, snapDiff)
		})
	},
}

var textMax int

var textCmd = &cobra.Command{
	Use:   "text [target]",
	Short: "Readable text of the page or one element",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return run(func(s *session) error {
			p, err := s.readyPage()
			if err != nil {
				return err
			}
			var res *proto.RuntimeRemoteObject
			if len(args) == 1 {
				el, err := element(p, args[0])
				if err != nil {
					return err
				}
				if res, err = el.Eval(chrome.TextJS); err != nil {
					return err
				}
			} else if res, err = p.Eval(chrome.TextJS); err != nil {
				return err
			}
			t := res.Value.Str()
			if textMax > 0 && len([]rune(t)) > textMax {
				t = string([]rune(t)[:textMax]) + fmt.Sprintf("\n… truncated at %d chars (--max 0 for all)", textMax)
			}
			if jsonOutput {
				return printJSON(map[string]string{"text": t})
			}
			fmt.Fprintln(stdout, t)
			return nil
		})
	},
}

var htmlMax int

var htmlCmd = &cobra.Command{
	Use:   "html [target]",
	Short: "outerHTML of an element (default: whole document)",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return run(func(s *session) error {
			p, err := s.readyPage()
			if err != nil {
				return err
			}
			var h string
			if len(args) == 1 {
				el, err := element(p, args[0])
				if err != nil {
					return err
				}
				if h, err = el.HTML(); err != nil {
					return err
				}
			} else if h, err = p.HTML(); err != nil {
				return err
			}
			if htmlMax > 0 && len(h) > htmlMax {
				h = h[:htmlMax] + fmt.Sprintf("\n… truncated at %d bytes (--max 0 for all)", htmlMax)
			}
			if jsonOutput {
				return printJSON(map[string]string{"html": h})
			}
			fmt.Fprintln(stdout, h)
			return nil
		})
	},
}

var (
	shotOut       string
	shotFull      bool
	shotDiff      string
	shotThreshold int
)

var shotCmd = &cobra.Command{
	Use:   "shot [target | <url>...]",
	Short: "Screenshot the viewport, the full page, one element, or many addresses without a window; prints the file paths",
	Long: "Without an address: the current tab (viewport, --full page, or one element).\n" +
		"With addresses (up to 40): each is opened in a headless copy of the profile,\n" +
		"logged in like it, at every --widths size. No window appears and your own tab\n" +
		"is not touched. --timeout counts per address and width.",
	Example: "  oko shot\n  oko shot localhost:5173 localhost:5173/settings --widths 1440,390 --full -o shots",
	RunE: func(cmd *cobra.Command, args []string) error {
		if shotAddresses(args) {
			return shootAddresses(args)
		}
		if shotDiff != "" {
			if _, err := os.Stat(shotDiff); err != nil {
				return fmt.Errorf("shot --diff: %w", err)
			}
			if shotOut != "" {
				if err := checkDiffPaths(shotDiff, shotOut); err != nil {
					return err
				}
			}
		}
		return run(func(s *session) error {
			p, err := s.readyPage()
			if err != nil {
				return err
			}
			// Only a hidden tab needs activating to paint; activating raises
			// Chrome over whatever the user is doing, so avoid it otherwise
			// and hand the foreground straight back when it is needed.
			if r, err := p.Eval(`() => document.visibilityState`); err == nil && r.Value.Str() == "hidden" {
				s.activateQuietly(p.TargetID)
			}
			var img []byte
			if len(args) == 1 {
				el, err := element(p, args[0])
				if err != nil {
					return err
				}
				// rod's element screenshot clips with the wrong offset on HiDPI
				// screens; clip by the element's page-absolute box instead.
				if _, err := el.Eval(`function () { this.scrollIntoView({block: 'center'}) }`); err != nil {
					return err
				}
				res, err := el.Eval(`function () { const r = this.getBoundingClientRect(); return [r.left + scrollX, r.top + scrollY, r.width, r.height] }`)
				if err != nil {
					return err
				}
				b := res.Value.Arr()
				if b[2].Num() <= 0 || b[3].Num() <= 0 {
					return fmt.Errorf("element has no visible box")
				}
				shot, err := proto.PageCaptureScreenshot{
					Format:                proto.PageCaptureScreenshotFormatPng,
					Clip:                  &proto.PageViewport{X: b[0].Num(), Y: b[1].Num(), Width: b[2].Num(), Height: b[3].Num(), Scale: 1},
					CaptureBeyondViewport: true,
				}.Call(p)
				if err != nil {
					return err
				}
				img = shot.Data
			} else if img, err = p.Screenshot(shotFull, &proto.PageCaptureScreenshot{Format: proto.PageCaptureScreenshotFormatPng}); err != nil {
				return err
			}
			out := shotOut
			if out == "" {
				dir := filepath.Join(chrome.Home(), "shots")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					return err
				}
				out = filepath.Join(dir, time.Now().Format("20060102-150405.000")+".png")
			}
			if err := os.WriteFile(out, img, 0o600); err != nil {
				return err
			}
			abs, _ := filepath.Abs(out)
			if shotDiff != "" {
				res, diffPNG, err := compareShotPNG(shotDiff, img, shotThreshold)
				if err != nil {
					return err
				}
				res.Shot = abs
				if len(diffPNG) > 0 {
					dp := diffOutPath(abs)
					if err := os.WriteFile(dp, diffPNG, 0o600); err != nil {
						return err
					}
					res.DiffShot = dp
				}
				if jsonOutput {
					return printJSON(res)
				}
				fmt.Fprint(stdout, formatShotDiff(res))
				return nil
			}
			if jsonOutput {
				return printJSON(map[string]string{"shot": abs})
			}
			fmt.Fprintln(stdout, abs)
			return nil
		})
	},
}

var evalOn string

var evalCmd = &cobra.Command{
	Use:   "eval <js>",
	Short: "Run JavaScript in the page; prints the result as JSON",
	Long: "Accepts an expression ('document.title') or a function ('() => …',\n" +
		"'async () => …', 'el => …'). Promises are awaited. With --on <target> the\n" +
		"function receives the element as its first argument.",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		js := strings.TrimSpace(args[0])
		return run(func(s *session) error {
			s.writes = true
			p, err := s.readyPage()
			if err != nil {
				return err
			}
			var res *proto.RuntimeRemoteObject
			if evalOn != "" {
				el, err := element(p, evalOn)
				if err != nil {
					return err
				}
				if res, err = el.Eval(`async function () { return okoPlain(await (` + asFunc(js) + `)(this)); ` + plainJS + ` }`); err != nil {
					return err
				}
			} else if res, err = p.Eval(`async function () { return okoPlain(await (` + asFunc(js) + `)()); ` + plainJS + ` }`); err != nil {
				return err
			}
			if res.Type == proto.RuntimeRemoteObjectTypeUndefined {
				fmt.Fprintln(stdout, "undefined")
				return nil
			}
			// DOM nodes and other non-serializable objects come back without
			// a value; their description ("div.card") is the useful part.
			if res.Value.Nil() && res.Type == proto.RuntimeRemoteObjectTypeObject &&
				res.Subtype != proto.RuntimeRemoteObjectSubtypeNull && res.Description != "" {
				fmt.Fprintln(stdout, res.Description)
				return nil
			}
			if res.Type == proto.RuntimeRemoteObjectTypeString && !jsonOutput {
				fmt.Fprintln(stdout, res.Value.Str())
				return nil
			}
			return printJSON(res.Value)
		})
	},
}

// plainJS turns DOM results, which do not serialize, into readable HTML
// snippets so 'eval "document.querySelector(…)"' shows something useful.
const plainJS = `function okoPlain(r) {
  const node = (n) => {
    if (n.nodeType !== 1) return n.textContent;
    const h = n.outerHTML;
    return h.length > 300 ? h.slice(0, 299) + '…' : h;
  };
  if (r instanceof Node) return node(r);
  if (r instanceof NodeList || r instanceof HTMLCollection) return Array.from(r).slice(0, 50).map(node);
  return r;
}`

var funcArrowRe = regexp.MustCompile(`^(async\s+)?[A-Za-z_$][\w$]*\s*=>`)

var parenArrowRe = regexp.MustCompile(`^(async\s*)?\([^()]*\)\s*=>`)

func isFuncSrc(js string) bool {
	// An immediately invoked function is an expression, not a function.
	t := strings.TrimRight(js, "; \n\t")
	if strings.HasSuffix(t, ")()") {
		return false
	}
	return strings.HasPrefix(js, "function") || strings.HasPrefix(js, "async function") ||
		parenArrowRe.MatchString(js) || funcArrowRe.MatchString(js)
}

// asFunc wraps a bare expression or statement list so every input can be
// called the same way; indirect eval returns the last statement's value.
func asFunc(js string) string {
	if isFuncSrc(js) {
		return js
	}
	q, _ := json.Marshal(js)
	return "() => (0, eval)(" + string(q) + ")"
}

func init() {
	snapCmd.Flags().BoolVar(&snapDiff, "diff", false, "show changes since the previous snap with the same scope")
	snapCmd.Flags().IntVar(&snapOffset, "offset", 0, "skip this many items across documents")
	snapCmd.Flags().BoolVar(&snapText, "text", false, "include readable text between elements")
	snapCmd.Flags().BoolVar(&snapViewport, "viewport", false, "only what is currently on screen")
	snapCmd.Flags().StringVar(&snapWithin, "in", "", "only inside this element (ref or selector)")
	snapCmd.Flags().IntVar(&snapMax, "max", 400, "item limit across documents (0 = all scanned items, up to 5000 per document)")
	textCmd.Flags().IntVar(&textMax, "max", 8000, "character limit (0 = no limit)")
	htmlCmd.Flags().IntVar(&htmlMax, "max", 20000, "byte limit (0 = no limit)")
	shotCmd.Flags().StringVarP(&shotOut, "out", "o", "", "output file (default ~/.oko/shots/<time>.png); with addresses, a folder")
	shotCmd.Flags().StringVar(&shotWidths, "widths", "", "with addresses: widths or sizes to shoot at, e.g. 1440,390 or 1280x800 (default 1440; under 500 is a phone)")
	shotCmd.Flags().BoolVar(&shotFull, "full", false, "whole scrollable page")
	shotCmd.Flags().StringVar(&shotDiff, "diff", "", "compare against a previous screenshot PNG; reports changed % and bounding boxes")
	shotCmd.Flags().IntVar(&shotThreshold, "threshold", 8, "per-channel pixel diff tolerance (0..255) for --diff")
	evalCmd.Flags().StringVar(&evalOn, "on", "", "pass this element (ref or selector) as the function's argument")
	rootCmd.AddCommand(snapCmd, textCmd, htmlCmd, shotCmd, evalCmd)
}

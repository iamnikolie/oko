package cmd

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

type extractField struct {
	Name string `json:"name"`
	Sel  string `json:"sel"`
	Attr string `json:"attr"`
}

type extractItem struct {
	Key    string      `json:"key"`
	Fields [][2]string `json:"fields"`
}

var (
	extractFields []string
	extractMatch  string
	extractMax    int
	extractScroll bool
	extractCSV    bool
)

var attrRe = regexp.MustCompile(`^(.*)@([A-Za-z][\w-]*)$`)

// parseField reads name=selector[@attr]; an empty selector is the item itself.
func parseField(s string) (extractField, error) {
	n, sel, ok := strings.Cut(s, "=")
	n = strings.TrimSpace(n)
	if !ok || n == "" {
		return extractField{}, fmt.Errorf("--field %q: want name=selector or name=selector@attribute", s)
	}
	f := extractField{Name: n, Sel: strings.TrimSpace(sel)}
	if m := attrRe.FindStringSubmatch(f.Sel); m != nil {
		f.Sel, f.Attr = strings.TrimSpace(m[1]), m[2]
	}
	return f, nil
}

var extractCmd = &cobra.Command{
	Use:   "extract [selector]",
	Short: "Repeated items (cards, table rows, hits) as records: title, url, price, date, text, or your --field list",
	Long: "Finds the page's main list by its repeated children, or takes a CSS selector\n" +
		"that matches the items (or their container), and prints one record per item.\n" +
		"Table rows use the header names. --field name=selector[@attr] picks your own\n" +
		"columns inside each item. --scroll keeps going through lazy and virtualized\n" +
		"lists until --max items, the end, or the timeout.",
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if extractMax < 1 {
			return errors.New("--max must be 1 or more")
		}
		if extractCSV && jsonOutput {
			return errors.New("give --csv or --json, not both")
		}
		fields := []extractField{}
		for _, s := range extractFields {
			f, err := parseField(s)
			if err != nil {
				return err
			}
			fields = append(fields, f)
		}
		var match *regexp.Regexp
		if extractMatch != "" {
			var err error
			if match, err = regexp.Compile("(?i)" + extractMatch); err != nil {
				return fmt.Errorf("--match: %w", err)
			}
		}
		if extractScroll && !cmd.Flag("timeout").Changed {
			timeout = time.Minute
		}
		target := ""
		if len(args) == 1 {
			target = args[0]
		}
		return run(func(s *session) error {
			p, err := s.readyPage()
			if err != nil {
				return err
			}
			for _, sel := range append([]string{target}, selectors(fields)...) {
				if refRe.MatchString(sel) || strings.HasPrefix(sel, "text=") {
					return fmt.Errorf("extract takes CSS selectors, not %q", sel)
				}
				if err := validateSelector(p, sel); err != nil {
					return err
				}
			}
			items, list, more, err := s.collectItems(p, target, fields, match)
			if err != nil {
				return err
			}
			if len(items) == 0 {
				return errors.New("no repeated items found; name them with a selector, or use 'oko read'")
			}
			return printItems(items, list, more)
		})
	},
}

func selectors(fs []extractField) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Sel)
	}
	return out
}

// collectItems gathers records, scrolling on when asked. more says why the
// result may be short of the whole list, "" when it is not.
func (s *session) collectItems(p *rod.Page, target string, fields []extractField, match *regexp.Regexp) (items []extractItem, list, more string, err error) {
	deadline, _ := s.ctx.Deadline()
	deadline = deadline.Add(-min(3*time.Second, timeout/4))
	seen := map[string]bool{}
	for still := 0; ; {
		raw, err := evalJSON(p, chrome.ExtractJS, map[string]any{"target": target, "fields": fields, "clip": 240, "scroll": extractScroll})
		if err != nil {
			return nil, "", "", err
		}
		var r struct {
			List  string        `json:"list"`
			Items []extractItem `json:"items"`
			Moved bool          `json:"moved"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, "", "", err
		}
		if list == "" {
			list = r.List
		}
		fresh := false
		once := map[string]int{}
		for _, it := range r.Items {
			// Without scrolling equal rows are separate rows; across scroll
			// steps an equal record is the same item seen again.
			once[it.Key]++
			key := fmt.Sprintf("%s#%d", it.Key, once[it.Key])
			if seen[key] {
				continue
			}
			seen[key], fresh = true, true
			if match != nil && !match.MatchString(joinFields(it.Fields)) {
				continue
			}
			if len(items) == extractMax {
				return items, list, fmt.Sprintf("stopped at --max %d", extractMax), nil
			}
			items = append(items, it)
		}
		if !extractScroll {
			return items, list, "", nil
		}
		if fresh || r.Moved {
			still = 0
		} else if still++; still == 3 {
			return items, list, "", nil // the end: nothing new, nowhere to go
		}
		if time.Now().After(deadline) {
			return items, list, "stopped at --timeout before the end of the list", nil
		}
		// New rows in view mean the list keeps up; at a standstill give a
		// lazy one time to fetch more.
		quiet := 100
		if still > 0 {
			quiet = 500
		}
		_, _ = p.Timeout(3*time.Second).Eval(chrome.SettleJS, quiet, 1500)
	}
}

func joinFields(fs [][2]string) string {
	var v []string
	for _, f := range fs {
		v = append(v, f[1])
	}
	return strings.Join(v, "\n")
}

func printItems(items []extractItem, list, more string) error {
	if jsonOutput {
		out := []map[string]string{}
		for _, it := range items {
			m := map[string]string{}
			for _, f := range it.Fields {
				m[f[0]] = f[1]
			}
			out = append(out, m)
		}
		v := map[string]any{"list": list, "items": out}
		if more != "" {
			v["incomplete"] = more
		}
		return printJSON(v)
	}
	if extractCSV {
		var cols []string
		at := map[string]int{}
		for _, it := range items {
			for _, f := range it.Fields {
				if _, ok := at[f[0]]; !ok {
					at[f[0]] = len(cols)
					cols = append(cols, f[0])
				}
			}
		}
		w := csv.NewWriter(stdout)
		_ = w.Write(cols)
		for _, it := range items {
			row := make([]string, len(cols))
			for _, f := range it.Fields {
				row[at[f[0]]] = f[1]
			}
			_ = w.Write(row)
		}
		w.Flush()
		if more != "" {
			fmt.Fprintln(stderr, "oko: "+more)
		}
		return w.Error()
	}
	fmt.Fprintf(stdout, "%d items (%s)\n\n", len(items), oneLine(list))
	for i, it := range items {
		var parts []string
		for _, f := range it.Fields {
			if f[1] != "" {
				parts = append(parts, f[0]+": "+f[1])
			}
		}
		fmt.Fprintf(stdout, "%d. %s\n", i+1, strings.Join(parts, " | "))
	}
	if more != "" {
		fmt.Fprintf(stdout, "\n… %s\n", more)
	}
	return nil
}

func init() {
	f := extractCmd.Flags()
	f.StringArrayVarP(&extractFields, "field", "f", nil, "column: name=selector[@attr] inside each item (repeatable)")
	f.StringVar(&extractMatch, "match", "", "keep items matching this regular expression (case-insensitive)")
	f.IntVar(&extractMax, "max", 50, "item limit")
	f.BoolVar(&extractScroll, "scroll", false, "scroll on through a lazy or virtualized list")
	f.BoolVar(&extractCSV, "csv", false, "CSV output")
	rootCmd.AddCommand(extractCmd)
	addReadyFlags(extractCmd, openCmd, snapCmd, textCmd, htmlCmd, shotCmd, evalCmd, readCmd)
}

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"strings"
	"time"

	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

var (
	readFull   bool
	readMax    int
	readRows   int
	readLinks  string
	readImages bool
	readFollow bool
	// readBrowser reads addresses in a tab without trying the download first.
	readBrowser bool
)

type readResult struct {
	Title    string   `json:"title"`
	URL      string   `json:"url"`
	Source   string   `json:"source"`
	Markdown string   `json:"markdown"`
	Hints    []string `json:"hints,omitempty"`
}

var readCmd = &cobra.Command{
	Use:   "read [target] | read <url>... | read --follow <link>...",
	Short: "The page's content as clean markdown: main content only, no nav/controls",
	Long: "Finds the main content (main/article, else the densest text block) and\n" +
		"renders it as markdown: headings, paragraphs, lists, links, code, tables\n" +
		"(including ARIA grids), field values. Site chrome, buttons, floating layers\n" +
		"and hidden text are dropped. --full renders the whole page; a target renders\n" +
		"one element. Text of collapsed sections (FAQ, accordions) is included.\n" +
		"Deterministic, no model.\n\n" +
		"Addresses (up to 20) are read without touching your tab, all at once: each\n" +
		"page is downloaded through Chrome and read without running its scripts, and\n" +
		"opened in a background tab only when its text is not all there. --browser\n" +
		"always opens the tab (comments, live data, pages behind a login).\n\n" +
		"--follow e2 e5 reads the pages those links lead to instead, one by one in a\n" +
		"separate tab; your tab stays where it is. Made for search results.",
	Args: func(cmd *cobra.Command, args []string) error {
		if !readFollow && len(args) > 0 && isAddress(args[0]) {
			if len(args) > 20 {
				return errors.New("read takes up to 20 addresses at once")
			}
			for _, a := range args {
				if !isAddress(a) {
					return fmt.Errorf("%q is not an http(s) address", a)
				}
			}
			return nil
		}
		if !readFollow {
			return cobra.MaximumNArgs(1)(cmd, args)
		}
		if len(args) < 1 || len(args) > 10 {
			return errors.New("--follow takes 1 to 10 links")
		}
		return nil
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		if readFollow {
			for _, f := range []string{"full", "rows", "links", "images"} {
				if cmd.Flag(f).Changed {
					return fmt.Errorf("--%s does not work with --follow", f)
				}
			}
			if !cmd.Flag("timeout").Changed {
				timeout += time.Duration(len(args)-1) * 12 * time.Second
			}
			limit := readMax
			if !cmd.Flag("max").Changed {
				limit /= len(args) // the default is for the whole output
			}
			return followLinks(args, limit)
		}
		if len(args) > 0 && isAddress(args[0]) {
			if readyTarget != "" || readyText != "" {
				return errors.New("--wait and --wait-text work on your own tab: 'oko open' the address first")
			}
			limit := readMax
			if !cmd.Flag("max").Changed {
				limit /= len(args) // the default is for the whole output
			}
			if !cmd.Flag("timeout").Changed {
				timeout += time.Duration(len(args)) * 3 * time.Second
			}
			return readAddresses(args, limit)
		}
		if readBrowser {
			return errors.New("--browser goes with addresses: oko read --browser <url>...")
		}
		return run(func(s *session) error {
			p, err := s.readyPage()
			if err != nil {
				return err
			}
			o := map[string]interface{}{"full": readFull, "rows": readRows, "links": readLinks, "images": readImages}
			var res *proto.RuntimeRemoteObject
			if len(args) == 1 {
				el, err := element(p, args[0])
				if err != nil {
					return err
				}
				if res, err = el.Eval(chrome.ReadJS, o); err != nil {
					return err
				}
			} else if res, err = p.Eval(chrome.ReadJS, o); err != nil {
				return err
			}
			raw, _ := json.Marshal(res.Value)
			var r readResult
			if err := json.Unmarshal(raw, &r); err != nil {
				return err
			}
			md := r.Markdown
			if len(args) == 0 {
				// Cross-origin frames: read each one and append it.
				if fs, err := crossFrames(p, false, false); err == nil {
					for _, f := range fs {
						fp, _, err := framePage(p, f.N)
						if err != nil {
							continue
						}
						fr, err := fp.Eval(chrome.ReadJS, o)
						if err != nil {
							continue
						}
						var fm readResult
						b, _ := json.Marshal(fr.Value)
						if json.Unmarshal(b, &fm) == nil && strings.TrimSpace(fm.Markdown) != "" {
							title := f.Title
							if title == "" {
								title = f.Origin
							}
							md += fmt.Sprintf("\n\n## Frame f%d: %s\n\n%s", f.N, title, fm.Markdown)
						}
					}
				}
			}
			if b := blockedReason(p); b != "" && len(args) == 0 {
				fmt.Fprintf(stderr, "oko: blocked: %s. %s\n", b, s.noteBlocked(r.URL, b, string(p.TargetID)))
			}
			cut := 0
			if readMax > 0 && len([]rune(md)) > readMax {
				rs := []rune(md)
				cut = len(rs) - readMax
				md = string(rs[:readMax])
			}
			if jsonOutput {
				r.Markdown = md
				return printJSON(map[string]interface{}{"page": r, "truncated_chars": cut})
			}
			fmt.Fprintf(stdout, "<!-- %s | %s | %s -->\n\n%s\n", r.Title, r.URL, r.Source, md)
			if cut > 0 {
				fmt.Fprintf(stdout, "\n… %d more chars (--max 0 for all, or 'oko read <target>' for one part)\n", cut)
			}
			if len(r.Hints) > 0 {
				fmt.Fprintln(stdout)
			}
			for _, h := range r.Hints {
				fmt.Fprintln(stdout, "note: "+oneLine(h))
			}
			return nil
		})
	},
}

// redirector says whether the link is a search engine's own hop to a page.
func redirector(u *neturl.URL) bool {
	h := "." + u.Hostname()
	for _, e := range []string{".google.", ".bing.com", ".duckduckgo.com", "search.brave.com"} {
		if strings.Contains(h, e) && (u.Path == "/goto" || u.Path == "/url" || u.Path == "/go" || u.Path == "/l/" || strings.HasPrefix(u.Path, "/ck/")) {
			return true
		}
	}
	return false
}

// followLinks reads the pages the given links of the current page lead to.
func followLinks(targets []string, limit int) error {
	return run(func(s *session) error {
		p, err := s.readyPage()
		if err != nil {
			return err
		}
		rs := make([]searchResult, len(targets))
		for i, t := range targets {
			el, err := element(p, t)
			if err != nil {
				return err
			}
			res, err := el.Eval(`function () {
				const a = this.closest('a[href]') || this.querySelector('a[href]');
				return a ? [a.href, (a.innerText || '').trim()] : null;
			}`)
			if err != nil {
				return err
			}
			if res.Value.Nil() {
				return fmt.Errorf("%s is not a link", t)
			}
			rs[i] = searchResult{Ref: t, Href: res.Value.Get("0").Str(), Title: res.Value.Get("1").Str()}
			if u, err := neturl.Parse(rs[i].Href); err == nil && !redirector(u) {
				rs[i].URL = rs[i].Href
			}
		}
		if err := s.readTop(rs, limit); err != nil {
			return err
		}
		failed := 0
		for _, r := range rs {
			if r.Failed != "" {
				failed++
			}
		}
		if jsonOutput {
			err = printJSON(map[string]any{"pages": rs})
		} else {
			printPages(rs)
		}
		if err == nil && failed == len(rs) {
			return errors.New("none of the links could be read")
		}
		return err
	})
}

func init() {
	readCmd.Flags().BoolVar(&readBrowser, "browser", false, "read addresses in a background tab, scripts and all")
	readCmd.Flags().BoolVar(&readFollow, "follow", false, "read the pages these links lead to, in a separate tab (--max applies to each page)")
	readCmd.Flags().BoolVar(&readFull, "full", false, "whole page, including nav, header, footer and sidebars")
	readCmd.Flags().IntVar(&readMax, "max", 20000, "character limit (0 = no limit)")
	readCmd.Flags().IntVar(&readRows, "rows", 50, "rows per table (0 = all)")
	readCmd.Flags().StringVar(&readLinks, "links", "smart", "smart (external + title-like links), all, or none")
	readCmd.Flags().BoolVar(&readImages, "images", false, "include images with alt text as ![alt](src)")
	rootCmd.AddCommand(readCmd)
}

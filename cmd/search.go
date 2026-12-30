package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

type searchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url,omitempty"`
	Shown   string `json:"shown,omitempty"`
	Snippet string `json:"snippet,omitempty"`
	Ref     string `json:"ref"`
	Opaque  bool   `json:"opaque,omitempty"`
	// Href is the link as the engine wrote it; it leads to the site even
	// when the engine hides the address.
	Href    string      `json:"href,omitempty"`
	Engines []string    `json:"engines,omitempty"`
	Page    *readResult `json:"page,omitempty"`
	Failed  string      `json:"failed,omitempty"`
}

type searchPage struct {
	Results []searchResult `json:"results"`
	Ads     int            `json:"ads"`
	Consent bool           `json:"consent"`
	Seq     int            `json:"seq"`
}

// searchFallback is the order tried when no engine is named: the next one is
// used only when the previous one asks for a human check or shows nothing.
var searchFallback = []string{"google", "bing", "ddg"}

var (
	searchEngine  string
	searchMax     int
	searchPageNo  int
	searchSnippet int
	searchNew     bool
	searchRead    int
	searchReadMax int
)

// searchURL is the address of results page n (from 1) for query q.
func searchURL(engine, q string, n int) (string, error) {
	v := neturl.Values{"q": {q}}
	base := ""
	switch engine {
	case "google":
		base = "https://www.google.com/search"
		if n > 1 {
			v.Set("start", strconv.Itoa((n-1)*10))
		}
	case "bing":
		base = "https://www.bing.com/search"
		if n > 1 {
			v.Set("first", strconv.Itoa((n-1)*10+1))
		}
	case "brave":
		base = "https://search.brave.com/search"
		if n > 1 {
			v.Set("offset", strconv.Itoa(n-1))
		}
	case "ddg":
		base = "https://duckduckgo.com/"
		if n > 1 {
			return "", errors.New("ddg has no numbered pages; use -e google, bing or brave with --page")
		}
	default:
		return "", fmt.Errorf("unknown engine %q: google, bing, ddg or brave", engine)
	}
	// The e2e suite serves saved result pages instead of the live engines.
	if t := os.Getenv("OKO_SEARCH_TEST_BASE"); t != "" {
		base = t + "/serp-" + engine + ".html"
	}
	return base + "?" + v.Encode(), nil
}

// blockedReason says why the page is a human check rather than content, or "".
func blockedReason(p *rod.Page) string {
	res, err := p.Timeout(2 * time.Second).Eval(chrome.BlockedJS)
	if err != nil {
		return ""
	}
	return res.Value.Str()
}

const blockedHelp = "oko does not solve human checks: ask the user to pass it in the oko window, or use another source"

func (s *session) readResults(p *rod.Page, engine string) (*searchPage, error) {
	var r searchPage
	err := s.prof.WithRefSequence(p.GetContext(), string(p.TargetID), func(base int) (int, error) {
		raw, err := evalJSON(p, chrome.SearchJS, map[string]any{"engine": engine, "max": searchMax, "snippet": searchSnippet, "seqBase": base})
		if err != nil {
			return base, err
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return base, err
		}
		return r.Seq, nil
	})
	return &r, err
}

// searchOn opens engine's results in p and waits for them to render. The
// reason is set when the engine asks for a human check instead.
func (s *session) searchOn(p *rod.Page, engine, url string) (r *searchPage, blocked string, err error) {
	if err := load(p, func() error { return p.Navigate(url) }); err != nil {
		return nil, "", fmt.Errorf("navigate: %w%s", err, proxyHint(s.prof, url, err))
	}
	// Results may arrive after load (DuckDuckGo renders them by script).
	for end := time.Now().Add(min(5*time.Second, timeout/4)); ; {
		if blocked = blockedReason(p); blocked != "" {
			return nil, blocked, nil
		}
		if r, err = s.readResults(p, engine); err == nil && len(r.Results) > 0 || time.Now().After(end) {
			return r, "", err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

var searchCmd = &cobra.Command{
	Use:   "search <query>",
	Short: "Search the web on a real results page (google, bing, ddg, brave): titles, addresses, snippets, refs",
	Long: "Opens the engine's results page in your current tab, like a person would, and\n" +
		"prints the organic results: ads and widgets dropped, redirect links decoded to\n" +
		"the site's address. Each result has a ref: 'oko click e3' opens it and\n" +
		"'oko back' returns to the results.\n\n" +
		"Without -e it uses google and moves on to bing, then ddg, when an engine asks\n" +
		"for a human check or shows no results. oko never solves such checks.\n\n" +
		"-e google,bing asks each engine in turn and merges the results, pages found by\n" +
		"several first. --read 3 also opens the first three results one by one in a\n" +
		"separate tab and prints the start of each page.",
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		q := strings.TrimSpace(strings.Join(args, " "))
		if q == "" {
			return errors.New("empty query")
		}
		if searchMax < 1 || searchPageNo < 1 || searchSnippet < 1 || searchReadMax < 1 {
			return errors.New("--max, --page, --snippet and --read-max must be 1 or more")
		}
		if searchRead < 0 || searchRead > 10 {
			return errors.New("--read takes 0 to 10 results")
		}
		engines := searchFallback
		if searchEngine != "" {
			engines = nil
			for _, e := range strings.Split(searchEngine, ",") {
				if e = strings.TrimSpace(e); e != "" && !slices.Contains(engines, e) {
					engines = append(engines, e)
				}
			}
		} else if searchPageNo > 1 {
			// Page 2 only means something on the engine that gave page 1.
			return errors.New("--page needs -e: name the engine whose results you are paging through")
		}
		urls := make([]string, len(engines))
		for i, e := range engines {
			u, err := searchURL(e, q, searchPageNo)
			if err != nil {
				return err
			}
			urls[i] = u
		}
		merge := searchEngine != "" && len(engines) > 1
		if !cmd.Flag("timeout").Changed {
			// Every further engine and page read is one more page load.
			timeout += time.Duration(searchRead) * 12 * time.Second
			if merge {
				timeout += time.Duration(len(engines)-1) * 12 * time.Second
			}
		}
		return run(func(s *session) error {
			p, err := s.searchTab()
			if err != nil {
				return err
			}
			var why []string
			var got []*searchPage
			var from []string
			for i, e := range engines {
				r, blocked, err := s.searchOn(p, e, urls[i])
				switch {
				case err != nil:
					why = append(why, e+": "+err.Error())
				case blocked != "":
					why = append(why, e+": "+blocked)
				case len(r.Results) == 0:
					why = append(why, e+": no results found on the page (nothing matched, or its layout changed; 'oko read' shows it)")
				default:
					got, from = append(got, r), append(from, e)
				}
				if s.ctx.Err() != nil || len(got) > 0 && !merge {
					break
				}
				if i < len(engines)-1 {
					pause(400*time.Millisecond, 1200*time.Millisecond)
				}
			}
			if len(got) > 0 {
				for _, w := range why {
					fmt.Fprintln(stderr, "oko: skipped "+w)
				}
				r := got[0]
				if merge {
					r = mergeResults(got, from, searchMax)
				}
				if searchRead > 0 {
					if err := s.readTop(r.Results[:min(searchRead, len(r.Results))], searchReadMax); err != nil {
						return err
					}
				}
				return printSearch(p, strings.Join(from, "+"), q, r, merge)
			}
			msg := "no search results: " + strings.Join(why, "; ")
			if strings.Contains(msg, "asks to confirm") || strings.Contains(msg, "captcha") || strings.Contains(msg, "Cloudflare") {
				msg += "\n" + blockedHelp
			}
			return errors.New(msg)
		})
	},
}

func (s *session) searchTab() (*rod.Page, error) {
	if !searchNew {
		s.strict = true
		return s.page()
	}
	p, err := s.newPage("about:blank", true)
	if err != nil {
		return nil, err
	}
	s.claim(p.TargetID)
	s.setCurrent(p.TargetID)
	return p, nil
}

// mergeKey names the page a result is about. Engines that hide the address
// still show the host and the title, so those stand in for it.
func mergeKey(r searchResult) (byURL, byTitle string) {
	addr := r.URL
	if addr == "" {
		addr = strings.ReplaceAll(strings.Split(r.Shown, " ")[0], "›", "")
	}
	host := ""
	if u, err := neturl.Parse(addr); err == nil {
		host = strings.TrimPrefix(u.Hostname(), "www.")
		if r.URL != "" {
			byURL = host + strings.TrimSuffix(u.EscapedPath(), "/") + "?" + u.RawQuery
		}
	}
	t := []rune(strings.ToLower(strings.TrimRight(r.Title, " .…")))
	// Engines cut titles and add " - Site" at different points.
	return byURL, host + "|" + string(t[:min(len(t), 30)])
}

// mergeResults interleaves the engines' results by rank, joins the ones about
// the same page, and puts pages more engines agree on first.
func mergeResults(pages []*searchPage, engines []string, limit int) *searchPage {
	out := &searchPage{}
	at := map[string]int{}
	for _, p := range pages {
		out.Ads += p.Ads
		out.Consent = out.Consent || p.Consent
	}
	for rank := 0; rank < searchMax; rank++ {
		for i, p := range pages {
			if rank >= len(p.Results) {
				continue
			}
			r := p.Results[rank]
			r.Ref = "" // the tab has moved on to another engine
			byURL, byTitle := mergeKey(r)
			j, ok := at[byURL]
			if !ok || byURL == "" {
				j, ok = at[byTitle]
				// Two known, different addresses are two pages.
				if ok && byURL != "" && out.Results[j].URL != "" {
					ok = false
				}
			}
			if !ok {
				j = len(out.Results)
				out.Results = append(out.Results, r)
			} else if out.Results[j].URL == "" && r.URL != "" {
				out.Results[j].URL, out.Results[j].Opaque = r.URL, false
			}
			if !slices.Contains(out.Results[j].Engines, engines[i]) {
				out.Results[j].Engines = append(out.Results[j].Engines, engines[i])
			}
			if byURL != "" {
				at[byURL] = j
			}
			if _, taken := at[byTitle]; !taken {
				at[byTitle] = j
			}
		}
	}
	slices.SortStableFunc(out.Results, func(a, b searchResult) int { return len(b.Engines) - len(a.Engines) })
	out.Results = out.Results[:min(limit, len(out.Results))]
	return out
}

func unread(r searchResult) bool { return r.Page == nil && r.Failed == "" }

// readTop reads the results: known addresses the quick way, then the rest one by one in a tab of its own, at a reader's
// pace, and keeps the start of each page. A page that fails is reported on
// its result; the others are still read.
func (s *session) readTop(rs []searchResult, limit int) error {
	if err := s.readKnown(rs, limit); err != nil {
		return err
	}
	if !slices.ContainsFunc(rs, unread) {
		return nil
	}
	was := s.me.Tab
	p, err := s.newPage("about:blank", true)
	if err != nil {
		return err
	}
	s.claim(p.TargetID)
	s.watchDialogs(p)
	defer func() {
		_ = p.Close()
		if was != "" {
			s.setCurrent(proto.TargetTargetID(was))
		}
	}()
	all, _ := s.ctx.Deadline()
	for i := range rs {
		r := &rs[i]
		if !unread(*r) {
			continue
		}
		left := time.Until(all) - 2*time.Second
		if left < 2*time.Second {
			r.Failed = "no time left (raise --timeout)"
			continue
		}
		if i > 0 {
			pause(400*time.Millisecond, 1200*time.Millisecond)
		}
		addr := r.URL
		if addr == "" {
			addr = r.Href
		}
		pg, err := readAt(p.Timeout(min(left, 15*time.Second)), addr, limit, "none")
		if err != nil {
			r.Failed = err.Error()
			continue
		}
		r.Page = pg
		if r.URL == "" {
			r.URL, r.Opaque = pg.URL, false
		}
	}
	return nil
}

func readAt(p *rod.Page, addr string, limit int, links string) (*readResult, error) {
	if err := checkOpenURL(addr, false); err != nil {
		return nil, err
	}
	if err := load(p, func() error { return p.Navigate(addr) }); err != nil {
		return nil, err
	}
	if b := blockedReason(p); b != "" {
		return nil, errors.New("blocked: " + b)
	}
	if r, err := p.Eval(`() => (performance.getEntriesByType('navigation')[0] || {}).responseStatus || 0`); err == nil && r.Value.Int() >= 400 {
		return nil, fmt.Errorf("the site answered HTTP %d", r.Value.Int())
	}
	r, err := readHere(p, links)
	if err != nil {
		return nil, err
	}
	cutPage(r, limit)
	return r, nil
}

// readHere reads the page the tab is on.
func readHere(p *rod.Page, links string) (*readResult, error) {
	raw, err := evalJSON(p, chrome.ReadJS, map[string]any{"full": readFull, "rows": readRows, "links": links, "images": readImages})
	if err != nil {
		return nil, err
	}
	var r readResult
	return &r, json.Unmarshal(raw, &r)
}

func printSearch(p *rod.Page, engine, q string, r *searchPage, merged bool) error {
	if jsonOutput {
		for i := range r.Results {
			if !r.Results[i].Opaque {
				r.Results[i].Href = ""
			}
		}
		return printJSON(map[string]any{"engine": engine, "query": q, "page": searchPageNo, "tab": shortID(p.TargetID),
			"results": r.Results, "ads_skipped": r.Ads, "consent_dialog": r.Consent})
	}
	fmt.Fprintf(stdout, "%s: %q, page %d, %d results", engine, q, searchPageNo, len(r.Results))
	if r.Ads > 0 {
		fmt.Fprintf(stdout, " (%d ads dropped)", r.Ads)
	}
	fmt.Fprint(stdout, "\n\n")
	opaque := false
	for i, it := range r.Results {
		addr := it.URL
		if it.Opaque {
			opaque = true
			addr = it.Shown + " (address hidden)"
			if merged {
				addr = it.Shown + "\n   via " + it.Href
			}
		}
		mark := it.Ref
		if merged {
			mark = strings.Join(it.Engines, "+")
		}
		fmt.Fprintf(stdout, "%d. [%s] %s\n   %s\n", i+1, mark, oneLine(it.Title), strings.TrimSpace(addr))
		if it.Snippet != "" {
			fmt.Fprintf(stdout, "   %s\n", it.Snippet)
		}
	}
	printPages(r.Results)
	fmt.Fprintln(stdout)
	if merged {
		fmt.Fprintln(stdout, "open one: oko open <address> (a 'via' link works too)")
		return nil
	}
	click := "oko click <ref>"
	if r.Consent {
		click += " --js"
		fmt.Fprintln(stdout, "note: a cookie consent dialog covers the page; results read fine under it. Choosing in it is the user's call.")
	}
	if opaque {
		fmt.Fprintf(stdout, "note: %s hides full addresses; 'oko read --follow e2 e5' reads the results you pick and prints their addresses, '%s' opens one.\n", engine, click)
	} else {
		fmt.Fprintf(stdout, "read some: oko read --follow e2 e5; open one: oko open <address>, or '%s'\n", click)
	}
	return nil
}

// printPages prints the pages that were read, numbered as in rs.
func printPages(rs []searchResult) {
	for i, it := range rs {
		if it.Failed != "" {
			fmt.Fprintf(stdout, "\n=== %d. %s: not read: %s\n", i+1, oneLine(it.Title), oneLine(it.Failed))
		} else if it.Page != nil {
			fmt.Fprintf(stdout, "\n=== %d. %s | %s\n\n%s\n", i+1, oneLine(it.Page.Title), it.Page.URL, it.Page.Markdown)
		}
	}
}

func init() {
	f := searchCmd.Flags()
	f.StringVarP(&searchEngine, "engine", "e", "", "google, bing, ddg or brave, or several: google,bing (default: google, then bing and ddg if it is blocked)")
	f.IntVar(&searchMax, "max", 10, "result limit")
	f.IntVar(&searchPageNo, "page", 1, "results page (needs -e)")
	f.IntVar(&searchSnippet, "snippet", 240, "snippet length limit")
	f.BoolVarP(&searchNew, "new", "n", false, "search in a new background window instead of your current tab")
	f.IntVar(&searchRead, "read", 0, "also read the first N results (up to 10)")
	f.IntVar(&searchReadMax, "read-max", 3000, "characters per page with --read")
	rootCmd.AddCommand(searchCmd)
}

package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	searchAlso    []string
)

// searchAll is what -e all means, and what --also asks when no engine is named.
// Not brave: it asks for a human check on every query, passed or not.
var searchAll = []string{"google", "bing", "ddg"}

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
		if sources[engine] != nil {
			return sourceURL(engine, q, n), nil
		}
		return "", fmt.Errorf("unknown engine %q: google, bing, ddg, brave, or a source: arxiv, papers, github, hn, wiki", engine)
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
	if why := deskSays(s.prof.Name, url, true); why != "" {
		return nil, why, nil
	}
	if err := load(p, func() error { return p.Navigate(url) }); err != nil {
		return nil, "", fmt.Errorf("navigate: %w%s", err, proxyHint(s.prof, url, err))
	}
	// Results may arrive after load (DuckDuckGo renders them by script).
	for end := time.Now().Add(min(5*time.Second, timeout/4)); ; {
		if blocked = blockedReason(p); blocked != "" {
			s.noteBlocked(url, blocked, "")
			return nil, blocked, nil
		}
		if r, err = s.readResults(p, engine); err == nil && len(r.Results) > 0 || time.Now().After(end) {
			if err == nil && len(r.Results) > 0 {
				s.noteClear(url)
			}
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
		"-e google,bing (or -e all) asks the engines at the same time in tabs of their\n" +
		"own and merges the results: pages found high up, or by several, come first.\n" +
		"--also \"other words\" asks a second and third way in the same call, which finds\n" +
		"more than one long query. --read 3 also reads the first three results.\n\n" +
		"-e also takes sources with a free search of their own, asked without a browser:\n" +
		"arxiv, papers (Crossref), github (repositories), hn (Hacker News), wiki.",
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
			for _, e := range strings.Split(strings.Replace(searchEngine, "all", strings.Join(searchAll, ","), 1), ",") {
				if e = strings.TrimSpace(e); e != "" && !slices.Contains(engines, e) {
					engines = append(engines, e)
				}
			}
		} else if searchPageNo > 1 {
			// Page 2 only means something on the engine that gave page 1.
			return errors.New("--page needs -e: name the engine whose results you are paging through")
		}
		merge := searchEngine != "" && len(engines) > 1 || len(searchAlso) > 0
		web := slices.ContainsFunc(engines, func(e string) bool { return sources[e] == nil })
		if merge = merge || !web; merge {
			if searchEngine == "" {
				engines = searchAll
			}
			if len(searchAlso) > 3 {
				return errors.New("--also takes up to 3 more queries")
			}
			if searchNew {
				return errors.New("--new is for one engine: merged searches already leave your tab alone")
			}
			if !cmd.Flag("timeout").Changed {
				timeout += time.Duration(len(searchAlso)*10+searchRead*4) * time.Second
			}
			return mergedSearch(engines, append([]string{q}, searchAlso...), web || searchRead > 0)
		}
		urls := make([]string, len(engines))
		for i, e := range engines {
			u, err := searchURL(e, q, searchPageNo)
			if err != nil {
				return err
			}
			urls[i] = u
		}
		if !cmd.Flag("timeout").Changed {
			// Every further engine and page read is one more page load.
			timeout += time.Duration(searchRead) * 12 * time.Second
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
				if s.ctx.Err() != nil || len(got) > 0 {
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
				if searchRead > 0 {
					if err := s.readTop(r.Results[:min(searchRead, len(r.Results))], searchReadMax); err != nil {
						return err
					}
				}
				return printSearch(p, strings.Join(from, "+"), q, r, false)
			}
			return noResults(why)
		})
	},
}

func noResults(why []string) error {
	msg := "no search results: " + strings.Join(why, "; ")
	if strings.Contains(msg, "asks to confirm") || strings.Contains(msg, "captcha") || strings.Contains(msg, "Cloudflare") || strings.Contains(msg, "waits for the user") {
		msg += "\n" + blockedHelp + "; 'oko desk ls' lists what waits for them"
	}
	return errors.New(msg)
}

// mergedSearch asks every engine every query: engines at the same time, each
// in a tab of its own, the queries of one engine one after another.
// browser says whether any of it needs Chrome.
func mergedSearch(engines, queries []string, browser bool) error {
	urls := make([][]string, len(engines))
	for i, e := range engines {
		for _, q := range queries {
			u, err := searchURL(e, q, searchPageNo)
			if err != nil {
				return err
			}
			urls[i] = append(urls[i], u)
		}
	}
	work := func(s *session) error {
		was := s.me.Tab
		pages := make([][]*searchPage, len(engines))
		why := make([][]string, len(engines))
		var wg sync.WaitGroup
		for i, e := range engines {
			var p *rod.Page
			if sources[e] == nil {
				var err error
				if p, err = s.newPage("about:blank", true); err != nil {
					return err
				}
				s.watchDialogs(p)
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				if p != nil {
					defer func() { _ = p.Close() }()
				}
				for k, u := range urls[i] {
					if k > 0 {
						pause(400*time.Millisecond, 1200*time.Millisecond)
					}
					if p == nil && k > 0 && e == "arxiv" {
						time.Sleep(3 * time.Second) // arXiv asks for this between requests
					}
					var r *searchPage
					var blocked string
					var err error
					if p == nil {
						r, err = searchSource(s.ctx, s.prof, e, u)
					} else {
						r, blocked, err = s.searchOn(p.Timeout(20*time.Second), e, u)
					}
					switch {
					case err != nil:
						why[i] = append(why[i], e+": "+err.Error())
					case blocked != "":
						// The next query would meet the same check.
						why[i] = append(why[i], e+": "+blocked)
						return
					case len(r.Results) == 0:
						why[i] = append(why[i], fmt.Sprintf("%s: nothing found for %q", e, queries[k]))
					default:
						pages[i] = append(pages[i], r)
					}
				}
			}()
		}
		wg.Wait()
		if was != "" {
			s.setCurrent(proto.TargetTargetID(was))
		}
		var got []*searchPage
		var from, used []string
		for i, e := range engines {
			for _, w := range why[i] {
				if len(slices.Concat(pages...)) > 0 {
					fmt.Fprintln(stderr, "oko: skipped "+w)
				}
			}
			for _, r := range pages[i] {
				got, from = append(got, r), append(from, e)
			}
			if len(pages[i]) > 0 {
				used = append(used, e)
			}
		}
		if len(got) == 0 {
			return noResults(slices.Concat(why...))
		}
		r := mergeResults(got, from, searchMax)
		if searchRead > 0 {
			if err := s.readTop(r.Results[:min(searchRead, len(r.Results))], searchReadMax); err != nil {
				return err
			}
		}
		return printSearch(nil, strings.Join(used, "+"), strings.Join(queries, " | "), r, true)
	}
	if browser {
		return run(work)
	}
	p, err := chrome.Load(profileName)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return work(&session{ctx: ctx, prof: p, me: p.Session(sessionKey())})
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

// mergeResults joins the results about the same page and orders them by how
// high and how often the lists place them. engines[i] gave pages[i]; one engine
// may give several lists, one per query.
func mergeResults(pages []*searchPage, engines []string, limit int) *searchPage {
	out := &searchPage{}
	at := map[string]int{}
	var score []float64
	seen := map[[2]int]bool{} // result, list: a list counts a page once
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
				score = append(score, 0)
			} else if out.Results[j].URL == "" && r.URL != "" {
				out.Results[j].URL, out.Results[j].Opaque = r.URL, false
			}
			if !seen[[2]int{j, i}] {
				seen[[2]int{j, i}] = true
				score[j] += 1 / float64(10+rank)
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
	order := make([]int, len(score))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(score[b], score[a]) })
	sorted := make([]searchResult, 0, limit)
	for _, i := range order[:min(limit, len(order))] {
		sorted = append(sorted, out.Results[i])
	}
	out.Results = sorted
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
	if why := deskSays("", addr, false); why != "" {
		return nil, errors.New(why)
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
		v := map[string]any{"engine": engine, "query": q, "page": searchPageNo,
			"results": r.Results, "ads_skipped": r.Ads, "consent_dialog": r.Consent}
		if p != nil {
			v["tab"] = shortID(p.TargetID)
		}
		return printJSON(v)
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
	f.StringVarP(&searchEngine, "engine", "e", "", "google, bing, ddg or brave, several (google,bing) or all (default: google, then bing and ddg if it is blocked); or arxiv, papers, github, hn, wiki")
	f.StringArrayVar(&searchAlso, "also", nil, "ask this too and merge the results; up to 3 times, all engines unless -e names some")
	f.IntVar(&searchMax, "max", 10, "result limit")
	f.IntVar(&searchPageNo, "page", 1, "results page (needs -e)")
	f.IntVar(&searchSnippet, "snippet", 240, "snippet length limit")
	f.BoolVarP(&searchNew, "new", "n", false, "search in a new background window instead of your current tab")
	f.IntVar(&searchRead, "read", 0, "also read the first N results (up to 10)")
	f.IntVar(&searchReadMax, "read-max", 3000, "characters per page with --read")
	rootCmd.AddCommand(searchCmd)
}

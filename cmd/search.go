package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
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
	if err := p.Navigate(url); err != nil {
		return nil, "", fmt.Errorf("navigate: %w%s", err, proxyHint(s.prof, url, err))
	}
	_ = p.Timeout(timeout / 2).WaitLoad()
	settle(p)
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
		"for a human check or shows no results. oko never solves such checks.",
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		q := strings.TrimSpace(strings.Join(args, " "))
		if q == "" {
			return errors.New("empty query")
		}
		if searchMax < 1 || searchPageNo < 1 || searchSnippet < 1 {
			return errors.New("--max, --page and --snippet must be 1 or more")
		}
		engines := searchFallback
		if searchEngine != "" {
			engines = []string{searchEngine}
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
		return run(func(s *session) error {
			p, err := s.searchTab()
			if err != nil {
				return err
			}
			var why []string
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
					for _, w := range why {
						fmt.Fprintln(stderr, "oko: skipped "+w)
					}
					return printSearch(p, e, q, r)
				}
				if s.ctx.Err() != nil {
					break
				}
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
	p, err := s.b.Page(proto.TargetCreateTarget{URL: "about:blank", NewWindow: true, Background: true})
	if err != nil {
		return nil, err
	}
	s.claim(p.TargetID)
	s.setCurrent(p.TargetID)
	return p, nil
}

func printSearch(p *rod.Page, engine, q string, r *searchPage) error {
	if jsonOutput {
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
		}
		fmt.Fprintf(stdout, "%d. [%s] %s\n   %s\n", i+1, it.Ref, oneLine(it.Title), strings.TrimSpace(addr))
		if it.Snippet != "" {
			fmt.Fprintf(stdout, "   %s\n", it.Snippet)
		}
	}
	fmt.Fprintln(stdout)
	click := "oko click <ref>"
	if r.Consent {
		click += " --js"
		fmt.Fprintln(stdout, "note: a cookie consent dialog covers the page; results read fine under it. Choosing in it is the user's call.")
	}
	if opaque {
		fmt.Fprintf(stdout, "note: %s hides full addresses; '%s' opens a result and prints where it leads.\n", engine, click)
	} else {
		fmt.Fprintf(stdout, "open one: oko open <address>, or '%s'\n", click)
	}
	return nil
}

func init() {
	f := searchCmd.Flags()
	f.StringVarP(&searchEngine, "engine", "e", "", "google, bing, ddg or brave (default: google, then bing and ddg if it is blocked)")
	f.IntVar(&searchMax, "max", 10, "result limit")
	f.IntVar(&searchPageNo, "page", 1, "results page (needs -e)")
	f.IntVar(&searchSnippet, "snippet", 240, "snippet length limit")
	f.BoolVarP(&searchNew, "new", "n", false, "search in a new background window instead of your current tab")
	rootCmd.AddCommand(searchCmd)
}

package e2e

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestSearch(t *testing.T) {
	t.Setenv("OKO_SEARCH_TEST_BASE", base)
	t.Setenv("OKO_SESSION", "search")

	g := oko(t, "search", "quiet", "keyboard")
	must(t, g, `google: "quiet keyboard"`, "1 ads dropped", "First result", "https://one.example › page (address hidden)",
		"First snippet.", "Second result", "consent dialog covers")
	mustNot(t, g, "Buy now", "Translate this page")
	// The results stay open in the tab: click one under the dialog, go back.
	var r string
	for _, l := range strings.Split(g, "\n") {
		if strings.Contains(l, "Second result") {
			r = l[strings.Index(l, "[")+1 : strings.Index(l, "]")]
		}
	}
	must(t, oko(t, "click", r, "--js"), "serp-target.html")
	back := oko(t, "back")
	must(t, back, "serp-google.html")
	mustNot(t, back, "CONSENT CLICKED")

	b := oko(t, "search", "-e", "bing", "--json", "x")
	must(t, b, "https://example.com/a?b=c&d=e", `"ads_skipped": 1`)
	mustNot(t, b, "Same page again", "Sponsored")
	must(t, oko(t, "read"), "https://example.com/a?b=c&d=e")

	must(t, oko(t, "search", "-e", "ddg", "x"), "Late result", "Rendered by script.")
	must(t, oko(t, "!", "search", "-e", "brave", "x"), "shows a captcha", "does not solve human checks")
	must(t, oko(t, "open", base+"/serp-brave.html"), "blocked: the page shows a captcha")
	mustNot(t, oko(t, "open", base+"/article.html"), "blocked:")

	must(t, oko(t, "!", "search", "--page", "2", "x"), "needs -e")
	must(t, oko(t, "!", "search", "-e", "altavista", "x"), "unknown engine")
	oko(t, "close")
}

func TestSearchSeveralWays(t *testing.T) {
	t.Setenv("OKO_SEARCH_TEST_BASE", base)
	t.Setenv("OKO_SESSION", "ways")
	oko(t, "open", base+"/article.html")
	r := oko(t, "search", "quiet keyboard", "--also", "split keyboard", "--timeout", "40")
	must(t, r, `google+bing+ddg: "quiet keyboard | split keyboard"`, "Decoded result", "Late result")
	if n := strings.Count(r, "Decoded result"); n != 1 {
		t.Fatalf("one page listed %d times:\n%s", n, r)
	}
	if tabs := oko(t, "tabs"); strings.Count(tabs, "  you  ") != 1 || !strings.Contains(tabs, "article.html") {
		t.Fatalf("tabs after a merged search:\n%s", tabs)
	}
	// brave asks for a human check; the others still answer.
	must(t, oko(t, "search", "-e", "bing,brave", "x"), "skipped brave: the page shows a captcha", "Decoded result")
	must(t, oko(t, "!", "search", "x", "--also", "a", "--also", "b", "--also", "c", "--also", "d"), "up to 3")
	oko(t, "close")
}

// Sources answer without a browser: this profile has none running.
func TestSearchSources(t *testing.T) {
	t.Setenv("OKO_SEARCH_TEST_BASE", base)
	t.Setenv("OKO_PROFILE", "sources")
	r := oko(t, "search", "-e", "arxiv,github,wiki,hn,papers", "quiet keyboard")
	must(t, r, "[arxiv] Quiet Keyboards", "https://arxiv.org/abs/2601.00001v1", "2026-01-02 · We press keys.",
		"[github] someone/quiet", "7 stars, last push 2026-02-03", "https://en.wikipedia.org/wiki/Quiet_keyboard%3F", "Quiet & small",
		"https://news.ycombinator.com/item?id=42", "3 points, 5 comments", "On quiet keys", "https://doi.org/10.1/x", "Doe et al.")
	mustNot(t, r, "javascript:", "untitled", "started chrome")
	must(t, oko(t, "status"), "sources: stopped")
}

func TestSearchFallsBack(t *testing.T) {
	// google's page has no results there, so bing answers.
	srv := serve("localhost", redirectSerp(base))
	t.Setenv("OKO_SEARCH_TEST_BASE", srv)
	t.Setenv("OKO_SESSION", "search-fallback")
	out := oko(t, "search", "--timeout", "30", url.QueryEscape("x"))
	must(t, out, "skipped google", `bing: "x"`, "Decoded result")
	oko(t, "close")
}

func TestVersionAndPlainSeconds(t *testing.T) {
	must(t, oko(t, "version"), "oko version")
	must(t, oko(t, "!", "tabs", "--timeout", "soon"), "invalid")
}

// redirectSerp serves an empty Google page and sends the rest to base.
func redirectSerp(base string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/serp-google.html" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<title>nothing</title><p>nothing here"))
			return
		}
		http.Redirect(w, r, base+r.URL.String(), http.StatusFound)
	})
}

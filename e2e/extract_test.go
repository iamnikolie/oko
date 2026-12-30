package e2e

import (
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExtract(t *testing.T) {
	t.Setenv("OKO_SESSION", "extract")
	oko(t, "open", base+"/extract.html")
	goods := oko(t, "extract", "#goods")
	must(t, goods, "3 items", "title: Red kettle | url: "+base+"/p/1 | price: $19.90 | date: 2026-12-01", "price: 1 250 zł", "price: €7")
	mustNot(t, goods, "Hidden", "Home page")
	// With no target the table with column names wins; equal rows both stay.
	auto := oko(t, "extract")
	must(t, auto, "City: ▲Kyiv | People: 2 950 000 | url: "+base+"/kyiv")
	if strings.Count(auto, "Lviv") != 2 {
		t.Fatalf("equal rows were merged:\n%s", auto)
	}
	must(t, oko(t, "extract", "#goods > li", "-f", "name=h3", "-f", "link=h3 a@href", "--match", "blue", "--csv"),
		"name,link\nBlue kettle,"+base+"/p/2")
	must(t, oko(t, "extract", "#goods", "--max", "2", "--json"), `"incomplete": "stopped at --max 2"`)
	must(t, oko(t, "!", "extract", "#nothing"), "no repeated items")
	must(t, oko(t, "!", "extract", "#goods", "-f", "broken"), "name=selector")
	must(t, oko(t, "!", "extract", "li["), "invalid CSS")

	oko(t, "open", base+"/extract-lazy.html")
	all := oko(t, "extract", "article", "--scroll", "--max", "200", "--timeout", "60")
	must(t, all, "100 items", "Row number 0", "Row number 99")
	mustNot(t, all, "stopped")
	oko(t, "close")
}

func TestOpenWaitsForData(t *testing.T) {
	t.Setenv("OKO_SESSION", "late")
	files := http.FileServer(http.Dir("testdata"))
	srv := serve("localhost", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			time.Sleep(1200 * time.Millisecond)
			_, _ = w.Write([]byte("Data arrived"))
			return
		}
		files.ServeHTTP(w, r)
	}))
	oko(t, "open", srv+"/late.html")
	// The DOM was quiet while the request ran; open waited for it anyway.
	must(t, oko(t, "text"), "Data arrived")
	must(t, oko(t, "text", "--wait", "#very-late"), "Second wave")
	must(t, oko(t, "open", srv+"/late.html", "--wait-text", "second wave"), "Late data")
	must(t, oko(t, "!", "read", "--wait", "#never", "--timeout", "2"), "#never not present")
	oko(t, "close")
}

func TestSearchMergeAndRead(t *testing.T) {
	t.Setenv("OKO_SEARCH_TEST_BASE", base)
	t.Setenv("OKO_SESSION", "merge")
	must(t, oko(t, "search", "-e", "google,bing,ddg", "x"), "google+bing+ddg:", "[google] Second result", "[bing] Decoded result", "[ddg] Late result")
	must(t, oko(t, "search", "-e", "google", "--read", "2", "x"), "not read: the site answered HTTP 404", "Landed.")
	// The reading tab is gone and the session is back on the results.
	if tabs := oko(t, "tabs"); strings.Count(tabs, "  you  ") != 1 || !strings.Contains(tabs, "serp-google") {
		t.Fatalf("a tab was left behind:\n%s", tabs)
	}
	must(t, oko(t, "!", "search", "--read", "50", "x"), "0 to 10")
	oko(t, "close")
}

func TestPartialTextTarget(t *testing.T) {
	t.Setenv("OKO_SESSION", "partial")
	oko(t, "open", base+"/late.html")
	// Plain text that only contains the words is a match too.
	must(t, oko(t, "wait", "text=page not"), "ok") // "404 page not found"
	must(t, oko(t, "!", "wait", "--gone", "text=page not", "--timeout", "1"), "timed out")
	oko(t, "close")
}

func TestReadHints(t *testing.T) {
	t.Setenv("OKO_SESSION", "hints")
	oko(t, "open", base+"/hints.html")
	must(t, oko(t, "read"), "note: tabs whose content is not shown here: Electrical", "collapsed sections: Warranty", "screens long", "still be loading")
	oko(t, "open", base+"/article.html")
	mustNot(t, oko(t, "read"), "note:")
	oko(t, "close")
}

func TestReadCollapsedSections(t *testing.T) {
	t.Setenv("OKO_SESSION", "faq")
	oko(t, "open", base+"/faq.html")
	r := oko(t, "read")
	must(t, r, "## Who can use it?", "Owners of a house.", "- each spouse separately", "**Nested question**", "Nested answer.",
		"**What is the limit?**", "At most 53 000.", "### No id here", "Sibling answer.", "**Already open**", "Open answer.",
		"note: 4 section(s)", "collapsed sections: Site menu, Loads later")
	mustNot(t, r, "Never shown text", "Menu link", "Plain hidden text", "Tab text", "Card 1")
	must(t, r, "Body next to its cards.")
	oko(t, "close")
}

func TestReadFindsTheArticle(t *testing.T) {
	t.Setenv("OKO_SESSION", "newsletter")
	oko(t, "open", base+"/newsletter.html")
	r := oko(t, "read")
	must(t, r, "# Scaling notes", "must survive its class name", "A reader comment.")
	mustNot(t, r, "mailing list")
	oko(t, "open", base+"/behind-dialog.html")
	r = oko(t, "read")
	must(t, r, "Phone 22 694 74 74.")
	mustNot(t, r, "Decorative", "cookies")
	oko(t, "open", base+"/beside-main.html")
	r = oko(t, "read")
	must(t, r, "# Real story", "outside the main element")
	mustNot(t, r, "Join our list")
	oko(t, "close")
}

func TestReadFollow(t *testing.T) {
	t.Setenv("OKO_SESSION", "follow")
	oko(t, "open", base+"/article.html")
	must(t, oko(t, "!", "read", "--follow", "h1"), "not a link")
	oko(t, "open", base+"/links.html")
	r := oko(t, "read", "--follow", "text=The FAQ page", "text=Gone page")
	must(t, r, "=== 1. FAQ | "+base+"/faq.html", "At most 53 000.", "=== 2. Gone page: not read: the site answered HTTP 404")
	if tabs := oko(t, "tabs"); strings.Count(tabs, "  you  ") != 1 || !strings.Contains(tabs, "links.html") {
		t.Fatalf("a tab was left behind or the page moved:\n%s", tabs)
	}
	must(t, oko(t, "!", "read", "--follow"), "1 to 10")
	must(t, oko(t, "!", "read", "--follow", "text=Gone page"), "none of the links")
	oko(t, "close")
}

func TestSessionsStartingTogetherGetOwnTabs(t *testing.T) {
	const n = 6
	// A fresh browser has one blank tab nobody owns: that is the one they raced for.
	t.Setenv("OKO_PROFILE", "race")
	oko(t, "up", "--headless")
	defer oko(t, "down")
	var wg sync.WaitGroup
	outs := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, _ := exec.Command(bin, "--session", fmt.Sprintf("race-%d", i), "open", fmt.Sprintf("%s/form.html?n=%d", base, i)).CombinedOutput()
			outs[i] = string(b)
		}()
	}
	wg.Wait()
	for i := range n {
		id := fmt.Sprintf("race-%d", i)
		if got := strings.TrimSpace(oko(t, "--session", id, "eval", "location.search")); got != fmt.Sprintf("?n=%d", i) {
			t.Errorf("%s is on %s; open said:\n%s", id, got, outs[i])
		}
		oko(t, "--session", id, "close")
	}
}

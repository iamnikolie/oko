package e2e

import (
	"strings"
	"testing"
)

// The read-*.html pages are invented, but shaped like real ones that a quick
// read got wrong: docs without <p>, a forum in a layout table, an app shell.
func TestReadAddresses(t *testing.T) {
	t.Setenv("OKO_SESSION", "addresses")
	oko(t, "open", base+"/article.html")
	r := oko(t, "read", base+"/read-docs.html", base+"/read-forum.html", base+"/read-table.html", base+"/read-shell.html", base+"/read-skeleton.html", base+"/no-such-page", "--max", "0")
	must(t, r,
		"=== 1. Relay docs | "+base+"/read-docs.html | download", "Set the queue size", "relay init --size 40", "Option 19 changes", "[Continue with the deployment guide](/guide/next)",
		"=== 2. Boat forum | "+base+"/read-forum.html | download", "Reply 0:", "Reply 29:",
		"=== 3. Ledger | "+base+"/read-table.html | download", "| Ledger 44 | 1844 | 308 |",
		"/read-shell.html | tab", "Pilot boat leaves", // filled in 1.5 s after load
		"/read-skeleton.html | tab", "Shelf nine holds 412 crates.",
		"=== 6. "+base+"/no-such-page: not read: the site answered HTTP 404",
		"comments, live numbers and charts may be missing",
	)
	mustNot(t, r, "Menu entry")
	// The session is still on its own page and no tab is left behind.
	if tabs := oko(t, "tabs"); strings.Count(tabs, "  you  ") != 1 || !strings.Contains(tabs, "article.html") {
		t.Fatalf("tabs after reading addresses:\n%s", tabs)
	}
	must(t, oko(t, "read", "--browser", base+"/read-docs.html"), "| tab", "Set the queue size")
	must(t, oko(t, "!", "read", base+"/article.html", "file:///etc/hosts"), "not an http(s) address")
	must(t, oko(t, "!", "read", "--browser"), "goes with addresses")
	must(t, oko(t, "!", "read", base+"/no-such-page"), "none of the pages")
	oko(t, "close")
}

// A downloaded page is only text: nothing in it runs.
func TestReadAddressIsInert(t *testing.T) {
	t.Setenv("OKO_SESSION", "inert")
	r := oko(t, "read", base+"/read-hostile.html")
	must(t, r, "=== 1. Safe |", "| download", "# Plain notes", "ordinary text")
	mustNot(t, r, "replaced by script", "gone", "Agents need a better web")
}

package e2e

import (
	"fmt"
	"strings"
	"testing"
)

// TestExtensionOpenKeepsTab: 'open' on the same site keeps a handed-over tab
// under its id, also when Chrome lists no target for the tab while its page
// is swapped in the navigation; once oko lets go of the tab, a command that
// names it says why instead of a raw CDP error.
func TestExtensionOpenKeepsTab(t *testing.T) {
	h, _, tab, _ := pairedExtension(t)
	id := ""
	for _, l := range strings.Split(oko(t, "-p", "mine", "tabs"), "\n") {
		if strings.Contains(l, "form.html") {
			id = strings.Fields(strings.TrimPrefix(strings.TrimSpace(l), "*"))[0]
		}
	}
	if id == "" {
		t.Fatal("handed tab not listed")
	}
	// Play Chrome's gap: while hide is on, the tab has no target in
	// chrome.debugger.getTargets.
	h.mustJS(fmt.Sprintf(`(() => { const real = chrome.debugger.getTargets.bind(chrome.debugger); globalThis.hide = false;
		chrome.debugger.getTargets = async () => (await real()).filter((x) => !(globalThis.hide && x.tabId === %d)); return 1 })()`, tab))
	for i := 1; i <= 10; i++ {
		h.mustJS("globalThis.hide = true")
		out := oko(t, "-p", "mine", "--tab", id, "open", fmt.Sprintf("%s/form.html?q=%d", base, i))
		must(t, out, id+"  Form", fmt.Sprintf("form.html?q=%d", i))
		must(t, oko(t, "-p", "mine", "--tab", id, "eval", "location.search"), fmt.Sprintf("?q=%d", i))
		h.mustJS("globalThis.hide = false")
	}
	must(t, oko(t, "-p", "mine", "tabs"), id, "form.html?q=10")

	// The page itself goes to another site: oko lets go, and says why.
	if _, err := h.pageJS("form.html?q=10", fmt.Sprintf("location.href = %q", alt+"/article.html")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return strings.Contains(oko(t, "ext", "status"), "tabs handed to oko: none") })
	out := oko(t, "!", "-p", "mine", "--tab", id, "snap")
	must(t, out, "tab "+id+" is no longer handed to oko: it left "+strings.TrimPrefix(base, "http://")+" for "+strings.TrimPrefix(alt, "http://"))
	mustNot(t, out, "No target with given id")
	must(t, oko(t, "ext", "status"), "let go of lately:", id+"  it left")
}

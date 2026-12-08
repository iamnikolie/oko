package e2e

import "testing"

func TestReadArticle(t *testing.T) {
	oko(t, "open", base+"/article.html")
	r := oko(t, "read")
	must(t, r,
		"| main -->",
		"# Agents need a better web",
		"By Ann, Bob and Cy",  // prose split across elements
		"**first**",           // emphasis kept
		"**Site** new | past", // CSS margin separates inline words
		"**AI**-powered",      // no gap, no space
		"[long external link title here](https://example.com/x?id=7)", // tracking param dropped
		"| WebKit | Active | Apple |", "| Blink | Active | Google |",  // rowspan expanded
		"```go", "- one",
		"related cards omitted",
	)
	mustNot(t, r, "Home", "Copyright footer", "Subscribe", "Cookie banner", "[3]", "More 1")
	must(t, oko(t, "read", "--full"), "Copyright footer")
}

func TestReadCards(t *testing.T) {
	oko(t, "open", base+"/cards.html")
	r := oko(t, "read")
	must(t, r,
		"- [Go Engineer](/jobs/1) · Acme · Warsaw · 2 days ago", // role=list of divs + overlay link folded in
		"Orders pending · 1", // stat tile compacted
	)
}

// Whatever a page prints reaches the terminal without control characters:
// escape sequences are the page's way to repaint the agent's screen.
func TestPageTextHasNoControlChars(t *testing.T) {
	oko(t, "open", base+"/escape.html")
	for name, out := range map[string]string{
		"eval title": oko(t, "eval", "document.title"),
		"eval text":  oko(t, "eval", "document.getElementById('p').textContent"),
		"text":       oko(t, "text"),
		"html":       oko(t, "html", "#p"),
		"read":       oko(t, "read"),
		"snap":       oko(t, "snap", "--text"),
		"tabs":       oko(t, "tabs"),
		"console":    oko(t, "console"),
	} {
		for _, r := range out {
			if r == 0x1b || r == 0x07 || (r < 0x20 && r != '\n' && r != '\t') || (r >= 0x7f && r <= 0x9f) {
				t.Fatalf("%s: control char %q in output:\n%q", name, r, out)
			}
		}
	}
	// Text stays readable around the stripped sequences.
	must(t, oko(t, "eval", "document.title"), "red", "end")
	must(t, oko(t, "console"), "logREDEND")
	must(t, oko(t, "text", "#p"), "AspoofB")
}

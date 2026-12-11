package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapFillClick(t *testing.T) {
	oko(t, "open", base+"/form.html")
	s := oko(t, "snap")
	must(t, s, `textbox "Email"`, `combobox = "Free"`, `checkbox "I agree" unchecked`, `(in: Invoice 2)`)

	oko(t, "fill", ref(t, s, `textbox "Email"`), "me@x.io")
	oko(t, "fill", ref(t, s, "combobox"), "Pro")
	oko(t, "fill", ref(t, s, `checkbox "I agree"`), "true")
	oko(t, "fill", ref(t, s, `textbox "Notes"`), "hello")
	oko(t, "click", ref(t, s, `button "Send"`))
	must(t, oko(t, "text", "#out"), "sent me@x.io p true")

	// the second Delete is addressed through its row
	var del string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, `button "Delete"`) && strings.Contains(l, "Invoice 2") {
			del = l[1:strings.Index(l, "]")]
		}
	}
	oko(t, "click", del)
	must(t, oko(t, "eval", "[...document.querySelectorAll('td button')].map(b=>b.textContent).join(',')"), "Delete,gone2")
}

func TestStaleRefAfterReload(t *testing.T) {
	oko(t, "open", base+"/form.html")
	s := oko(t, "snap")
	r := ref(t, s, `button "Send"`)
	oko(t, "reload")
	must(t, oko(t, "!", "click", r), "not on the page any more")
	s2 := oko(t, "snap")
	if ref(t, s2, `button "Send"`) == r {
		t.Fatal("ref number reused after reload")
	}
}

func TestDialogAutoAnswer(t *testing.T) {
	oko(t, "open", base+"/form.html")
	must(t, oko(t, "click", "text=Confirm me"), `dialog confirm "sure?" → accepted`)
	must(t, oko(t, "--dialog", "dismiss", "click", "text=confirmed"), "dismissed")
	must(t, oko(t, "text", "body"), "declined")
}

func TestNewTabFollowed(t *testing.T) {
	oko(t, "open", base+"/form.html")
	out := oko(t, "click", "text=Blank")
	must(t, out, "new tab", "Article")
	oko(t, "close")
}

func TestConsoleHistoryAndNet(t *testing.T) {
	oko(t, "open", base+"/form.html")
	c := oko(t, "console")
	must(t, c, `boot {"a":1}`, "careful", "Error: boom")
	must(t, oko(t, "net", "--failed"), "404", "/missing.json")
}

func TestEvalForms(t *testing.T) {
	oko(t, "open", base+"/form.html")
	must(t, oko(t, "eval", "document.title"), "Form")
	must(t, oko(t, "eval", "(()=>{return [1,'<b>']})()"), `"<b>"`)
	must(t, oko(t, "eval", "async () => 6*7"), "42")
	must(t, oko(t, "eval", "el => el.placeholder", "--on", "#email"), "you@x.com")
	must(t, oko(t, "eval", "document.querySelector('h1')"), "<h1>Orders</h1>")
}

func TestShot(t *testing.T) {
	oko(t, "open", base+"/form.html")
	p := strings.TrimSpace(oko(t, "shot", "h1"))
	st, err := os.Stat(p)
	if err != nil || st.Size() < 500 {
		t.Fatalf("bad screenshot %s: %v", p, err)
	}
}

func TestViewportMobile(t *testing.T) {
	oko(t, "open", base+"/form.html")
	must(t, oko(t, "viewport", "390x844", "--mobile"), "390x844")
	must(t, oko(t, "eval", "screen.width + 'x' + screen.height"), "390x844")
	oko(t, "viewport", "reset")
}

func TestWindow(t *testing.T) {
	oko(t, "open", base+"/form.html")
	must(t, oko(t, "window", "1100x700", "--at", "30,40"), "window normal 1100x700 at 30,40")
	must(t, oko(t, "window", "max"), "window maximized")
	must(t, oko(t, "window", "fullscreen"), "window fullscreen")
	must(t, oko(t, "window", "normal"), "window normal 1100x700 at 30,40")
	must(t, oko(t, "!", "window", "max", "--at", "0,0"), "only works with a normal window")
}

// A hidden tab never runs animation frames; clicks must not wait for one.
func TestClickInHiddenTab(t *testing.T) {
	oko(t, "open", base+"/form.html")              // the default session's tab stays visible
	as(t, "hidden-tab", "open", base+"/pick.html") // a fresh tab, in its own window
	must(t, as(t, "hidden-tab", "eval", "document.visibilityState"), "visible")
	as(t, "hidden-tab", "window", "min") // hide it
	must(t, as(t, "hidden-tab", "eval", "document.visibilityState"), "hidden")
	as(t, "hidden-tab", "--timeout", "8s", "click", "text=Details")
	must(t, as(t, "hidden-tab", "eval", "document.title"), "clicked")
	as(t, "hidden-tab", "--timeout", "8s", "hover", "text=Refund")
	as(t, "hidden-tab", "close")
}

func TestClickAt(t *testing.T) {
	oko(t, "open", base+"/canvas.html")
	oko(t, "click", "#c", "--at", "0.25,0.75")
	must(t, oko(t, "eval", "document.title"), "0.25,0.75")
	oko(t, "--human", "click", "#c", "--at", "0.8,0.2")
	must(t, oko(t, "eval", "document.title"), "0.80,0.20")
}

// open takes http(s) and about:blank; file: needs --allow-file; the rest
// (javascript:, data:, chrome:…) is refused before the browser sees it.
func TestOpenSchemeAllowList(t *testing.T) {
	for _, u := range []string{"javascript:alert(1)", "data:text/html,hi", "chrome://settings", "view-source:http://localhost/", "file:///etc/hosts"} {
		must(t, oko(t, "!", "open", u), "not allowed")
	}
	must(t, oko(t, "open", "about:blank"), "about:blank")
	must(t, oko(t, "open", base+"/form.html"), "/form.html")
	file := filepath.Join(t.TempDir(), "f.html")
	if err := os.WriteFile(file, []byte("<title>F</title>"), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, oko(t, "open", "--allow-file", "file://"+file), "F")
	oko(t, "open", base+"/form.html")
}

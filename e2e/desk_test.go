package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestDesk walks the whole way: a page asks for a human check, it lands on the
// desk, the person opens it from the page, passes it, and the waiting agent
// goes on.
func TestDesk(t *testing.T) {
	t.Setenv("OKO_DESK", "1")
	t.Setenv("OKO_SESSION", "desk-agent")
	var passed atomic.Bool
	wall := serve("localhost", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if passed.Load() {
			fmt.Fprint(w, "<title>In</title><p>The article itself.</p>")
			return
		}
		fmt.Fprint(w, `<title>Check</title><iframe src="/x?hcaptcha.com" width=320 height=400></iframe><script>setTimeout(() => location.reload(), 800)</script>`)
	}))
	out := oko(t, "open", wall+"/a")
	must(t, out, "blocked: the page shows a captcha", "on the user's desk as ")
	id := regexp.MustCompile(`desk as (\w+)`).FindStringSubmatch(out)[1]
	// Meeting it again is the same line, not a second one.
	oko(t, "open", wall+"/b")
	if ls := oko(t, "desk", "ls"); strings.Count(ls, "localhost") != 1 || !strings.Contains(ls, "met 2×") {
		t.Fatalf("desk:\n%s", ls)
	}

	link := strings.TrimSpace(oko(t, "desk"))
	host := link[:strings.Index(link, "/in?")]
	code := func(method, url, origin string) int {
		req, _ := http.NewRequest(method, url, strings.NewReader(`{"id":"`+id+`","do":"skip"}`))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return res.StatusCode
	}
	for _, c := range [][3]string{{"GET", host + "/", ""}, {"GET", host + "/list", ""}, {"POST", host + "/act", host}, {"POST", host + "/ticket", ""}, {"GET", host + "/in?t=x", ""}} {
		if got := code(c[0], c[1], c[2]); got != http.StatusForbidden {
			t.Errorf("%s %s without the cookie: %d", c[0], c[1], got)
		}
	}

	wait := exec.Command(bin, "desk", "wait", id, "--timeout", "30s")
	wait.Env = os.Environ()
	var waited strings.Builder
	wait.Stdout, wait.Stderr = &waited, &waited
	if err := wait.Start(); err != nil {
		t.Fatal(err)
	}

	person := "--session=person"
	oko(t, person, "open", "--new", link)
	oko(t, person, "wait", "--text", "An agent stands still")
	must(t, oko(t, person, "text"), "Waiting for you: 1", "localhost", "met 2×")
	if got := code("GET", link, ""); got != http.StatusForbidden {
		t.Errorf("the link opened twice: %d", got)
	}
	// A page of another origin cannot press the buttons, cookie or not.
	must(t, oko(t, person, "eval", `async () => (await fetch('/act', {method: 'POST', body: '{"do":"nonsense"}'})).status`), "409")
	oko(t, person, "click", "text=Open")
	oko(t, person, "wait", "--text", "Open in the oko window")
	time.Sleep(time.Second)
	passed.Store(true)
	if err := wait.Wait(); err != nil {
		t.Fatalf("wait: %v\n%s", err, waited.String())
	}
	must(t, waited.String(), "solved")
	oko(t, person, "wait", "--text", "Nothing waits for you")

	// A site that asks again right after is not worth the person's time.
	passed.Store(false)
	must(t, oko(t, "open", wall+"/a"), "asks again although the user has just passed")
	must(t, oko(t, "desk", "ls"), "nothing waits")
	passed.Store(true)
	oko(t, "open", wall+"/a")

	// A question with answers.
	ask := oko(t, "desk", "ask", "Which account?", "--option", "Work", "--option", "Home")
	id = strings.Fields(ask)[0]
	oko(t, person, "wait", "--text", "Which account?")
	oko(t, person, "click", "text=Home")
	must(t, oko(t, "desk", "wait", id), "solved: Home")

	// "Never" keeps every way in closed until the user allows the site again.
	oko(t, "desk", "ask", "Sign in, please")
	oko(t, person, "wait", "--text", "Sign in, please")
	oko(t, person, "click", "text=Never use this site")
	oko(t, person, "wait", "--text", "Agents stay away from")
	must(t, oko(t, "!", "open", wall+"/a"), "told agents not to use localhost")
	must(t, oko(t, "!", "read", wall+"/a"), "told agents not to use localhost")
	must(t, oko(t, "desk", "allow", "localhost"), "allowed")
	must(t, oko(t, "open", wall+"/a"), "In")
	oko(t, person, "close")
	oko(t, "close")
}

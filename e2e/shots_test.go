package e2e

import (
	"fmt"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// loginSite knows a visitor by a session cookie, a lasting cookie,
// localStorage and sessionStorage, and says in the title which it saw.
func loginSite() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sess", Value: "1", Path: "/", HttpOnly: true})
		http.SetCookie(w, &http.Cookie{Name: "keep", Value: "1", Path: "/", MaxAge: 3600, HttpOnly: true})
		fmt.Fprint(w, `<title>in</title><script>localStorage.tok = 'L'; sessionStorage.tok = 'S'</script>`)
	})
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		got := ""
		for _, n := range []string{"sess", "keep"} {
			if _, err := r.Cookie(n); err == nil {
				got += n + " "
			}
		}
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/gone" {
			w.WriteHeader(404)
		}
		fmt.Fprintf(w, `<meta name="viewport" content="width=device-width"><body style="height:3000px"><script>
			document.title = '%s' + (localStorage.tok || '-') + (sessionStorage.tok || '-') + ' w' + innerWidth</script>`, got)
	})
	return m
}

func pngSize(t *testing.T, path string) (int, int) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := png.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	return c.Width, c.Height
}

func noCameras(t *testing.T) {
	t.Helper()
	if left, _ := os.ReadDir(filepath.Join(home, "camera")); len(left) > 0 {
		t.Fatalf("a copy of the logins was left behind: %v", left)
	}
}

func TestShotAddresses(t *testing.T) {
	site := serve("localhost", loginSite())
	p := []string{"-p", "shots", "--session", "shooter"}
	with := func(args ...string) []string { return append(append([]string{}, p...), args...) }
	defer oko(t, "-p", "shots", "down")
	oko(t, with("up", "--headless")...)
	oko(t, with("open", site+"/login")...)
	before := oko(t, with("tabs")...)

	// Logged in like the profile, each width laid out afresh.
	dir := t.TempDir()
	out := oko(t, with("shot", site+"/a", site+"/gone", "--widths", "1440,390", "-o", dir)...)
	if n := strings.Count(out, "sess keep LS"); n != 4 {
		t.Fatalf("%d of 4 shots logged in:\n%s", n, out)
	}
	must(t, out, "w1440", "w390", "HTTP 404")
	shots, _ := filepath.Glob(filepath.Join(dir, "*-a-*.png"))
	if len(shots) != 2 {
		t.Fatalf("files: %v", shots)
	}
	for _, s := range shots {
		w, h := pngSize(t, s)
		if strings.HasSuffix(s, "-1440.png") && (w != 1440 || h != 900) || strings.HasSuffix(s, "-390.png") && (w != 780 || h != 1688) {
			t.Fatalf("%s is %dx%d", s, w, h)
		}
	}
	if after := oko(t, with("tabs")...); after != before {
		t.Fatalf("the caller's tabs changed:\n%s\n%s", before, after)
	}
	noCameras(t)

	out = oko(t, with("shot", site+"/a", "--full", "-o", dir)...)
	if _, h := pngSize(t, strings.Fields(out)[0]); h < 3000 {
		t.Fatalf("--full is %d high", h)
	}

	// One address failing leaves the others.
	out = oko(t, append([]string{"!"}, with("shot", site+"/a", "http://localhost:1/", "-o", dir)...)...)
	must(t, out, "sess keep LS", "not shot", "1 of 2 not shot")

	// With the browser closed the logins come from disk, and it stays closed.
	oko(t, with("down")...)
	out = oko(t, with("shot", site+"/a", "-o", dir)...)
	must(t, out, "keep L- w1440")
	mustNot(t, out, "sess")
	must(t, oko(t, with("status")...), "profile shots: stopped")
	noCameras(t)
}

// An interrupted shot takes its copy of the logins with it, and one that was
// killed is cleaned up by the next.
func TestShotInterrupted(t *testing.T) {
	slow := serve("localhost", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(20 * time.Second) }))
	start := func() *exec.Cmd {
		c := exec.Command(bin, "-p", "shots-int", "shot", slow+"/")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool {
			m, _ := filepath.Glob(filepath.Join(home, "camera", "*", "chrome", "DevToolsActivePort"))
			return len(m) > 0
		})
		return c
	}
	c := start()
	_ = c.Process.Signal(os.Interrupt)
	_ = c.Wait()
	noCameras(t)

	c = start()
	_ = c.Process.Kill()
	_ = c.Wait()
	oko(t, "-p", "shots-int", "shot", base+"/article.html", "-o", t.TempDir())
	noCameras(t)
}

// Parallel jobs under invented session names share one agent's windows.
func TestWindowLimit(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-many")
	t.Setenv("OKO_MAX_WINDOWS", "3")
	p := []string{"-p", "many"}
	with := func(args ...string) []string { return append(append([]string{}, p...), args...) }
	defer oko(t, with("down")...)
	oko(t, with("up", "--headless")...)

	var wg sync.WaitGroup
	var mu sync.Mutex
	opened, refused := 0, 0
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := exec.Command(bin, with("--session", fmt.Sprintf("job%d", i), "open", base+"/form.html")...).CombinedOutput()
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				opened++
			} else if strings.Contains(string(out), "already has 3 windows") {
				refused++
			} else {
				t.Errorf("job%d: %s", i, out)
			}
		}()
	}
	wg.Wait()
	if opened != 3 || refused != 3 {
		t.Fatalf("opened %d, refused %d", opened, refused)
	}
	must(t, oko(t, append([]string{"!"}, with("open", base+"/form.html", "--new")...)...), "oko shot <url>")
	// Reading and another agent are not held up.
	must(t, oko(t, with("read", base+"/article.html")...), "Agents need a better web")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-other")
	oko(t, with("open", base+"/form.html", "--new")...)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-many")
	oko(t, with("done")...)
	oko(t, with("open", base+"/form.html", "--new")...)
}

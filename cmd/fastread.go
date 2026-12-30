package cmd

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	neturl "net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/iamnikolie/oko/internal/chrome"
)

const (
	fastLoads  = 10 // pages downloaded at once
	liveTabs   = 4  // pages open in tabs at once
	maxFastDoc = 8 << 20
)

// urlRead is one address read by 'oko read <url>...'.
type urlRead struct {
	Asked string `json:"asked"`
	// Via is "download" (the page's own HTML, scripts not run) or "tab".
	Via string `json:"via,omitempty"`
	// Why says what sent the page to a tab.
	Why    string      `json:"why,omitempty"`
	Page   *readResult `json:"page,omitempty"`
	Failed string      `json:"failed,omitempty"`
	Cut    int         `json:"truncated_chars,omitempty"`
}

// inertFacts is what the downloaded markup says about itself.
type inertFacts struct {
	Text     *string `json:"text"`
	Scripts  int     `json:"scripts"`
	Noscript string  `json:"noscript"`
	Refresh  bool    `json:"refresh"`
	Shell    bool    `json:"shell"`
	Busy     int     `json:"busy"`
}

var needsScripts = regexp.MustCompile(`(?i)(enable|requires?|needs?|turn on|without|включ|увімкн|włącz|wymaga)[^.!?]{0,40}(java ?script)|java ?script[^.!?]{0,40}(required|disabled|выключ|вимкн|wyłącz)`)

// words counts the words of a markdown text, without link addresses.
func words(md string) int {
	n := 0
	for _, f := range strings.Fields(mdLinkRe.ReplaceAllString(md, "]")) {
		if strings.IndexFunc(f, func(r rune) bool { return r > 127 || r >= '0' && r <= '9' || r >= 'A' && r <= 'z' && r != '_' }) >= 0 {
			n++
		}
	}
	return n
}

var mdLinkRe = regexp.MustCompile(`\]\([^)]*\)`)

// incomplete says why the text of a downloaded page may not be the whole
// page, or "". A wrong "" hides content from the caller, a wrong reason only
// costs a tab, so doubt goes to the tab.
func (f inertFacts) incomplete(md string) string {
	n := words(md)
	switch {
	case f.Refresh && n < 200:
		return "the page redirects"
	case n < 60 && f.Scripts > 0:
		return "almost no text without scripts"
	case f.Shell && n < 400:
		return "its main part is filled in by scripts"
	case f.Busy > 0 && n < 400:
		return "part of it was still loading"
	case n < 400 && needsScripts.MatchString(f.Noscript):
		return "it asks for JavaScript"
	case n < 150 && f.Scripts > 5:
		return "little text without scripts"
	}
	return ""
}

// download fetches a page through Chrome's own network stack, without
// opening it and without the profile's cookies.
func download(p *rod.Page, u string) (body []byte, ctype string, err error) {
	r, err := proto.NetworkLoadNetworkResource{FrameID: p.FrameID, URL: u,
		Options: &proto.NetworkLoadNetworkResourceOptions{}}.Call(p)
	if err != nil {
		return nil, "", err
	}
	res := r.Resource
	if !res.Success {
		if res.HTTPStatusCode != nil && *res.HTTPStatusCode >= 400 {
			return nil, "", fmt.Errorf("HTTP %d", int(*res.HTTPStatusCode))
		}
		return nil, "", errors.New(res.NetErrorName)
	}
	for k, v := range res.Headers {
		if strings.EqualFold(k, "content-type") {
			ctype = v.Str()
		}
	}
	sr := rod.NewStreamReader(p, res.Stream)
	defer func() { _ = sr.Close() }()
	body, err = io.ReadAll(io.LimitReader(sr, maxFastDoc+1))
	if err == nil && len(body) > maxFastDoc {
		err = errors.New("larger than 8 MB")
	}
	return body, ctype, err
}

// inertPage opens a tab that neither runs page scripts nor loads anything:
// the paper that downloaded pages are laid out on for reading.
func (s *session) inertPage() (*rod.Page, error) {
	p, err := s.newPage("about:blank", true)
	if err != nil {
		return nil, err
	}
	go p.EachEvent(func(e *proto.FetchRequestPaused) {
		_ = proto.FetchFailRequest{RequestID: e.RequestID, ErrorReason: proto.NetworkErrorReasonBlockedByClient}.Call(p)
	})()
	if err = (proto.FetchEnable{}).Call(p); err == nil {
		err = proto.EmulationSetScriptExecutionDisabled{Value: true}.Call(p)
	}
	if err != nil {
		_ = p.Close()
		return nil, err
	}
	return p, nil
}

// readInert lays the document out on p and reads it.
func readInert(p *rod.Page, u, ctype string, body []byte, links string) (*readResult, string, error) {
	kind := strings.ToLower(strings.TrimSpace(strings.Split(ctype, ";")[0]))
	switch {
	case kind == "", strings.Contains(kind, "html"), strings.HasPrefix(kind, "text/"), strings.HasSuffix(kind, "json"), strings.HasSuffix(kind, "xml"):
	default:
		return nil, "", fmt.Errorf("not a page: %s", kind)
	}
	raw, err := evalJSON(p, chrome.InertJS, base64.StdEncoding.EncodeToString(body), ctype, u)
	if err != nil {
		return nil, "", err
	}
	var f inertFacts
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, "", err
	}
	if f.Text != nil {
		return &readResult{URL: u, Source: kind, Markdown: strings.TrimSpace(*f.Text)}, "", nil
	}
	raw, err = evalJSON(p, chrome.ReadJS, map[string]any{"full": readFull, "rows": readRows, "links": links, "images": readImages, "url": u})
	if err != nil {
		return nil, "", err
	}
	var r readResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, "", err
	}
	return &r, f.incomplete(r.Markdown), nil
}

// readLive reads u in the given tab, scripts and all. A page that comes out
// nearly empty is given a few more seconds: some fill in after they settle.
func readLive(p *rod.Page, u, links string) (*readResult, error) {
	r, err := readAt(p, u, 0, links)
	if err != nil {
		return nil, err
	}
	for end := time.Now().Add(4 * time.Second); words(r.Markdown) < 60 && time.Now().Before(end); {
		time.Sleep(700 * time.Millisecond)
		if again, err := readHere(p, links); err == nil && words(again.Markdown) > words(r.Markdown) {
			r = again
		}
	}
	return r, nil
}

// readURLs reads every address: downloads first, all at once, then tabs for
// the ones whose text is not all there. The session's own tab is not touched.
func (s *session) readURLs(urls []string, live bool, links string) ([]urlRead, error) {
	out := make([]urlRead, len(urls))
	was := s.me.Tab
	defer func() {
		if was != "" {
			s.setCurrent(proto.TargetTargetID(was))
		}
	}()
	var todo []int
	for i, u := range urls {
		out[i].Asked = u
		out[i].Failed = deskSays("", u, false)
	}
	var paper, net *rod.Page
	if !live {
		// An extension profile may refuse this; tabs still work there.
		var err error
		if paper, err = s.inertPage(); err == nil {
			if net, err = s.newPage("about:blank", true); err != nil {
				_ = paper.Close()
			}
		}
		if err != nil {
			live = true
			for i := range out {
				out[i].Why = "quick reading is not available here: " + err.Error()
			}
		}
	}
	if live {
		for i := range urls {
			if out[i].Failed == "" {
				todo = append(todo, i)
			}
		}
	} else {
		var wg sync.WaitGroup
		var mu sync.Mutex // one page on the paper at a time
		slots := make(chan struct{}, fastLoads)
		for i, u := range urls {
			if out[i].Failed != "" {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				body, ctype, err := download(net.Timeout(min(10*time.Second, timeout/2)), u)
				if err != nil {
					out[i].Why = "download failed: " + err.Error()
					if strings.Contains(err.Error(), "ERR_NAME_NOT_RESOLVED") {
						out[i].Failed = "no such site: " + err.Error()
					}
					return
				}
				mu.Lock()
				defer mu.Unlock()
				r, why, err := readInert(paper.Timeout(10*time.Second), u, ctype, body, links)
				switch {
				case err != nil && strings.HasPrefix(err.Error(), "not a page"):
					out[i].Failed = err.Error()
				case err != nil:
					out[i].Why = "download could not be read: " + err.Error()
				case why != "":
					out[i].Why = why
				default:
					out[i].Page, out[i].Via = r, "download"
				}
			}()
		}
		wg.Wait()
		_ = net.Close()
		_ = paper.Close()
		for i := range out {
			if out[i].Page == nil && out[i].Failed == "" {
				todo = append(todo, i)
			}
		}
	}
	next := make(chan int, len(todo))
	for _, i := range todo {
		next <- i
	}
	close(next)
	var wg sync.WaitGroup
	all, _ := s.ctx.Deadline()
	for range min(liveTabs, len(todo)) {
		p, err := s.newPage("about:blank", true)
		if err != nil {
			return nil, err
		}
		s.watchDialogs(p)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = p.Close() }()
			for i := range next {
				left := time.Until(all) - 2*time.Second
				if left < 2*time.Second {
					out[i].Failed = "no time left (raise --timeout)"
					continue
				}
				out[i].Via = "tab"
				r, err := readLive(p.Timeout(min(left, 20*time.Second)), urls[i], links)
				if err != nil {
					out[i].Failed = err.Error()
					continue
				}
				out[i].Page = r
			}
		}()
	}
	wg.Wait()
	return out, nil
}

// readKnown reads the results whose address is known, all at once. The ones an
// engine hides are left for readTop, which opens them one by one.
func (s *session) readKnown(rs []searchResult, limit int) error {
	var urls []string
	var at []int
	for i, r := range rs {
		if isAddress(r.URL) {
			urls, at = append(urls, r.URL), append(at, i)
		}
	}
	if len(urls) == 0 {
		return nil
	}
	got, err := s.readURLs(urls, false, "none")
	if err != nil {
		return err
	}
	for k, g := range got {
		r := &rs[at[k]]
		r.Page, r.Failed = g.Page, g.Failed
		if g.Page != nil {
			cutPage(g.Page, limit)
		}
	}
	return nil
}

func cutPage(r *readResult, limit int) {
	if md := []rune(r.Markdown); limit > 0 && len(md) > limit {
		r.Markdown = string(md[:limit]) + fmt.Sprintf("\n… %d more chars", len(md)-limit)
	}
}

// isAddress tells an address from a target on the current page.
func isAddress(a string) bool {
	u, err := neturl.Parse(a)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func readAddresses(urls []string, limit int) error {
	return run(func(s *session) error {
		rs, err := s.readURLs(urls, readBrowser, readLinks)
		if err != nil {
			return err
		}
		failed := 0
		for i := range rs {
			if rs[i].Page == nil {
				failed++
				continue
			}
			if md := []rune(rs[i].Page.Markdown); limit > 0 && len(md) > limit {
				rs[i].Cut = len(md) - limit
				rs[i].Page.Markdown = string(md[:limit])
			}
		}
		if jsonOutput {
			err = printJSON(map[string]any{"pages": rs})
		} else {
			printAddresses(rs)
		}
		if err == nil && failed == len(rs) {
			return errors.New("none of the pages could be read")
		}
		return err
	})
}

func printAddresses(rs []urlRead) {
	fast := false
	for i, r := range rs {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		if r.Page == nil {
			fmt.Fprintf(stdout, "=== %d. %s: not read: %s\n", i+1, r.Asked, oneLine(r.Failed))
			continue
		}
		fast = fast || r.Via == "download"
		fmt.Fprintf(stdout, "=== %d. %s | %s | %s\n\n%s\n", i+1, oneLine(r.Page.Title), r.Page.URL, r.Via, r.Page.Markdown)
		if r.Cut > 0 {
			fmt.Fprintf(stdout, "\n… %d more chars (--max 0 for all)\n", r.Cut)
		}
		if r.Via == "tab" {
			for _, h := range r.Page.Hints {
				fmt.Fprintln(stdout, "note: "+oneLine(h))
			}
		}
	}
	if fast {
		fmt.Fprintln(stdout, "\nnote: 'download' pages were read without running their scripts: comments, live numbers and charts may be missing. --browser reads them in a tab.")
	}
}

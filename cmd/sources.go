package cmd

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/iamnikolie/oko/internal/chrome"
)

// Sources are sites that offer their own free search to programs: no browser,
// no human checks, exact results within one site. They never join a search by
// themselves; -e names them.
var sources = map[string]func(q string, n, page int) string{
	"arxiv": func(q string, n, page int) string {
		// Every word must occur: arXiv otherwise reads a space as OR.
		var all []string
		for _, w := range strings.Fields(wordRe.ReplaceAllString(q, " ")) {
			all = append(all, "all:"+w)
		}
		return "https://export.arxiv.org/api/query?" + neturl.Values{"search_query": {strings.Join(all, " AND ")}, "sortBy": {"relevance"},
			"max_results": {strconv.Itoa(n)}, "start": {strconv.Itoa((page - 1) * n)}}.Encode()
	},
	"github": func(q string, n, page int) string {
		return "https://api.github.com/search/repositories?" + neturl.Values{"q": {q}, "per_page": {strconv.Itoa(n)}, "page": {strconv.Itoa(page)}}.Encode()
	},
	"wiki": func(q string, n, page int) string {
		return "https://" + wikiLang(q) + ".wikipedia.org/w/api.php?" + neturl.Values{"action": {"query"}, "list": {"search"}, "format": {"json"},
			"srsearch": {q}, "srlimit": {strconv.Itoa(n)}, "sroffset": {strconv.Itoa((page - 1) * n)}}.Encode()
	},
	"hn": func(q string, n, page int) string {
		return "https://hn.algolia.com/api/v1/search?" + neturl.Values{"query": {q}, "tags": {"story"}, "hitsPerPage": {strconv.Itoa(n)}, "page": {strconv.Itoa(page - 1)}}.Encode()
	},
	"papers": func(q string, n, page int) string {
		return "https://api.crossref.org/works?" + neturl.Values{"query.bibliographic": {q}, "rows": {strconv.Itoa(n)}, "offset": {strconv.Itoa((page - 1) * n)},
			"select": {"title,DOI,abstract,container-title,issued,author"}}.Encode()
	},
}

var wordRe = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// wikiLang picks the Wikipedia by the letters of the query.
func wikiLang(q string) string {
	switch l := strings.ToLower(q); {
	case strings.ContainsAny(l, "іїєґ"):
		return "uk"
	case strings.ContainsAny(l, "ěřů"):
		return "cs"
	case strings.ContainsAny(l, "ąęłńśźż"):
		return "pl"
	case regexp.MustCompile(`[а-яё]`).MatchString(l):
		return "ru"
	}
	return "en"
}

func sourceURL(engine, q string, page int) string {
	u := sources[engine](q, min(searchMax, 50), page)
	if t := os.Getenv("OKO_SEARCH_TEST_BASE"); t != "" {
		return t + "/source-" + engine + ".txt?" + u[strings.Index(u, "?")+1:]
	}
	return u
}

// sourceClient goes the way the profile's browser goes.
func sourceClient(p *chrome.Profile) (*http.Client, error) {
	t := &http.Transport{}
	if p.State.Proxy != "" {
		u, err := neturl.Parse(p.State.Proxy)
		if err != nil {
			return nil, fmt.Errorf("the profile's proxy address is damaged")
		}
		t.Proxy = http.ProxyURL(u)
	}
	return &http.Client{Transport: t}, nil
}

func searchSource(ctx context.Context, p *chrome.Profile, engine, url string) (*searchPage, error) {
	c, err := sourceClient(p)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "oko")
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	switch {
	case res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("its limit for free searches is reached (HTTP %d); try again in a minute", res.StatusCode)
	case res.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return parseSource(engine, url, body)
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

func plain(s string, limit int) string {
	r := []rune(strings.Join(strings.Fields(html.UnescapeString(tagRe.ReplaceAllString(s, " "))), " "))
	if limit > 0 && len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return string(r)
}

func parseSource(engine, from string, body []byte) (*searchPage, error) {
	out := &searchPage{}
	add := func(title, url, snippet string) {
		if title = plain(title, 0); title != "" && isAddress(url) {
			out.Results = append(out.Results, searchResult{Title: title, URL: url, Href: url, Snippet: plain(strings.Trim(snippet, " ·"), searchSnippet)})
		}
	}
	var err error
	switch engine {
	case "arxiv":
		var f struct {
			Entries []struct {
				ID        string `xml:"id"`
				Title     string `xml:"title"`
				Summary   string `xml:"summary"`
				Published string `xml:"published"`
			} `xml:"entry"`
		}
		err = xml.Unmarshal(body, &f)
		for _, e := range f.Entries {
			add(e.Title, strings.Replace(e.ID, "http://", "https://", 1), first(e.Published, 10)+" · "+e.Summary)
		}
	case "github":
		var f struct {
			Items []struct {
				Name        string `json:"full_name"`
				URL         string `json:"html_url"`
				Description string `json:"description"`
				Stars       int    `json:"stargazers_count"`
				Pushed      string `json:"pushed_at"`
			} `json:"items"`
		}
		err = json.Unmarshal(body, &f)
		for _, e := range f.Items {
			add(e.Name, e.URL, fmt.Sprintf("%d stars, last push %s · %s", e.Stars, first(e.Pushed, 10), e.Description))
		}
	case "wiki":
		var f struct {
			Query struct {
				Search []struct {
					Title   string `json:"title"`
					Snippet string `json:"snippet"`
				} `json:"search"`
			} `json:"query"`
		}
		err = json.Unmarshal(body, &f)
		base := "https://en.wikipedia.org"
		if u, e := neturl.Parse(from); e == nil && strings.HasSuffix(u.Host, ".wikipedia.org") {
			base = "https://" + u.Host
		}
		for _, e := range f.Query.Search {
			add(e.Title, base+"/wiki/"+neturl.PathEscape(strings.ReplaceAll(e.Title, " ", "_")), e.Snippet)
		}
	case "hn":
		var f struct {
			Hits []struct {
				ID       string `json:"objectID"`
				Title    string `json:"title"`
				URL      string `json:"url"`
				Text     string `json:"story_text"`
				Points   int    `json:"points"`
				Comments int    `json:"num_comments"`
				Created  string `json:"created_at"`
			} `json:"hits"`
		}
		err = json.Unmarshal(body, &f)
		for _, e := range f.Hits {
			talk := "https://news.ycombinator.com/item?id=" + e.ID
			about := fmt.Sprintf("%s, %d points, %d comments", first(e.Created, 10), e.Points, e.Comments)
			if e.URL == "" {
				e.URL = talk
			} else {
				about += ": " + talk
			}
			add(e.Title, e.URL, about+" · "+e.Text)
		}
	case "papers":
		var f struct {
			Message struct {
				Items []struct {
					Title    []string `json:"title"`
					DOI      string   `json:"DOI"`
					Abstract string   `json:"abstract"`
					Journal  []string `json:"container-title"`
					Issued   struct {
						Parts [][]*int `json:"date-parts"`
					} `json:"issued"`
					Author []struct {
						Family string `json:"family"`
					} `json:"author"`
				} `json:"items"`
			} `json:"message"`
		}
		err = json.Unmarshal(body, &f)
		for _, e := range f.Message.Items {
			var about []string
			if len(e.Author) > 0 && e.Author[0].Family != "" {
				about = append(about, e.Author[0].Family+map[bool]string{true: " et al."}[len(e.Author) > 1])
			}
			if d := e.Issued.Parts; len(d) > 0 && len(d[0]) > 0 && d[0][0] != nil {
				about = append(about, strconv.Itoa(*d[0][0]))
			}
			if len(e.Journal) > 0 {
				about = append(about, e.Journal[0])
			}
			if len(e.Title) > 0 {
				add(e.Title[0], "https://doi.org/"+e.DOI, strings.Join(about, ", ")+" · "+e.Abstract)
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("its answer could not be read: %w", err)
	}
	return out, nil
}

func first(s string, n int) string { return s[:min(n, len(s))] }

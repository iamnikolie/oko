package bridge

import (
	"encoding/json"
	"net/url"
	"strings"
	"sync"

	"github.com/iamnikolie/oko/extension"
)

// cdpPolicy is the allow-list of per-tab CDP methods, shared with the
// extension (extension/cdp-policy.json); each side enforces it on its own.
type cdpPolicy struct {
	Client []string `json:"client"`
	Bridge []string `json:"bridge"`
}

var (
	policyOnce   sync.Once
	clientMethod map[string]bool
	bridgeMethod map[string]bool
)

func loadPolicy() {
	policyOnce.Do(func() {
		var p cdpPolicy
		b, err := extension.Files.ReadFile("cdp-policy.json")
		if err == nil {
			_ = json.Unmarshal(b, &p)
		}
		clientMethod, bridgeMethod = map[string]bool{}, map[string]bool{}
		for _, m := range p.Client {
			clientMethod[m] = true
		}
		for _, m := range p.Bridge {
			bridgeMethod[m] = true
		}
	})
}

// clientAllowed explains why an oko command may not send method to a
// handed-over tab, or returns "".
// pin is the site the tab is bound to ("" when none).
func clientAllowed(method string, params json.RawMessage, pin string) string {
	loadPolicy()
	if !clientMethod[method] {
		return method + ": not allowed through the oko extension (only what oko's page commands need; " +
			"cookie and storage methods, other tabs and the browser stay out of reach)"
	}
	if method == "Page.navigate" {
		var p struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(params, &p)
		if why := navigableURL(p.URL); why != "" {
			return why
		}
		return pinnedURL(pin, p.URL)
	}
	return ""
}

// navigableURL explains why a handed-over tab may not be sent to u, or "".
func navigableURL(u string) string {
	if why := restrictedURL(u); why != "" {
		return why
	}
	if u == "about:blank" {
		return ""
	}
	pu, err := url.Parse(u)
	if err != nil {
		return "bad URL"
	}
	switch strings.ToLower(pu.Scheme) {
	case "http", "https":
		return ""
	}
	return pu.Scheme + ": URLs cannot be opened through the extension (http, https and about:blank only)"
}

// hostOf is the host (with a non-default port) of an http(s) URL, else "";
// http and https of one host count as the same site (extension/background.js
// has the same rule).
func hostOf(u string) string {
	pu, err := url.Parse(u)
	if err != nil {
		return ""
	}
	def := map[string]string{"http": "80", "https": "443"}[strings.ToLower(pu.Scheme)]
	if def == "" || pu.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(pu.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := pu.Port(); p != "" && p != def {
		host += ":" + p
	}
	return host
}

// pinnedURL explains why a tab bound to the site pin may not be sent to u,
// or returns "".
func pinnedURL(pin, u string) string {
	host := hostOf(u)
	if pin == "" || host == "" || host == pin {
		return ""
	}
	return "this tab was handed to oko on " + pin + " and is bound to it; hand over a tab on " + host +
		" (or let oko open its own tabs) to drive that site"
}

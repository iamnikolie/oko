package bridge

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const testOrigin = "chrome-extension://abcdefghijklmnopabcdefghijklmnop"

const (
	installA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	installB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func mustKey(t *testing.T, p *Pairing, origin, install string) Paired {
	t.Helper()
	e, legacy, ok := p.lookup(origin, install)
	if !ok || legacy {
		t.Fatalf("no pairing for %s/%s (legacy %v)", origin, install, legacy)
	}
	return e
}

func TestPairingCode(t *testing.T) {
	p := LoadPairing(filepath.Join(t.TempDir(), "paired.json"))
	if _, err := p.beginPair(testOrigin); err != errNoCode {
		t.Fatalf("pair without a code: %v", err)
	}
	code, err := p.NewCode(DefaultName)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[A-Z2-9]{4}-[A-Z2-9]{4}$`).MatchString(code) || strings.ContainsAny(code, "01OIL") {
		t.Fatalf("code %q", code)
	}
	if _, err := p.beginPair("https://evil.example"); err != errBadOrigin {
		t.Fatalf("web origin paired: %v", err)
	}
	got, err := p.beginPair(testOrigin)
	if err != nil || got != normCode(code) {
		t.Fatalf("begin: %q %v", got, err)
	}
	key := make([]byte, 32)
	key[0] = 7
	if name, err := p.completePair(got, key, testOrigin, installA); err != nil || name != DefaultName {
		t.Fatal(name, err)
	}
	if _, err := p.beginPair(testOrigin); err != errNoCode {
		t.Fatalf("code worked twice: %v", err)
	}
	if e := mustKey(t, p, testOrigin, installA); e.key()[0] != 7 {
		t.Fatal("key not stored")
	}
	if _, _, ok := p.lookup("chrome-extension://bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", installA); ok {
		t.Fatal("key handed to another extension")
	}
	if _, _, ok := p.lookup(testOrigin, installB); ok {
		t.Fatal("key handed to the same extension in another Chrome profile")
	}

	q := LoadPairing(p.path)
	mustKey(t, q, testOrigin, installA)
	if err := q.Unpair(DefaultName); err != nil || len(q.All()) != 0 {
		t.Fatalf("unpair: %v", err)
	}
	if _, _, ok := q.lookup(testOrigin, installA); ok {
		t.Fatal("key still there after unpair")
	}
}

// TestPairingProfiles: the same extension in two Chrome profiles pairs for
// two oko profiles, and pairing one never takes the other's place.
func TestPairingProfiles(t *testing.T) {
	p := LoadPairing(filepath.Join(t.TempDir(), "paired.json"))
	pair := func(name, install string, k byte) {
		t.Helper()
		_, _ = p.NewCode(name)
		code, err := p.beginPair(testOrigin)
		if err != nil {
			t.Fatal(err)
		}
		key := make([]byte, 32)
		key[0] = k
		if got, err := p.completePair(code, key, testOrigin, install); err != nil || got != name {
			t.Fatal(got, err)
		}
	}
	pair("mine", installA, 1)
	pair("work", installB, 2)
	if a, b := mustKey(t, p, testOrigin, installA), mustKey(t, p, testOrigin, installB); a.Name != "mine" || b.Name != "work" || a.key()[0] != 1 || b.key()[0] != 2 {
		t.Fatalf("two profiles: %+v %+v", a, b)
	}
	if p.Resolve("work") != "work" || p.Resolve("mine") != "mine" || p.Resolve("other") != "other" {
		t.Fatal("resolve with two pairings")
	}
	// Pairing "work" again from install A moves A there; "mine" loses it.
	pair("work", installA, 3)
	if e := mustKey(t, p, testOrigin, installA); e.Name != "work" || e.key()[0] != 3 {
		t.Fatalf("re-paired: %+v", e)
	}
	if _, _, ok := p.lookup(testOrigin, installB); ok {
		t.Fatal("the profile's old install still paired")
	}
	if len(p.All()) != 1 || p.Resolve("mine") != "work" {
		t.Fatalf("one pairing left must answer every name: %+v", p.All())
	}
	if err := p.Unpair("mine"); err != nil || len(p.All()) != 1 {
		t.Fatal("unpair of a name with no pairing removed another")
	}
}

// TestPairingFromBeforeProfiles: a pairing file with one key becomes the
// pairing of DefaultName; the first install that proves its key adopts it,
// and the same extension in another Chrome profile does not.
func TestPairingFromBeforeProfiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "paired.json")
	key := strings.Repeat("07", 32)
	if err := writeFile(path, `{"key":"`+key+`","origin":"`+testOrigin+`","paired_at":"2026-11-12T09:38:27Z"}`); err != nil {
		t.Fatal(err)
	}
	p := LoadPairing(path)
	if e, legacy, ok := p.lookup(testOrigin, ""); !ok || legacy || e.Name != DefaultName {
		t.Fatalf("an extension without install id: %+v %v %v", e, legacy, ok)
	}
	e, legacy, ok := p.lookup(testOrigin, installA)
	if !ok || !legacy || e.Key != key {
		t.Fatalf("legacy lookup: %+v %v %v", e, legacy, ok)
	}
	p.adopt(e.Name, installA)
	mustKey(t, LoadPairing(path), testOrigin, installA)
	if _, _, ok := p.lookup(testOrigin, installB); ok {
		t.Fatal("another install got the adopted key")
	}
}

func TestPairingCodeBurnsAndExpires(t *testing.T) {
	p := LoadPairing(filepath.Join(t.TempDir(), "paired.json"))
	_, _ = p.NewCode(DefaultName)
	for i := 0; i < codeAttempts; i++ {
		if _, err := p.beginPair(testOrigin); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, err := p.beginPair(testOrigin); err != errCodeBurned {
		t.Fatalf("burn: %v", err)
	}
	if _, err := p.beginPair(testOrigin); err != errNoCode {
		t.Fatalf("burned code still works: %v", err)
	}

	now := time.Now()
	p.now = func() time.Time { return now }
	_, _ = p.NewCode(DefaultName)
	p.now = func() time.Time { return now.Add(codeTTL + time.Second) }
	if _, err := p.beginPair(testOrigin); err != errCodeExpired {
		t.Fatalf("expired code: %v", err)
	}
}

func TestOldPairingIsUnpaired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "paired.json")
	if err := writeFile(path, `{"token_sha256":"ab","origin":"`+testOrigin+`"}`); err != nil {
		t.Fatal(err)
	}
	if len(LoadPairing(path).All()) != 0 {
		t.Fatal("a token-hash pairing from before mutual authentication still counts")
	}
}

func TestRestrictedURL(t *testing.T) {
	for _, u := range []string{"chrome://settings", "chrome-extension://x/popup.html", "devtools://devtools/x",
		"https://chromewebstore.google.com/detail/x", "https://chrome.google.com/webstore/detail/x", "about:version",
		"view-source:https://a.b", "edge://flags"} {
		if restrictedURL(u) == "" {
			t.Errorf("%s allowed", u)
		}
	}
	for _, u := range []string{"", "about:blank", "https://example.com", "http://localhost:3000/x", "https://chrome.google.com/search", "data:text/html,x"} {
		if why := restrictedURL(u); why != "" {
			t.Errorf("%s refused: %s", u, why)
		}
	}
}

func TestPolicy(t *testing.T) {
	for _, m := range []string{"Runtime.evaluate", "Input.dispatchMouseEvent", "Page.captureScreenshot", "DOM.setFileInputFiles"} {
		if why := clientAllowed(m, nil, ""); why != "" {
			t.Errorf("%s refused: %s", m, why)
		}
	}
	for _, m := range []string{"Network.getAllCookies", "Network.getCookies", "Network.setCookie", "Storage.getCookies",
		"Storage.clearDataForOrigin", "Target.createTarget", "Target.getTargets", "Target.attachToTarget", "Target.setAutoAttach",
		"Target.closeTarget", "Browser.getVersion", "SystemInfo.getInfo", "Tracing.start", "IO.read", "Fetch.enable",
		"Page.setDownloadBehavior", "Browser.setDownloadBehavior"} {
		if clientAllowed(m, nil, "") == "" {
			t.Errorf("%s allowed", m)
		}
	}
	nav := func(u string) string { return clientAllowed("Page.navigate", []byte(`{"url":"`+u+`"}`), "") }
	for _, u := range []string{"https://a.example/", "http://localhost:1/x", "about:blank"} {
		if why := nav(u); why != "" {
			t.Errorf("navigate %s refused: %s", u, why)
		}
	}
	for _, u := range []string{"file:///etc/passwd", "chrome://settings", "javascript:alert(1)", "data:text/html,x", "about:version"} {
		if nav(u) == "" {
			t.Errorf("navigate %s allowed", u)
		}
	}
}

// TestPinnedNavigate: a handed-over tab stays on the site it was handed over
// on; http and https of one host, and paths, are the same site.
func TestPinnedNavigate(t *testing.T) {
	nav := func(pin, u string) string {
		return clientAllowed("Page.navigate", []byte(`{"url":"`+u+`"}`), pin)
	}
	for _, c := range []struct{ pin, u string }{
		{"app.example", "https://app.example/settings"},
		{"app.example", "http://app.example/"},
		{"app.example", "https://app.example:443/x"},
		{"localhost:5173", "http://localhost:5173/a"},
		{"app.example", "about:blank"},
		{"", "https://bank.example/"}, // own tab, or a blank tab not yet on a site
	} {
		if why := nav(c.pin, c.u); why != "" {
			t.Errorf("pin %q, navigate %s refused: %s", c.pin, c.u, why)
		}
	}
	for _, c := range []struct{ pin, u string }{
		{"app.example", "https://bank.example/"},
		{"app.example", "https://login.app.example/"},
		{"app.example", "https://app.example:8443/"},
		{"localhost:5173", "http://localhost:3000/"},
		{"localhost:5173", "http://127.0.0.1:5173/"},
	} {
		if why := nav(c.pin, c.u); !strings.Contains(why, "bound to") {
			t.Errorf("pin %q, navigate %s allowed (%q)", c.pin, c.u, why)
		}
	}
}

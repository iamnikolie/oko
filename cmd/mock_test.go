package cmd

import (
	"testing"
)

func TestNormalizeAndMatchMockURL(t *testing.T) {
	pat, err := normalizeMockPattern("/api/orders*")
	if err != nil || pat != "*/api/orders*" {
		t.Fatalf("normalize = %q, %v", pat, err)
	}
	if _, err := normalizeMockPattern("   "); err == nil {
		t.Fatal("empty pattern accepted")
	}

	cases := []struct {
		pat, url string
		want     bool
	}{
		{"*/api/orders*", "http://localhost:8080/api/orders", true},
		{"*/api/orders*", "http://localhost:8080/api/orders/123?x=1", true},
		{"*/api/orders*", "http://localhost:8080/api/users", false},
		{"https://acme.test/v?/items", "https://acme.test/v2/items", true},
		{"https://acme.test/v?/items", "https://acme.test/v10/items", false},
		{"*", "http://localhost/anything", true},
	}
	for _, c := range cases {
		if got := matchMockURL(c.pat, c.url); got != c.want {
			t.Errorf("matchMockURL(%q, %q) = %v, want %v", c.pat, c.url, got, c.want)
		}
	}
}

func TestMockErrorReason(t *testing.T) {
	for _, in := range []string{"", "failed", "timedout", "timeout", "connectionrefused", "refused", "aborted", "offline", "dns"} {
		if _, err := mockErrorReason(in); err != nil {
			t.Errorf("mockErrorReason(%q): %v", in, err)
		}
	}
	if _, err := mockErrorReason("bogus"); err == nil {
		t.Error("accepted bogus abort reason")
	}
}

func TestBuildMockHeaders(t *testing.T) {
	hs := buildMockHeaders(&mockRule{Body: `{"ok":true}`})
	if len(hs) != 1 || hs[0].Name != "Content-Type" || hs[0].Value != "application/json" {
		t.Fatalf("json headers = %+v", hs)
	}
	hs2 := buildMockHeaders(&mockRule{Body: "hello", Headers: map[string]string{"X-Test": "1", "content-type": "text/html"}})
	if len(hs2) != 2 {
		t.Fatalf("explicit content-type duplicated: %+v", hs2)
	}
}

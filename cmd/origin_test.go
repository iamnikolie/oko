package cmd

import "testing"

func TestOriginOf(t *testing.T) {
	same := [][2]string{
		{"http://a.test/x?q=1#h", "http://a.test/y"},
		{"https://A.test", "https://a.test:443/"},
		{"http://a.test", "http://a.test:80/p"},
		{"file:///a.html", "file:///b/c.html"},
		{"about:blank", "about:blank#x"},
	}
	for _, p := range same {
		if originOf(p[0]) != originOf(p[1]) {
			t.Errorf("%s and %s should share an origin: %q vs %q", p[0], p[1], originOf(p[0]), originOf(p[1]))
		}
	}
	diff := [][2]string{
		{"http://a.test/", "https://a.test/"},
		{"http://a.test/", "http://b.test/"},
		{"http://a.test:1/", "http://a.test:2/"},
		{"http://localhost:5173/", "http://127.0.0.1:5173/"},
		{"about:blank", "http://a.test/"},
		{"chrome://newtab/", "http://a.test/"},
	}
	for _, p := range diff {
		if originOf(p[0]) == originOf(p[1]) {
			t.Errorf("%s and %s should differ", p[0], p[1])
		}
	}
}

package cmd

import "testing"

func TestCheckOpenURL(t *testing.T) {
	for _, u := range []string{"http://a.test/", "https://a.test/x?y#z", "HTTPS://A.TEST", "about:blank"} {
		if err := checkOpenURL(u, false); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}
	for _, u := range []string{"javascript:alert(1)", "JavaScript:alert(1)", "data:text/html,x", "chrome://settings", "chrome-extension://x/y.html",
		"view-source:http://a.test/", "blob:http://a.test/x", "ftp://a.test/", "about:srcdoc", "about:blank#x", "file:///etc/hosts"} {
		if err := checkOpenURL(u, false); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	if err := checkOpenURL("file:///tmp/a.html", true); err != nil {
		t.Errorf("file: refused with --allow-file: %v", err)
	}
	if err := checkOpenURL("javascript:alert(1)", true); err == nil {
		t.Error("--allow-file lets javascript: through")
	}
	// normalizeURL's output is what gets checked: bare hosts stay open.
	for _, u := range []string{"localhost:5173", "example.com/x", "127.0.0.1:8080"} {
		if err := checkOpenURL(normalizeURL(u), false); err != nil {
			t.Errorf("bare host %s refused: %v", u, err)
		}
	}
}

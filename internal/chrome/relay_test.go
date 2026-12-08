package chrome

import (
	"strings"
	"testing"
)

// A proxy URL that fails to parse must not echo itself: its password would
// land on stderr and in proxy.log.
func TestParseProxyErrorOmitsPassword(t *testing.T) {
	for _, raw := range []string{
		"http://user:s3cr3t%zzpw@host:8080",
		"user:s3cr3t%zzpw@host:8080",
		"socks5://user:s3cr3t@ho st:1080",
	} {
		_, err := ParseProxy(raw)
		if err == nil {
			t.Fatalf("ParseProxy(%q) accepted a bad URL", raw)
		}
		for _, leak := range []string{"s3cr3t", "user", "host"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("ParseProxy(%q) error leaks %q: %v", raw, leak, err)
			}
		}
	}
}

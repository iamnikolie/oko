package bridge

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestScrubEvent: credentials never leave the bridge in a relayed event, and
// what oko reads (URLs, methods, statuses, other headers) still does.
func TestScrubEvent(t *testing.T) {
	const secret = "synthetic-secret"
	drop := []string{
		"Network.requestWillBeSentExtraInfo", "Network.responseReceivedExtraInfo",
		"Network.webTransportConnectionEstablishedExtraInfo",
	}
	for _, m := range drop {
		if _, ok := scrubEvent(m, json.RawMessage(`{"headers":{"Cookie":"`+secret+`"}}`)); ok {
			t.Errorf("%s passed on", m)
		}
	}
	in := `{"requestId":"1","request":{"url":"https://a.example/x","method":"GET","headers":{"Authorization":"Bearer ` + secret + `","Accept":"*/*"}},
		"redirectResponse":{"status":302,"headers":{"set-cookie":"s=` + secret + `","Location":"/y"},"headersText":"Set-Cookie: s=` + secret + `",
		"requestHeaders":{"COOKIE":"s=` + secret + `","Proxy-Authorization":"Basic ` + secret + `"},"requestHeadersText":"Cookie: ` + secret + `"},
		"list":[{"headers":{"cookie":"` + secret + `"}}]}`
	for _, m := range []string{"Network.requestWillBeSent", "Network.responseReceived", "Network.webSocketHandshakeResponseReceived"} {
		out, ok := scrubEvent(m, json.RawMessage(in))
		if !ok {
			t.Fatalf("%s dropped", m)
		}
		s := string(out)
		if strings.Contains(s, secret) {
			t.Errorf("%s leaks a credential: %s", m, s)
		}
		for _, keep := range []string{"https://a.example/x", `"GET"`, `"Accept"`, `"Location"`, "302"} {
			if !strings.Contains(s, keep) {
				t.Errorf("%s lost %s: %s", m, keep, s)
			}
		}
	}
	// Other domains pass untouched (a page's own text is not a header).
	ev := json.RawMessage(`{"args":[{"value":"cookie ` + secret + `"}],"headers":{"Cookie":"x"}}`)
	if out, ok := scrubEvent("Runtime.consoleAPICalled", ev); !ok || string(out) != string(ev) {
		t.Errorf("Runtime event changed: %s", out)
	}
}

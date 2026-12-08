package bridge

import (
	"encoding/json"
	"strings"
)

// scrubEvent takes credentials out of a CDP event of a handed-over tab before
// it reaches an oko command: handing over a tab gives oko the page, not the
// owner's sessions. Network events carry request and response headers; the
// *ExtraInfo events carry the raw Cookie and Set-Cookie headers (HttpOnly
// cookies included) and the cookies sent with each request, and are dropped
// whole. oko reads none of these. ok is false when the event is not to be
// passed on. The extension applies the same rule (extension/scrub.js); the
// bridge does it again so neither side relies on the other.
func scrubEvent(method string, params json.RawMessage) (json.RawMessage, bool) {
	if !strings.HasPrefix(method, "Network.") {
		return params, true
	}
	if strings.HasSuffix(method, "ExtraInfo") {
		return nil, false
	}
	var v interface{}
	if err := json.Unmarshal(params, &v); err != nil {
		return nil, false
	}
	out, err := json.Marshal(scrubValue(v))
	if err != nil {
		return nil, false
	}
	return out, true
}

var secretHeaders = map[string]bool{"cookie": true, "set-cookie": true, "authorization": true, "proxy-authorization": true}

func scrubValue(v interface{}) interface{} {
	switch x := v.(type) {
	case []interface{}:
		for i := range x {
			x[i] = scrubValue(x[i])
		}
		return x
	case map[string]interface{}:
		for k, val := range x {
			switch k {
			case "headersText", "requestHeadersText":
				delete(x, k)
			case "headers", "requestHeaders":
				if h, ok := val.(map[string]interface{}); ok {
					for name := range h {
						if secretHeaders[strings.ToLower(name)] {
							delete(h, name)
						}
					}
					continue
				}
				x[k] = scrubValue(val)
			default:
				x[k] = scrubValue(val)
			}
		}
		return x
	}
	return v
}

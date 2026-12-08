// scrubEvent takes credentials out of a CDP event before it leaves the
// browser: a handed-over tab gives oko the page, not the owner's sessions.
// Network events carry request and response headers; the *ExtraInfo events
// carry the raw Cookie and Set-Cookie headers (HttpOnly cookies included) and
// the cookies sent with each request, and are dropped whole. oko reads none
// of these. Returns null when the event is not to be sent. The bridge applies
// the same rule (internal/bridge/scrub.go).
export const SECRET_HEADERS = ['cookie', 'set-cookie', 'authorization', 'proxy-authorization'];

const SECRET = new Set(SECRET_HEADERS);
const HEADER_MAPS = new Set(['headers', 'requestHeaders']);
const RAW_HEADERS = new Set(['headersText', 'requestHeadersText']);

export function scrubEvent(method, params) {
  if (!method.startsWith('Network.')) return params;
  if (method.endsWith('ExtraInfo')) return null;
  return walk(params);
}

function walk(v) {
  if (Array.isArray(v)) return v.map(walk);
  if (!v || typeof v !== 'object') return v;
  const out = {};
  for (const [k, x] of Object.entries(v)) {
    if (RAW_HEADERS.has(k)) continue;
    if (HEADER_MAPS.has(k) && x && typeof x === 'object' && !Array.isArray(x)) {
      const h = {};
      for (const [name, val] of Object.entries(x)) if (!SECRET.has(name.toLowerCase())) h[name] = val;
      out[k] = h;
      continue;
    }
    out[k] = walk(x);
  }
  return out;
}

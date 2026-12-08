package cmd

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxField caps a page-derived value printed inside a framed block.
const maxField = 200

// defang breaks up any closing tag in page text, so a page cannot even write
// one, nonce or not.
func defang(s string) string { return strings.ReplaceAll(s, "</", `<\/`) }

// oneLine makes a page-derived string safe to print as one token of a framed
// line: every control character (C0, DEL, C1, line and paragraph separators)
// becomes a space, and the result is cut to maxField runes.
func oneLine(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == maxField {
			b.WriteString("…")
			break
		}
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			r = ' '
		}
		b.WriteRune(r)
		n++
	}
	return defang(b.String())
}

// quoteField is oneLine for a field printed as a Go-quoted string (the name).
func quoteField(s string) string { return defang(strconv.Quote(clip(s))) }

// quoteNote quotes the user's own note: escaped and defanged, not capped.
func quoteNote(s string) string { return defang(strconv.Quote(s)) }

// clip cuts s to maxField runes.
func clip(s string) string {
	if r := []rune(s); len(r) > maxField {
		return string(r[:maxField]) + "…"
	}
	return s
}

// nonce is a short random hex string a page cannot predict, so it cannot forge
// the closing tag of a block oko frames around its data.
func nonce() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// stripCtl removes what could drive a terminal from page text: escape
// sequences (CSI, OSC and friends, with their body), C0 controls except \n
// and \t, DEL, C1 controls and bytes that are not valid UTF-8. Printable text
// around a removed sequence stays.
func stripCtl(s string) string {
	clean := true
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 && c != '\n' && c != '\t' || c == 0x7f || c >= 0x80 {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == 0x1b:
			i = skipEscape(s, i)
		case c == '\n' || c == '\t':
			b.WriteByte(c)
			i++
		case c < 0x20 || c == 0x7f:
			i++
		case c < 0x80:
			b.WriteByte(c)
			i++
		default:
			r, w := utf8.DecodeRuneInString(s[i:])
			if !(r == utf8.RuneError && w == 1) && !(r >= 0x80 && r <= 0x9f) {
				b.WriteString(s[i : i+w])
			}
			i += w
		}
	}
	return b.String()
}

// skipEscape returns the index after the escape sequence starting at s[i].
// A string-type sequence (OSC, DCS, SOS, PM, APC) ends at BEL or ESC \ and
// never swallows a line break; anything unrecognised costs just the ESC.
func skipEscape(s string, i int) int {
	i++
	if i >= len(s) {
		return i
	}
	switch c := s[i]; {
	case c == '[': // CSI: parameters, intermediates, one final byte
		i++
		for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
			i++
		}
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
			i++
		}
		if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
			i++
		}
	case c == ']' || c == 'P' || c == 'X' || c == '^' || c == '_':
		i++
		for i < len(s) && s[i] != '\n' {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b {
				if i+1 < len(s) && s[i+1] == '\\' {
					return i + 2
				}
				return i
			}
			i++
		}
	case c >= 0x20 && c <= 0x2f: // nF: intermediates then a final byte
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
			i++
		}
		if i < len(s) && s[i] >= 0x30 && s[i] <= 0x7e {
			i++
		}
	case c >= 0x40 && c <= 0x7e: // Fe / Fp / Fs: one byte
		i++
	}
	return i
}

// cleanWriter prints through stripCtl: everything oko writes to the terminal,
// page text included, passes it. Every write is one whole string from fmt, so
// no sequence is split across two, and a lone ESC is dropped anyway.
type cleanWriter struct{ w io.Writer }

func (c cleanWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(c.w, stripCtl(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

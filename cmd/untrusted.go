package cmd

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"unicode"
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

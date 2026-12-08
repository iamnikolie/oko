package cmd

import (
	"bytes"
	"testing"
)

func TestStripCtl(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"plain text\nsecond\tline", "plain text\nsecond\tline"},
		{"żółć ① 日本 😀", "żółć ① 日本 😀"},
		{"a\x1b[31mred\x1b[0m", "ared"},
		{"a\x1b[1;1H\x1b[2Jb", "ab"},
		{"a\x1b[?25lb\x1b[ q c", "ab c"},
		{"x\x1b]0;evil title\x07y", "xy"},
		{"x\x1b]8;;http://e.test\x1b\\link\x1b]8;;\x1b\\", "xlink"},
		{"x\x1bPdcs data\x1b\\y", "xy"},
		{"a\x07b\x08c\rd\x00e\x7ff", "abcdef"},
		{"a\u009b31mb", "a31mb"},
		{"a\u0085b\u009cc", "abc"},
		{"bad\x9bbyte", "badbyte"},
		{"cut\xe6\x97", "cut"},
		{"a\x1b", "a"},
		{"a\x1bcb", "ab"},
		// An unterminated string sequence does not eat the next line.
		{"a\x1b]0;never ends\nnext line", "a\nnext line"},
		{"\x1b[31", ""},
	} {
		if got := stripCtl(c.in); got != c.want {
			t.Errorf("stripCtl(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCleanWriter(t *testing.T) {
	var b bytes.Buffer
	in := []byte("ok\x1b[31m red\x1b[0m\n")
	n, err := cleanWriter{&b}.Write(in)
	if err != nil || n != len(in) {
		t.Fatalf("Write = %d, %v; want %d, nil", n, err, len(in))
	}
	if b.String() != "ok red\n" {
		t.Fatalf("wrote %q", b.String())
	}
}

package cmd

import (
	"reflect"
	"testing"
)

func TestShotAddresses(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, false}, {[]string{"e12"}, false}, {[]string{"text=localhost"}, false}, {[]string{".card"}, false},
		{[]string{"localhost:5173"}, true}, {[]string{"localhost/x"}, true}, {[]string{"https://a.b/c"}, true},
		{[]string{"example.com", "example.org"}, true},
	} {
		if got := shotAddresses(c.args); got != c.want {
			t.Errorf("shotAddresses(%q) = %v", c.args, got)
		}
	}
}

func TestParseShotSizes(t *testing.T) {
	got, err := parseShotSizes("1440, 390,1280x800")
	want := []shotSize{{1440, 900, false}, {390, 844, true}, {1280, 800, false}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"wide", "0", "390x", "1440,", "-5"} {
		if _, err := parseShotSizes(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestShotNames(t *testing.T) {
	got := shotNames([]string{"http://localhost:1/", "http://localhost:1/a?b=../c", "http://localhost:1/a?b=..-c", "https://x/"})
	want := []string{"localhost-1", "localhost-1-a-b-..-c", "localhost-1-a-b-..-c-2", "x"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

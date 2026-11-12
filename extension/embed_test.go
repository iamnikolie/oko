package extension

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestBuild(t *testing.T) {
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(Build()) {
		t.Fatalf("build %q", Build())
	}
	if !strings.Contains(string(BuildJS()), "export const BUILD = '"+Build()+"';") {
		t.Fatalf("build.js: %s", BuildJS())
	}
	src, err := Files.ReadFile("build.js")
	if err != nil || !strings.Contains(string(src), "export const BUILD = 'source';") {
		t.Fatalf("the checkout's build.js must say 'source' (background.js matches it): %s %v", src, err)
	}
}

// TestWrite: the folder gets oko's build; a second write leaves every file
// alone (Chrome serves the folder while the extension runs) and a changed
// file is replaced whole.
func TestWrite(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "build.js"))
	if err != nil || !strings.Contains(string(b), Build()) {
		t.Fatalf("build.js: %s %v", b, err)
	}
	bg := filepath.Join(dir, "background.js")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(bg, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "popup.js"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(bg); !fi.ModTime().Equal(old) {
		t.Fatal("an unchanged file was rewritten")
	}
	want, _ := Files.ReadFile("popup.js")
	if got, _ := os.ReadFile(filepath.Join(dir, "popup.js")); string(got) != string(want) {
		t.Fatal("a changed file was not replaced")
	}
	tmp, _ := filepath.Glob(filepath.Join(dir, "*"+tempSuffix))
	if len(tmp) > 0 {
		t.Fatalf("left over: %v", tmp)
	}
}

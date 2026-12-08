package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCreatePrivate(t *testing.T) {
	dir := t.TempDir()
	fresh := filepath.Join(dir, "fresh")
	old := filepath.Join(dir, "old")
	if err := os.WriteFile(old, []byte("previous contents"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(old, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{fresh, old} {
		f, err := createPrivate(p)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("x")
		f.Close()
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 || fi.Size() != 1 {
			t.Errorf("%s: mode %v size %d, want 0600 and truncated (%v)", p, fi.Mode().Perm(), fi.Size(), err)
		}
	}
}

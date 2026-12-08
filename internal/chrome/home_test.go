package chrome

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A home that is not an absolute path would resolve against whatever
// directory oko happens to run in.
func TestLoadRefusesRelativeHome(t *testing.T) {
	t.Chdir(t.TempDir())
	cwd, _ := os.Getwd()

	t.Setenv("OKO_HOME", "")
	t.Setenv("HOME", "")
	if _, err := Load("p"); err == nil {
		t.Error("Load with neither OKO_HOME nor HOME set accepted a relative home")
	}

	t.Setenv("OKO_HOME", "rel/oko")
	_, err := Load("p")
	if err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("Load with OKO_HOME=rel/oko: %v", err)
	}

	if ents, _ := os.ReadDir(cwd); len(ents) != 0 {
		t.Errorf("a refused home still created %d entries in the working directory", len(ents))
	}
}

// An existing home that group or others can enter is tightened to 0700, also
// through a symlink.
func TestLoadTightensHome(t *testing.T) {
	real := t.TempDir()
	if err := os.Chmod(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "oko-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{real, link} {
		if err := os.Chmod(real, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("OKO_HOME", home)
		if _, err := Load("p"); err != nil {
			t.Fatalf("Load with OKO_HOME=%s: %v", home, err)
		}
		fi, err := os.Stat(real)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != 0o700 {
			t.Errorf("home %s left at %o, want 700", home, got)
		}
	}
}

// A home that does not exist yet is created private; one that is a file is
// refused.
func TestLoadHomeCreateAndFile(t *testing.T) {
	home := filepath.Join(t.TempDir(), "new", "oko")
	t.Setenv("OKO_HOME", home)
	if _, err := Load("p"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(home); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("new home: %v, %v", fi, err)
	}

	file := filepath.Join(t.TempDir(), "oko")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OKO_HOME", file)
	if _, err := Load("p"); err == nil {
		t.Error("Load accepted a file as the home")
	}
}

// Another user's directory is refused and left as it is: forged process
// records in it could point oko at a pid of the other user's choosing.
func TestCheckHomeRefusesOtherOwner(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	err := checkHome(dir, os.Geteuid()+1)
	if err == nil || !strings.Contains(err.Error(), "owned by") {
		t.Fatalf("checkHome for another uid: %v", err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o755 {
		t.Errorf("a directory of another user was chmod'ed to %o", fi.Mode().Perm())
	}
	if err := checkHome(dir, os.Geteuid()); err != nil {
		t.Errorf("checkHome for our own uid: %v", err)
	}
}

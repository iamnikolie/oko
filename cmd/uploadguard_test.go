package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckUpload(t *testing.T) {
	t.Setenv("OKO_HOME", t.TempDir())
	root, outside, home := t.TempDir(), t.TempDir(), t.TempDir()
	inside := write(t, filepath.Join(root, "a.txt"))
	far := write(t, filepath.Join(outside, "b.txt"))
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(far, link); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(root, "dir")
	if err := os.Symlink(outside, dirLink); err != nil {
		t.Fatal(err)
	}
	roots := []string{root}

	if got, err := checkUpload(inside, roots, home); err != nil || got == "" {
		t.Fatalf("file inside the root refused: %v", err)
	}
	for name, f := range map[string]string{
		"outside":     far,
		"symlink out": link,
		"dir symlink": filepath.Join(dirLink, "b.txt"),
		"dotdot":      filepath.Join(root, "..", filepath.Base(outside), "b.txt"),
		"missing":     filepath.Join(root, "nope.txt"),
		"a directory": root,
	} {
		if _, err := checkUpload(f, roots, home); err == nil {
			t.Errorf("%s: %s was accepted", name, f)
		}
	}
	if _, err := checkUpload(far, roots, home); err == nil || !strings.Contains(err.Error(), "OKO_UPLOAD_ROOTS") {
		t.Errorf("error does not name $OKO_UPLOAD_ROOTS: %v", err)
	}
}

// A root that is the home directory itself still never reaches its secrets.
func TestCheckUploadSecretDirs(t *testing.T) {
	oko := t.TempDir()
	t.Setenv("OKO_HOME", oko)
	home := t.TempDir()
	roots := []string{home, oko}
	for _, p := range []string{".ssh/id_ed25519", ".aws/credentials", ".gnupg/k", ".oko/extension/client.secret",
		".claude/x", ".claude-personal/x", ".codex/auth.json", ".gemini/config/hooks.json", ".gemini/antigravity-cli/installation_id",
		".config/gh/hosts.yml", ".netrc", ".docker/config.json",
		".kube/config", ".git-credentials", ".npmrc", ".pypirc", ".password-store/a.gpg", ".azure/x", ".pgpass", ".my.cnf",
		"Library/Cookies/Cookies.binarycookies", ".zsh_history", ".bash_history", ".python_history"} {
		f := write(t, filepath.Join(home, p))
		if _, err := checkUpload(f, roots, home); err == nil {
			t.Errorf("%s was accepted", p)
		}
	}
	if _, err := checkUpload(write(t, filepath.Join(oko, "profiles", "s")), roots, home); err == nil {
		t.Error("a file under oko's own home was accepted")
	}
	// Look-alikes and ordinary files in the same root are fine.
	for _, p := range []string{"docs/a.txt", ".sshx/a", "claude/a", ".configs/a", "history/a", "Libraryx/a"} {
		if _, err := checkUpload(write(t, filepath.Join(home, p)), roots, home); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
}

func TestUploadRootsFromEnv(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	t.Setenv("OKO_UPLOAD_ROOTS", a+string(os.PathListSeparator)+b)
	roots := uploadRoots("")
	cwd, _ := os.Getwd()
	if len(roots) != 3 || roots[0] != cwd || roots[1] != a || roots[2] != b {
		t.Fatalf("roots = %v", roots)
	}
}

// The current directory is a root only below the home directory: run from
// home, / or above home, upload would reach every file the user has.
func TestUploadRootsBroadCwd(t *testing.T) {
	t.Setenv("OKO_UPLOAD_ROOTS", "")
	top := t.TempDir()
	home := filepath.Join(top, "users", "me")
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]bool{home: false, filepath.Dir(home): false, top: false, "/": false, work: true} {
		t.Chdir(dir)
		if got := len(uploadRoots(home)) == 1; got != want {
			t.Errorf("cwd %s: a root = %v, want %v", dir, got, want)
		}
	}
	t.Chdir(home)
	f := write(t, filepath.Join(home, "notes.txt"))
	if _, err := checkUpload(f, uploadRoots(home), home); err == nil || !strings.Contains(err.Error(), "OKO_UPLOAD_ROOTS") {
		t.Fatalf("a file in home with cwd = home: %v", err)
	}
}

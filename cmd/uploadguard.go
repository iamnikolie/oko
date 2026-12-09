package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/iamnikolie/oko/internal/chrome"
)

// secretDirs are the entries of the home directory upload never reads from,
// even inside an allowed root. An entry ending in "*" is a prefix, one
// starting with "*" a suffix.
var secretDirs = []string{".ssh", ".aws", ".azure", ".gnupg", ".oko", ".claude*", ".codex", ".gemini", ".config", ".netrc",
	".docker", ".kube", ".git-credentials", ".npmrc", ".pypirc", ".pgpass", ".my.cnf", ".password-store",
	"Library", "*_history"}

// uploadRoots is where upload may read from: the current directory and every
// directory in $OKO_UPLOAD_ROOTS (a path list, like $PATH). The current
// directory counts only when it is below the home directory, not the home
// directory itself, / or another directory above it: started there, a
// command would otherwise reach every file the user has.
func uploadRoots(home string) []string {
	var roots []string
	if cwd, err := os.Getwd(); err == nil && !broadRoot(cwd, home) {
		roots = append(roots, cwd)
	}
	for _, r := range filepath.SplitList(os.Getenv("OKO_UPLOAD_ROOTS")) {
		if r != "" {
			roots = append(roots, r)
		}
	}
	return roots
}

// broadRoot reports whether dir is home, / or a directory above home.
func broadRoot(dir, home string) bool {
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d
	}
	if filepath.Dir(dir) == dir {
		return true
	}
	if home == "" {
		return false
	}
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	return within(dir, home)
}

// within reports whether path is dir or below it. Both must be resolved.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// secretUnder returns the name of the secret directory of home that holds
// path, if any. Both are resolved.
func secretUnder(home, path string) string {
	if home == "" || !within(home, path) {
		return ""
	}
	rel, _ := filepath.Rel(home, path)
	first := strings.Split(rel, string(filepath.Separator))[0]
	for _, s := range secretDirs {
		if first == s || (strings.HasSuffix(s, "*") && strings.HasPrefix(first, strings.TrimSuffix(s, "*"))) ||
			(strings.HasPrefix(s, "*") && strings.HasSuffix(first, strings.TrimPrefix(s, "*"))) {
			return "~/" + first
		}
	}
	return ""
}

// checkUpload resolves file (symlinks included) and returns the real path if
// it is a regular file under one of roots and not under a secret directory of
// home (or under oko's own home). The caller uploads the returned path, so a
// link swapped in afterwards changes nothing.
func checkUpload(file string, roots []string, home string) (string, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("upload: %v", err)
	}
	if fi, err := os.Stat(real); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("upload: %s is not a regular file", file)
	}
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	if d := secretUnder(home, real); d != "" {
		return "", fmt.Errorf("upload: %s is under %s, which oko never uploads from", file, d)
	}
	if oh, err := filepath.EvalSymlinks(chrome.Home()); err == nil && within(oh, real) {
		return "", fmt.Errorf("upload: %s is under oko's own home, which oko never uploads from", file)
	}
	for _, r := range roots {
		if rr, err := filepath.EvalSymlinks(r); err == nil && within(rr, real) {
			return real, nil
		}
	}
	return "", fmt.Errorf("upload: %s is outside the current directory (which counts only below your home directory); "+
		"allow its directory with $OKO_UPLOAD_ROOTS (a path list)", file)
}

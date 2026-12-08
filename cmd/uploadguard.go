package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/iamnikolie/oko/internal/chrome"
)

// secretDirs are the entries of the home directory upload never reads from,
// even inside an allowed root. An entry ending in "*" is a prefix.
var secretDirs = []string{".ssh", ".aws", ".gnupg", ".oko", ".claude*", ".codex", ".config", ".netrc", ".docker"}

// uploadRoots is where upload may read from: the current directory and every
// directory in $OKO_UPLOAD_ROOTS (a path list, like $PATH).
func uploadRoots() []string {
	var roots []string
	if cwd, err := os.Getwd(); err == nil {
		roots = append(roots, cwd)
	}
	for _, r := range filepath.SplitList(os.Getenv("OKO_UPLOAD_ROOTS")) {
		if r != "" {
			roots = append(roots, r)
		}
	}
	return roots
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
		if first == s || (strings.HasSuffix(s, "*") && strings.HasPrefix(first, strings.TrimSuffix(s, "*"))) {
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
	return "", fmt.Errorf("upload: %s is outside the current directory; allow its directory with $OKO_UPLOAD_ROOTS (a path list)", file)
}

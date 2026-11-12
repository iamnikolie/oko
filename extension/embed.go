// Package extension carries the oko Chrome extension (MV3) inside the binary;
// 'oko ext path' writes it out for "Load unpacked".
package extension

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// Files is the unpacked extension.
//
//go:embed manifest.json background.js build.js restricted.js protocol.js popup.html popup.css popup.js cdp-policy.json icons/*.png
var Files embed.FS

// buildFile holds the build hash in the written folder.
const buildFile = "build.js"

var build = sync.OnceValue(func() string {
	var names []string
	_ = fs.WalkDir(Files, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && p != buildFile {
			names = append(names, p)
		}
		return nil
	})
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		b, _ := Files.ReadFile(n)
		h.Write([]byte(n))
		h.Write([]byte{0})
		h.Write(b)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
})

// Build is a hash of the extension files this binary carries: it changes with
// every change to the extension.
func Build() string { return build() }

// BuildJS is build.js as Write puts it in the folder.
func BuildJS() []byte {
	return []byte("// Written by oko: the hash of the extension files (see extension/build.js).\nexport const BUILD = '" + Build() + "';\n")
}

// Write puts the extension into dir for "Load unpacked", build.js last, so a
// worker that reads the new build finds every other new file in place. A
// file that already holds its content is left alone; any other is replaced
// in one rename. Chrome serves a loaded unpacked extension from this folder,
// so a file must never be half-written there.
func Write(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	err := fs.WalkDir(Files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == buildFile {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, p), 0o700)
		}
		b, err := Files.ReadFile(p)
		if err != nil {
			return err
		}
		return writeIfChanged(filepath.Join(dir, p), b)
	})
	if err != nil {
		return err
	}
	return writeIfChanged(filepath.Join(dir, buildFile), BuildJS())
}

func writeIfChanged(path string, b []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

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
	"strings"
	"sync"
	"syscall"
)

// Files is the unpacked extension.
//
//go:embed manifest.json background.js build.js restricted.js scrub.js protocol.js popup.html popup.css popup.js cdp-policy.json icons/*.png
var Files embed.FS

// buildFile holds the build hash in the written folder.
const buildFile = "build.js"

// buildOverride, set only with -ldflags -X (the e2e tests build an oko that
// claims another build), replaces the hash.
var buildOverride string

var build = sync.OnceValue(func() string {
	if buildOverride != "" {
		return buildOverride
	}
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
//
// Several oko processes write the folder at once ('oko ext path', 'ext
// pair', a starting bridge, maybe of different builds): the whole Write holds
// an exclusive lock on dir+".lock", so one build's files and build.js never
// mix with another's, and each file goes through a temporary of its own.
func Write(dir string) error { return write(dir, Files, BuildJS()) }

func write(dir string, files fs.FS, buildJS []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, err := lockDir(dir, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer unlock()
	// Under the lock no other writer is at work: a temporary still there was
	// left by one that died.
	_ = fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && isTemp(d.Name()) {
			_ = os.Remove(filepath.Join(dir, p))
		}
		return nil
	})
	err = fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == buildFile {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, p), 0o700)
		}
		b, err := fs.ReadFile(files, p)
		if err != nil {
			return err
		}
		return writeIfChanged(filepath.Join(dir, p), b)
	})
	if err != nil {
		return err
	}
	return writeIfChanged(filepath.Join(dir, buildFile), buildJS)
}

// lockDir takes a flock (how: LOCK_EX or LOCK_SH) on dir's lock file, next to
// the folder so Chrome never sees it.
func lockDir(dir string, how int) (func(), error) {
	f, err := os.OpenFile(filepath.Clean(dir)+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

const tempSuffix = ".oko-tmp"

func isTemp(name string) bool {
	return strings.HasPrefix(name, ".") && strings.HasSuffix(name, tempSuffix)
}

func writeIfChanged(path string, b []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*"+tempSuffix)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

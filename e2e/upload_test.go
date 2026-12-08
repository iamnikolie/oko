package e2e

import (
	"os"
	"path/filepath"
	"testing"
)

// upload hands a local file to a page, read by Chrome rather than by the
// agent's sandbox: only the cwd and $OKO_UPLOAD_ROOTS are allowed, symlinks
// resolved.
func TestUploadPathGuard(t *testing.T) {
	oko(t, "open", base+"/upload.html")

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Not under the cwd (the e2e dir) and not in $OKO_UPLOAD_ROOTS.
	must(t, oko(t, "!", "upload", "#f", outside), "OKO_UPLOAD_ROOTS")
	mustNot(t, oko(t, "text", "#out"), "got secret.txt")

	// An allowed root takes it.
	root := t.TempDir()
	ok := filepath.Join(root, "note.txt")
	if err := os.WriteFile(ok, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OKO_UPLOAD_ROOTS", root)
	oko(t, "upload", "#f", ok)
	must(t, oko(t, "text", "#out"), "got note.txt")

	// A symlink inside the root that points outside it is refused.
	link := filepath.Join(root, "innocent.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	oko(t, "reload")
	must(t, oko(t, "!", "upload", "#f", link), "OKO_UPLOAD_ROOTS")
	mustNot(t, oko(t, "text", "#out"), "got ")
}

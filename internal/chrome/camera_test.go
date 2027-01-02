package chrome

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A helper that outlives the browser may recreate the folder after it was
// deleted; the copy of the logins must still be gone at the end.
func TestRemoveCameraStaysGone(t *testing.T) {
	t.Setenv("OKO_HOME", t.TempDir())
	c, err := (&Profile{Name: "x"}).NewCamera()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for end := time.Now().Add(400 * time.Millisecond); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			_ = os.MkdirAll(c.UserDataDir(), 0o700)
			_ = os.WriteFile(filepath.Join(c.UserDataDir(), "late"), nil, 0o600)
		}
	}()
	c.RemoveCamera()
	<-done
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(c.Dir); err == nil {
		t.Fatal("the camera came back")
	}
}

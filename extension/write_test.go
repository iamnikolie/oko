package extension

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
)

// TestWriteHelper is not a test: TestWriteProcesses runs the test binary as
// a writer process with $OKO_TEST_WRITE_DIR set.
func TestWriteHelper(t *testing.T) {
	dir := os.Getenv("OKO_TEST_WRITE_DIR")
	if dir == "" {
		t.Skip("helper process only")
	}
	<-waitFile(os.Getenv("OKO_TEST_WRITE_GO"))
	if err := Write(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func waitFile(path string) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		for {
			if _, err := os.Stat(path); err == nil {
				close(ch)
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return ch
}

// TestWriteProcesses is the race from review T-351: many oko processes write
// the same fresh folder at once. Every one succeeds, a reader never sees a
// file that is not whole, and the folder ends as this build.
func TestWriteProcesses(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes")
	}
	dir := filepath.Join(t.TempDir(), "unpacked")
	start := filepath.Join(t.TempDir(), "go")
	const n = 32
	cmds := make([]*exec.Cmd, n)
	outs := make([]*bytes.Buffer, n)
	for i := range cmds {
		cmds[i] = exec.Command(os.Args[0], "-test.run=^TestWriteHelper$", "-test.count=1")
		cmds[i].Env = append(os.Environ(), "OKO_TEST_WRITE_DIR="+dir, "OKO_TEST_WRITE_GO="+start)
		outs[i] = new(bytes.Buffer)
		cmds[i].Stdout, cmds[i].Stderr = outs[i], outs[i]
		if err := cmds[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string][]byte{buildFile: BuildJS()}
	_ = fs.WalkDir(Files, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && p != buildFile {
			want[p], _ = Files.ReadFile(p)
		}
		return nil
	})
	stop := make(chan struct{})
	var torn atomic.Value
	var rd sync.WaitGroup
	rd.Add(1)
	go func() { // a reader that, like Chrome, takes no lock
		defer rd.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			for p, w := range want {
				if got, err := os.ReadFile(filepath.Join(dir, p)); err == nil && !bytes.Equal(got, w) {
					torn.Store(fmt.Sprintf("%s: %d bytes, want %d", p, len(got), len(w)))
				}
			}
		}
	}()
	if err := os.WriteFile(start, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	failed := 0
	for i, c := range cmds {
		if err := c.Wait(); err != nil {
			failed++
			t.Errorf("writer %d: %v: %s", i, err, outs[i])
		}
	}
	close(stop)
	rd.Wait()
	if failed > 0 {
		t.Fatalf("%d of %d writers failed", failed, n)
	}
	if v := torn.Load(); v != nil {
		t.Fatalf("a reader saw a file that is not whole: %v", v)
	}
	checkFolder(t, dir, want)
}

// fakeBuild is an extension of its own: files big enough that writing one
// takes a while, and a build.js naming it.
func fakeBuild(name string) (fstest.MapFS, map[string][]byte) {
	files := fstest.MapFS{}
	want := map[string][]byte{}
	for _, p := range []string{"background.js", "popup.js", "icons/a.png", "icons/b.png"} {
		b := bytes.Repeat([]byte(name+":"+p+";"), 64<<10/len(name+p))
		files[p] = &fstest.MapFile{Data: b}
		want[p] = b
	}
	files[buildFile] = &fstest.MapFile{Data: []byte("source")}
	want[buildFile] = []byte("export const BUILD = '" + name + "';\n")
	return files, want
}

// TestWriteBuildsDoNotMix: writers of two builds at once. A reader that
// holds the folder's lock always finds one whole build, build.js included,
// never a mix; so does the folder at the end.
func TestWriteBuildsDoNotMix(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "unpacked")
	fa, wa := fakeBuild("aaaa")
	fb, wb := fakeBuild("bbbb")
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 32; i++ {
		files, want := fa, wa
		if i%2 == 1 {
			files, want = fb, wb
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- write(dir, files, want[buildFile])
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	checks := 0
	for running := true; running; checks++ {
		select {
		case <-done:
			running = false
		default:
		}
		unlock, err := lockDir(dir, syscall.LOCK_SH)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, buildFile)); err == nil {
			got := readFolder(t, dir)
			if !sameFolder(got, wa) && !sameFolder(got, wb) {
				unlock()
				t.Fatalf("a mix of builds: build.js %q", got[buildFile])
			}
		}
		unlock()
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got := readFolder(t, dir)
	if !sameFolder(got, wa) && !sameFolder(got, wb) {
		t.Fatalf("the folder ends as a mix: build.js %q", got[buildFile])
	}
	t.Logf("%d locked reads", checks)
}

func readFolder(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	got := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		got[filepath.ToSlash(rel)], err = os.ReadFile(p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func sameFolder(got, want map[string][]byte) bool {
	if len(got) != len(want) {
		return false
	}
	for p, w := range want {
		if !bytes.Equal(got[p], w) {
			return false
		}
	}
	return true
}

func checkFolder(t *testing.T, dir string, want map[string][]byte) {
	t.Helper()
	got := readFolder(t, dir)
	for p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("left over: %s", p)
		}
	}
	for p, w := range want {
		if !bytes.Equal(got[p], w) {
			t.Errorf("%s: %d bytes, want %d", p, len(got[p]), len(w))
		}
	}
	if !strings.Contains(string(got[buildFile]), Build()) {
		t.Errorf("build.js %q", got[buildFile])
	}
}

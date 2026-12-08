package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConcatListEscapesQuotes(t *testing.T) {
	fr := []frame{{path: "/Users/o'brien/frames/1.jpg"}, {path: "/tmp/plain/2.jpg"}}
	got := concatList(fr, []time.Duration{time.Second, 500 * time.Millisecond})
	want := "file '/Users/o'\\''brien/frames/1.jpg'\nduration 1.000\n" +
		"file '/tmp/plain/2.jpg'\nduration 0.500\n" +
		"file '/tmp/plain/2.jpg'\n"
	if got != want {
		t.Fatalf("list:\n%s\nwant:\n%s", got, want)
	}
}

// With ffmpeg at hand, the list must really parse: a path with an apostrophe
// used to break the concat demuxer.
func TestConcatListReadByFFmpeg(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	dir := filepath.Join(t.TempDir(), "o'brien")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	jpg := filepath.Join(dir, "1.jpg")
	if out, err := exec.Command(ff, "-y", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=red:s=64x64", "-frames:v", "1", jpg).CombinedOutput(); err != nil {
		t.Skipf("cannot make a test frame: %v %s", err, out)
	}
	list := filepath.Join(dir, "frames.txt")
	if err := os.WriteFile(list, []byte(concatList([]frame{{path: jpg}}, []time.Duration{time.Second})), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(ff, "-y", "-loglevel", "error", "-f", "concat", "-safe", "0", "-i", list, filepath.Join(dir, "o.gif")).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg rejected the list: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

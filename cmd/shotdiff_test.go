package cmd

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makePNG(t *testing.T, w, h int, fill color.RGBA, boxes ...struct {
	r image.Rectangle
	c color.RGBA
}) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, fill)
		}
	}
	for _, bx := range boxes {
		for y := bx.r.Min.Y; y < bx.r.Max.Y; y++ {
			for x := bx.r.Min.X; x < bx.r.Max.X; x++ {
				img.SetRGBA(x, y, bx.c)
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCompareShotPNGIdenticalAndThreshold(t *testing.T) {
	dir := t.TempDir()
	white := color.RGBA{255, 255, 255, 255}
	before := filepath.Join(dir, "before.png")
	bBytes := makePNG(t, 100, 100, white)
	if err := os.WriteFile(before, bBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	res, diffBytes, err := compareShotPNG(before, bBytes, 8)
	if err != nil {
		t.Fatal(err)
	}
	if res.ChangedPixels != 0 || diffBytes != nil {
		t.Fatalf("identical images reported %d changed pixels", res.ChangedPixels)
	}

	// Slight antialiasing drift within threshold (<= 8) is ignored.
	nearWhite := color.RGBA{250, 252, 255, 255}
	aBytes := makePNG(t, 100, 100, nearWhite)
	res, diffBytes, err = compareShotPNG(before, aBytes, 8)
	if err != nil {
		t.Fatal(err)
	}
	if res.ChangedPixels != 0 || diffBytes != nil {
		t.Fatalf("within threshold reported %d changed pixels", res.ChangedPixels)
	}
	// Exact mode (threshold 0) catches it.
	res, diffBytes, err = compareShotPNG(before, aBytes, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.ChangedPixels != 10000 || len(diffBytes) == 0 {
		t.Fatalf("threshold 0 got %d changed", res.ChangedPixels)
	}
}

func TestCompareShotPNGRegionsAndResize(t *testing.T) {
	dir := t.TempDir()
	bg := color.RGBA{240, 240, 240, 255}
	red := color.RGBA{220, 20, 20, 255}
	blue := color.RGBA{20, 20, 220, 255}

	before := filepath.Join(dir, "before.png")
	if err := os.WriteFile(before, makePNG(t, 200, 200, bg), 0o600); err != nil {
		t.Fatal(err)
	}
	after := makePNG(t, 200, 200, bg,
		struct {
			r image.Rectangle
			c color.RGBA
		}{image.Rect(10, 10, 40, 30), red}, // 30x20 = 600 px
		struct {
			r image.Rectangle
			c color.RGBA
		}{image.Rect(120, 140, 180, 170), blue}, // 60x30 = 1800 px
	)

	res, diffBytes, err := compareShotPNG(before, after, 8)
	if err != nil {
		t.Fatal(err)
	}
	if res.ChangedPixels != 2400 {
		t.Fatalf("ChangedPixels = %d, want 2400", res.ChangedPixels)
	}
	if len(res.Regions) != 2 {
		t.Fatalf("Regions = %+v, want 2", res.Regions)
	}
	// Largest region first.
	if res.Regions[0].X != 120 || res.Regions[0].Y != 140 || res.Regions[0].W != 60 || res.Regions[0].H != 30 {
		t.Fatalf("region[0] = %+v, want 60x30@120,140", res.Regions[0])
	}
	if res.Regions[1].X != 10 || res.Regions[1].Y != 10 || res.Regions[1].W != 30 || res.Regions[1].H != 20 {
		t.Fatalf("region[1] = %+v, want 30x20@10,10", res.Regions[1])
	}
	if _, err := png.Decode(bytes.NewReader(diffBytes)); err != nil {
		t.Fatalf("diff png invalid: %v", err)
	}

	// Resized image reports resized flag and extra strip as changed.
	taller := makePNG(t, 200, 220, bg)
	res2, _, err := compareShotPNG(before, taller, 8)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.Resized || res2.ChangedPixels != 200*20 {
		t.Fatalf("resized result = %+v", res2)
	}
	res2.Shot = "/tmp/a.png"
	res2.DiffShot = "/tmp/a.diff.png"
	out := formatShotDiff(res2)
	if !strings.Contains(out, "resized 200x200 -> 200x220") {
		t.Fatalf("unexpected format:\n%s", out)
	}
}

func TestCheckDiffPaths(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.png")
	if err := os.WriteFile(base, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.png")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{base, link, filepath.Join(dir, ".", "base.png")} {
		if err := checkDiffPaths(base, out); err == nil {
			t.Errorf("out %s: want refusal", out)
		}
	}
	// The new shot's .diff.png would land on the baseline.
	diffBase := filepath.Join(dir, "a.diff.png")
	if err := os.WriteFile(diffBase, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkDiffPaths(diffBase, filepath.Join(dir, "a.png")); err == nil {
		t.Error("diff output over baseline: want refusal")
	}
	if err := checkDiffPaths(base, filepath.Join(dir, "after.png")); err != nil {
		t.Errorf("distinct paths refused: %v", err)
	}
}

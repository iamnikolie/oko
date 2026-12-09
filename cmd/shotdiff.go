package cmd

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type diffRegion struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	W      int `json:"w"`
	H      int `json:"h"`
	Pixels int `json:"pixels"`
}

type shotDiffResult struct {
	Shot          string       `json:"shot"`
	Before        string       `json:"before"`
	DiffShot      string       `json:"diff_shot,omitempty"`
	ChangedPixels int          `json:"changed_pixels"`
	TotalPixels   int          `json:"total_pixels"`
	Percent       float64      `json:"percent"`
	BeforeSize    string       `json:"before_size"`
	AfterSize     string       `json:"after_size"`
	Resized       bool         `json:"resized,omitempty"`
	Regions       []diffRegion `json:"regions,omitempty"`
	TotalRegions  int          `json:"total_regions,omitempty"`
}

const (
	diffTileSize   = 16
	diffMaxRegions = 10
)

type tileBox struct {
	dirty                  bool
	minX, minY, maxX, maxY int
	pixels                 int
}

// compareShotPNG compares beforePath against afterPNG pixel-by-pixel with per-channel
// tolerance threshold (0..255). When changed pixels > 0 it also encodes a diff PNG
// highlighting changed pixels in red over a dimmed after image.
func compareShotPNG(beforePath string, afterPNG []byte, threshold int) (*shotDiffResult, []byte, error) {
	if threshold < 0 {
		threshold = 0
	}
	if threshold > 255 {
		threshold = 255
	}
	bf, err := os.Open(beforePath)
	if err != nil {
		return nil, nil, fmt.Errorf("shot --diff: %w", err)
	}
	defer bf.Close()
	beforeImg, _, err := image.Decode(bf)
	if err != nil {
		return nil, nil, fmt.Errorf("shot --diff: decode %s: %w", beforePath, err)
	}
	afterImg, _, err := image.Decode(bytes.NewReader(afterPNG))
	if err != nil {
		return nil, nil, fmt.Errorf("shot --diff: decode new screenshot: %w", err)
	}

	bn, an := toNRGBA(beforeImg), toNRGBA(afterImg)
	bw, bh := bn.Rect.Dx(), bn.Rect.Dy()
	aw, ah := an.Rect.Dx(), an.Rect.Dy()
	w, h := max(bw, aw), max(bh, ah)
	total := w * h

	cols := (w + diffTileSize - 1) / diffTileSize
	rows := (h + diffTileSize - 1) / diffTileSize
	tiles := make([]tileBox, cols*rows)

	// px returns the pixel of one image (nil outside it).
	px := func(n *image.NRGBA, w, h, x, y int) []uint8 {
		if x >= w || y >= h {
			return nil
		}
		i := y*n.Stride + x*4
		return n.Pix[i : i+4 : i+4]
	}
	differs := func(pb, pa []uint8) bool {
		return pb == nil || pa == nil ||
			absDiff(pb[0], pa[0]) > threshold ||
			absDiff(pb[1], pa[1]) > threshold ||
			absDiff(pb[2], pa[2]) > threshold ||
			absDiff(pb[3], pa[3]) > threshold
	}

	changed := 0
	for y := 0; y < h; y++ {
		ty := y / diffTileSize
		for x := 0; x < w; x++ {
			if !differs(px(bn, bw, bh, x, y), px(an, aw, ah, x, y)) {
				continue
			}
			changed++
			tb := &tiles[ty*cols+x/diffTileSize]
			if !tb.dirty {
				tb.dirty = true
				tb.minX, tb.maxX = x, x
				tb.minY, tb.maxY = y, y
			} else {
				tb.minX, tb.maxX = min(tb.minX, x), max(tb.maxX, x)
				tb.minY, tb.maxY = min(tb.minY, y), max(tb.maxY, y)
			}
			tb.pixels++
		}
	}

	// The diff image, only when something changed: the after image dimmed
	// (the before one where only it has pixels), changed pixels in red.
	var canvas *image.NRGBA
	if changed > 0 {
		canvas = image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				pb, pa := px(bn, bw, bh, x, y), px(an, aw, ah, x, y)
				o := y*canvas.Stride + x*4
				switch {
				case differs(pb, pa):
					canvas.Pix[o], canvas.Pix[o+1], canvas.Pix[o+2] = 255, 48, 48
				default:
					canvas.Pix[o], canvas.Pix[o+1], canvas.Pix[o+2] = pa[0]/3, pa[1]/3, pa[2]/3
				}
				canvas.Pix[o+3] = 255
			}
		}
	}

	pct := 0.0
	if total > 0 {
		pct = math.Round(float64(changed)/float64(total)*10000) / 100
	}
	res := &shotDiffResult{
		Before:        beforePath,
		ChangedPixels: changed,
		TotalPixels:   total,
		Percent:       pct,
		BeforeSize:    fmt.Sprintf("%dx%d", bw, bh),
		AfterSize:     fmt.Sprintf("%dx%d", aw, ah),
		Resized:       bw != aw || bh != ah,
	}

	if changed == 0 {
		return res, nil, nil
	}

	regions := mergeDirtyTiles(tiles, cols, rows)
	res.TotalRegions = len(regions)
	if len(regions) > diffMaxRegions {
		regions = regions[:diffMaxRegions]
	}
	res.Regions = regions

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, nil, fmt.Errorf("shot --diff: encode diff png: %w", err)
	}
	return res, buf.Bytes(), nil
}

// toNRGBA returns img as non-premultiplied RGBA at origin (0,0), reading
// the pixel buffers of the decoder's usual types directly instead of one
// interface call and conversion per pixel.
func toNRGBA(img image.Image) *image.NRGBA {
	r := img.Bounds()
	if n, ok := img.(*image.NRGBA); ok && r.Min == (image.Point{}) {
		return n
	}
	out := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	switch src := img.(type) {
	case *image.RGBA:
		for y := 0; y < r.Dy(); y++ {
			si := src.PixOffset(r.Min.X, r.Min.Y+y)
			di := y * out.Stride
			for x := 0; x < r.Dx(); x++ {
				cr, cg, cb, ca := src.Pix[si], src.Pix[si+1], src.Pix[si+2], src.Pix[si+3]
				if ca != 0 && ca != 255 {
					cr = uint8(uint16(cr) * 255 / uint16(ca))
					cg = uint8(uint16(cg) * 255 / uint16(ca))
					cb = uint8(uint16(cb) * 255 / uint16(ca))
				}
				out.Pix[di], out.Pix[di+1], out.Pix[di+2], out.Pix[di+3] = cr, cg, cb, ca
				si += 4
				di += 4
			}
		}
	case *image.NRGBA:
		for y := 0; y < r.Dy(); y++ {
			copy(out.Pix[y*out.Stride:y*out.Stride+r.Dx()*4], src.Pix[src.PixOffset(r.Min.X, r.Min.Y+y):])
		}
	default:
		for y := 0; y < r.Dy(); y++ {
			for x := 0; x < r.Dx(); x++ {
				out.SetNRGBA(x, y, color.NRGBAModel.Convert(img.At(r.Min.X+x, r.Min.Y+y)).(color.NRGBA))
			}
		}
	}
	return out
}

func absDiff(a, b uint8) int {
	if a > b {
		return int(a - b)
	}
	return int(b - a)
}

func mergeDirtyTiles(tiles []tileBox, cols, rows int) []diffRegion {
	visited := make([]bool, len(tiles))
	var out []diffRegion
	queue := make([]int, 0, 32)
	for sy := 0; sy < rows; sy++ {
		for sx := 0; sx < cols; sx++ {
			start := sy*cols + sx
			if !tiles[start].dirty || visited[start] {
				continue
			}
			visited[start] = true
			queue = append(queue[:0], start)
			tb := tiles[start]
			minX, minY, maxX, maxY, px := tb.minX, tb.minY, tb.maxX, tb.maxY, 0
			for head := 0; head < len(queue); head++ {
				cur := queue[head]
				c := tiles[cur]
				px += c.pixels
				if c.minX < minX {
					minX = c.minX
				}
				if c.maxX > maxX {
					maxX = c.maxX
				}
				if c.minY < minY {
					minY = c.minY
				}
				if c.maxY > maxY {
					maxY = c.maxY
				}
				cx, cy := cur%cols, cur/cols
				for dy := -1; dy <= 1; dy++ {
					for dx := -1; dx <= 1; dx++ {
						if dx == 0 && dy == 0 {
							continue
						}
						nx, ny := cx+dx, cy+dy
						if nx < 0 || nx >= cols || ny < 0 || ny >= rows {
							continue
						}
						ni := ny*cols + nx
						if tiles[ni].dirty && !visited[ni] {
							visited[ni] = true
							queue = append(queue, ni)
						}
					}
				}
			}
			out = append(out, diffRegion{
				X:      minX,
				Y:      minY,
				W:      maxX - minX + 1,
				H:      maxY - minY + 1,
				Pixels: px,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pixels != out[j].Pixels {
			return out[i].Pixels > out[j].Pixels
		}
		if out[i].Y != out[j].Y {
			return out[i].Y < out[j].Y
		}
		return out[i].X < out[j].X
	})
	return out
}

// checkDiffPaths refuses a --diff baseline that the new shot or its .diff.png
// would overwrite before (or while) it is read, aliases included.
func checkDiffPaths(baseline, out string) error {
	abs, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	for _, p := range []string{abs, diffOutPath(abs)} {
		if samePath(baseline, p) {
			return fmt.Errorf("shot --diff: %s would overwrite the baseline %s; write the new shot elsewhere (-o)", p, baseline)
		}
	}
	return nil
}

// samePath reports whether a and b name the same file: the same file on disk
// when both exist, else the same cleaned path with symlinks resolved.
func samePath(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(fa, fb)
	}
	return resolvedPath(a) == resolvedPath(b)
}

func resolvedPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		return filepath.Join(dir, filepath.Base(abs))
	}
	return abs
}

func diffOutPath(shotPath string) string {
	if strings.HasSuffix(strings.ToLower(shotPath), ".png") {
		return shotPath[:len(shotPath)-4] + ".diff.png"
	}
	return shotPath + ".diff.png"
}

func formatShotDiff(r *shotDiffResult) string {
	var b strings.Builder
	fmt.Fprintln(&b, r.Shot)
	if r.ChangedPixels == 0 {
		fmt.Fprintln(&b, "diff 0.00% (identical)")
		return b.String()
	}
	sizeNote := ""
	if r.Resized {
		sizeNote = fmt.Sprintf(", resized %s -> %s", r.BeforeSize, r.AfterSize)
	}
	fmt.Fprintf(&b, "diff %.2f%% (%d px, %d region(s)%s)  %s\n", r.Percent, r.ChangedPixels, r.TotalRegions, sizeNote, r.DiffShot)
	for _, reg := range r.Regions {
		fmt.Fprintf(&b, "  %dx%d @ %d,%d (%d px)\n", reg.W, reg.H, reg.X, reg.Y, reg.Pixels)
	}
	if r.TotalRegions > len(r.Regions) {
		fmt.Fprintf(&b, "  ... +%d more regions\n", r.TotalRegions-len(r.Regions))
	}
	return b.String()
}

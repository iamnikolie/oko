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

	bb, ab := beforeImg.Bounds(), afterImg.Bounds()
	bw, bh := bb.Dx(), bb.Dy()
	aw, ah := ab.Dx(), ab.Dy()
	w, h := max(bw, aw), max(bh, ah)
	total := w * h

	cols := (w + diffTileSize - 1) / diffTileSize
	rows := (h + diffTileSize - 1) / diffTileSize
	tiles := make([]tileBox, cols*rows)

	var diffCanvas *image.RGBA
	changed := 0

	for y := 0; y < h; y++ {
		ty := y / diffTileSize
		for x := 0; x < w; x++ {
			inB := x < bw && y < bh
			inA := x < aw && y < ah
			var r1, g1, b1, a1 uint8
			var r2, g2, b2, a2 uint8
			if inB {
				c := color.NRGBAModel.Convert(beforeImg.At(bb.Min.X+x, bb.Min.Y+y)).(color.NRGBA)
				r1, g1, b1, a1 = c.R, c.G, c.B, c.A
			}
			if inA {
				c := color.NRGBAModel.Convert(afterImg.At(ab.Min.X+x, ab.Min.Y+y)).(color.NRGBA)
				r2, g2, b2, a2 = c.R, c.G, c.B, c.A
			}
			isDiff := !inB || !inA ||
				absDiff(r1, r2) > threshold ||
				absDiff(g1, g2) > threshold ||
				absDiff(b1, b2) > threshold ||
				absDiff(a1, a2) > threshold

			if isDiff {
				if diffCanvas == nil {
					diffCanvas = image.NewRGBA(image.Rect(0, 0, w, h))
					// Backfill unchanged pixels already scanned.
					for py := 0; py <= y; py++ {
						limitX := w
						if py == y {
							limitX = x
						}
						for px := 0; px < limitX; px++ {
							diffCanvas.SetRGBA(px, py, dimPixel(afterImg, ab, beforeImg, bb, px, py))
						}
					}
				}
				diffCanvas.SetRGBA(x, y, color.RGBA{R: 255, G: 48, B: 48, A: 255})
				changed++
				idx := ty*cols + x/diffTileSize
				tb := &tiles[idx]
				if !tb.dirty {
					tb.dirty = true
					tb.minX, tb.maxX = x, x
					tb.minY, tb.maxY = y, y
				} else {
					if x < tb.minX {
						tb.minX = x
					}
					if x > tb.maxX {
						tb.maxX = x
					}
					if y < tb.minY {
						tb.minY = y
					}
					if y > tb.maxY {
						tb.maxY = y
					}
				}
				tb.pixels++
			} else if diffCanvas != nil {
				diffCanvas.SetRGBA(x, y, color.RGBA{R: r2 / 3, G: g2 / 3, B: b2 / 3, A: 255})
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
	if err := png.Encode(&buf, diffCanvas); err != nil {
		return nil, nil, fmt.Errorf("shot --diff: encode diff png: %w", err)
	}
	return res, buf.Bytes(), nil
}

func dimPixel(afterImg image.Image, ab image.Rectangle, beforeImg image.Image, bb image.Rectangle, x, y int) color.RGBA {
	var c color.NRGBA
	switch {
	case x < ab.Dx() && y < ab.Dy():
		c = color.NRGBAModel.Convert(afterImg.At(ab.Min.X+x, ab.Min.Y+y)).(color.NRGBA)
	case x < bb.Dx() && y < bb.Dy():
		c = color.NRGBAModel.Convert(beforeImg.At(bb.Min.X+x, bb.Min.Y+y)).(color.NRGBA)
	}
	return color.RGBA{R: c.R / 3, G: c.G / 3, B: c.B / 3, A: 255}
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

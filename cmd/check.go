package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/iamnikolie/oko/internal/chrome"
	"github.com/spf13/cobra"
)

type checkBox struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

type checkOverflowEl struct {
	Selector  string   `json:"selector"`
	Box       checkBox `json:"box"`
	RightOver int      `json:"right_over,omitempty"`
	LeftOver  int      `json:"left_over,omitempty"`
}

type checkBrokenImg struct {
	Selector string   `json:"selector"`
	Alt      string   `json:"alt,omitempty"`
	Src      string   `json:"src"`
	Box      checkBox `json:"box"`
}

type checkOccluded struct {
	Selector  string   `json:"selector"`
	Label     string   `json:"label,omitempty"`
	Box       checkBox `json:"box"`
	CoveredBy string   `json:"covered_by"`
	CoverBox  checkBox `json:"cover_box"`
}

type checkClippedDialog struct {
	Selector string   `json:"selector"`
	Label    string   `json:"label,omitempty"`
	Box      checkBox `json:"box"`
	Edges    []string `json:"edges"`
}

type checkViewport struct {
	W int `json:"w"`
	H int `json:"h"`
}

type checkResult struct {
	Viewport              checkViewport        `json:"viewport"`
	ScrollWidth           int                  `json:"scroll_width"`
	OverflowPx            int                  `json:"overflow_px"`
	OverflowElements      []checkOverflowEl    `json:"overflow_elements,omitempty"`
	TotalOverflowElements int                  `json:"total_overflow_elements,omitempty"`
	BrokenImages          []checkBrokenImg     `json:"broken_images,omitempty"`
	TotalBrokenImages     int                  `json:"total_broken_images,omitempty"`
	Occluded              []checkOccluded      `json:"occluded,omitempty"`
	TotalOccluded         int                  `json:"total_occluded,omitempty"`
	ClippedDialogs        []checkClippedDialog `json:"clipped_dialogs,omitempty"`
	TotalClippedDialogs   int                  `json:"total_clipped_dialogs,omitempty"`
}

func (r checkResult) issueCount() int {
	n := r.TotalBrokenImages + r.TotalOccluded + r.TotalClippedDialogs
	if r.OverflowPx > 0 {
		n++
	}
	return n
}

func formatCheckResult(r checkResult) string {
	if r.issueCount() == 0 {
		return fmt.Sprintf("ok (%dx%d, no layout issues)\n", r.Viewport.W, r.Viewport.H)
	}
	var b strings.Builder
	if r.OverflowPx > 0 {
		fmt.Fprintf(&b, "overflow +%dpx (scroll %d > viewport %d)\n", r.OverflowPx, r.ScrollWidth, r.Viewport.W)
		for _, el := range r.OverflowElements {
			var dir []string
			if el.RightOver > 0 {
				dir = append(dir, fmt.Sprintf("right +%dpx", el.RightOver))
			}
			if el.LeftOver > 0 {
				dir = append(dir, fmt.Sprintf("left -%dpx", el.LeftOver))
			}
			fmt.Fprintf(&b, "  %s  box %dx%d @ %d,%d (%s)\n", oneLine(el.Selector), el.Box.W, el.Box.H, el.Box.X, el.Box.Y, strings.Join(dir, ", "))
		}
		if r.TotalOverflowElements > len(r.OverflowElements) {
			fmt.Fprintf(&b, "  ... +%d more\n", r.TotalOverflowElements-len(r.OverflowElements))
		}
	}
	if r.TotalBrokenImages > 0 {
		fmt.Fprintf(&b, "broken images (%d)\n", r.TotalBrokenImages)
		for _, img := range r.BrokenImages {
			alt := ""
			if img.Alt != "" {
				alt = " alt=" + quoteField(img.Alt)
			}
			fmt.Fprintf(&b, "  %s%s  src=%s  box %dx%d @ %d,%d\n", oneLine(img.Selector), alt, quoteField(img.Src), img.Box.W, img.Box.H, img.Box.X, img.Box.Y)
		}
		if r.TotalBrokenImages > len(r.BrokenImages) {
			fmt.Fprintf(&b, "  ... +%d more\n", r.TotalBrokenImages-len(r.BrokenImages))
		}
	}
	if r.TotalOccluded > 0 {
		fmt.Fprintf(&b, "occluded interactive (%d)\n", r.TotalOccluded)
		for _, oc := range r.Occluded {
			lbl := ""
			if oc.Label != "" {
				lbl = " " + quoteField(oc.Label)
			}
			fmt.Fprintf(&b, "  %s%s  box %dx%d @ %d,%d  covered by %s\n", oneLine(oc.Selector), lbl, oc.Box.W, oc.Box.H, oc.Box.X, oc.Box.Y, oneLine(oc.CoveredBy))
		}
		if r.TotalOccluded > len(r.Occluded) {
			fmt.Fprintf(&b, "  ... +%d more\n", r.TotalOccluded-len(r.Occluded))
		}
	}
	if r.TotalClippedDialogs > 0 {
		fmt.Fprintf(&b, "clipped dialogs (%d)\n", r.TotalClippedDialogs)
		for _, d := range r.ClippedDialogs {
			lbl := ""
			if d.Label != "" {
				lbl = " " + quoteField(d.Label)
			}
			fmt.Fprintf(&b, "  %s%s  box %dx%d @ %d,%d  clipped %s\n", oneLine(d.Selector), lbl, d.Box.W, d.Box.H, d.Box.X, d.Box.Y, strings.Join(d.Edges, ", "))
		}
	}
	return b.String()
}

var checkFail bool

var checkCmd = &cobra.Command{
	Use:   "check",
	Short: "Audit layout invariants: horizontal overflow, broken images, occluded controls, clipped dialogs",
	Long: "Runs one DOM/layout pass in the current tab with zero screenshots:\n" +
		"  - horizontal overflow (scrollWidth > viewport) and offending elements\n" +
		"  - broken visible <img> elements (complete && naturalWidth == 0)\n" +
		"  - interactive elements in the viewport covered by another element\n" +
		"  - open dialogs/modals extending past the viewport edges\n" +
		"Pass --fail to exit non-zero when issues are found.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return run(func(s *session) error {
			p, err := s.page()
			if err != nil {
				return err
			}
			s.looked = true
			raw, err := evalJSON(p, chrome.CheckJS)
			if err != nil {
				return err
			}
			var res checkResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			if jsonOutput {
				if err := printJSON(res); err != nil {
					return err
				}
			} else {
				fmt.Fprint(stdout, formatCheckResult(res))
			}
			if checkFail && res.issueCount() > 0 {
				return errors.New("layout check failed")
			}
			return nil
		})
	},
}

func init() {
	checkCmd.Flags().BoolVar(&checkFail, "fail", false, "exit non-zero when layout issues are found")
	rootCmd.AddCommand(checkCmd)
}

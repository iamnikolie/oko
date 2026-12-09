package cmd

import (
	"strings"
	"testing"
)

func TestFormatCheckResult(t *testing.T) {
	var clean checkResult
	clean.Viewport.W, clean.Viewport.H = 1280, 720
	if got := formatCheckResult(clean); got != "ok (1280x720, no layout issues)\n" {
		t.Fatalf("clean = %q", got)
	}

	r := checkResult{
		ScrollWidth: 1500,
		OverflowPx:  220,
		OverflowElements: []checkOverflowEl{
			{Selector: "div.wide", Box: checkBox{10, 20, 1490, 50}, RightOver: 220},
		},
		TotalOverflowElements: 1,
		BrokenImages: []checkBrokenImg{
			{Selector: "img.hero", Alt: "Banner", Src: "/nope.png", Box: checkBox{0, 0, 100, 40}},
		},
		TotalBrokenImages: 1,
		Occluded: []checkOccluded{
			{Selector: "button#pay", Label: "Pay", Box: checkBox{20, 80, 90, 32}, CoveredBy: "div.overlay"},
		},
		TotalOccluded: 1,
		ClippedDialogs: []checkClippedDialog{
			{Selector: "dialog.sheet", Box: checkBox{900, 10, 500, 300}, Edges: []string{"right +120px"}},
		},
		TotalClippedDialogs: 1,
	}
	r.Viewport.W, r.Viewport.H = 1280, 720
	if r.issueCount() != 4 {
		t.Fatalf("issueCount = %d, want 4", r.issueCount())
	}
	out := formatCheckResult(r)
	for _, want := range []string{
		"overflow +220px",
		"div.wide",
		"broken images (1)",
		"img.hero",
		"occluded interactive (1)",
		"covered by div.overlay",
		"clipped dialogs (1)",
		"clipped right +120px",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

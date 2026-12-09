package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckLayout(t *testing.T) {
	oko(t, "open", base+"/check-clean.html")
	out := oko(t, "check")
	must(t, out, "ok (", "no layout issues")
	oko(t, "check", "--fail")

	oko(t, "open", base+"/check.html")
	out = oko(t, "check")
	must(t, out,
		"overflow +",
		"div.wide",
		"broken images (1)",
		"BrokenHero",
		"occluded interactive (1)",
		"button#pay",
		"covered by div.blocker",
		"clipped dialogs (1)",
		"dialog.sheet",
	)
	oko(t, "!", "check", "--fail")

	raw := oko(t, "check", "--json")
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("check --json invalid: %v\n%s", err, raw)
	}
}

func TestShotDiff(t *testing.T) {
	dir := t.TempDir()
	before := filepath.Join(dir, "before.png")
	afterSame := filepath.Join(dir, "same.png")
	afterChanged := filepath.Join(dir, "changed.png")

	oko(t, "open", base+"/check-clean.html")
	oko(t, "shot", "-o", before)

	out := oko(t, "shot", "-o", afterSame, "--diff", before)
	must(t, out, "diff 0.00% (identical)")
	if _, err := os.Stat(filepath.Join(dir, "same.diff.png")); !os.IsNotExist(err) {
		t.Fatal("diff png should not be written when identical")
	}

	oko(t, "eval", `() => { document.getElementById('swatch').style.background = '#dd2222'; }`)
	out = oko(t, "shot", "-o", afterChanged, "--diff", before)
	must(t, out, "region(s)", "changed.diff.png")
	if _, err := os.Stat(filepath.Join(dir, "changed.diff.png")); err != nil {
		t.Fatalf("diff png missing: %v", err)
	}
	if strings.Contains(out, "0.00%") {
		t.Fatalf("expected non-zero diff:\n%s", out)
	}

	// The new shot never overwrites the baseline it is compared with.
	orig, err := os.ReadFile(before)
	if err != nil {
		t.Fatal(err)
	}
	out = oko(t, "!", "shot", "-o", before, "--diff", before)
	must(t, out, "overwrite the baseline")
	if now, _ := os.ReadFile(before); !bytes.Equal(now, orig) {
		t.Fatal("baseline was overwritten")
	}
}

// A form control's typed value never becomes its label in the report.
func TestCheckKeepsValuesOut(t *testing.T) {
	const secret = "hunter2-do-not-print"
	oko(t, "open", base+"/check-secret.html")
	oko(t, "eval", `() => { document.getElementById('pw').value = '`+secret+`'; }`)
	out := oko(t, "check")
	must(t, out, "occluded interactive (1)", "input#pw")
	mustNot(t, out, secret)
	raw := oko(t, "check", "--json")
	must(t, raw, `"input#pw"`)
	mustNot(t, raw, secret)
}

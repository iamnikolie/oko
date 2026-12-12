package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordActions(t *testing.T) {
	file := filepath.Join(t.TempDir(), "actions.json")
	oko(t, "open", base+"/actions.html?private=ignored")
	oko(t, "record", "start", "--actions")
	oko(t, "fill", "#customer", "ValueMustStayPrivate")
	oko(t, "click", "#priority")
	oko(t, "click", "#review")
	oko(t, "record", "stop", "-o", file, "--expect", "Ready for")
	b, e := os.ReadFile(file)
	if e != nil || strings.Contains(string(b), "ValueMustStayPrivate") || strings.Contains(string(b), "private=ignored") {
		t.Fatalf("unexpected recording: %v %s", e, b)
	}
	var flow struct {
		Steps []map[string]any `json:"steps"`
	}
	if e = json.Unmarshal(b, &flow); e != nil || len(flow.Steps) != 3 {
		t.Fatalf("steps %s: %v", b, e)
	}
	oko(t, "!", "replay", file)
	oko(t, "replay", file, "--set", "customer=Mira")
	if result := oko(t, "text", "output"); !strings.Contains(result, "Ready for Mira") {
		t.Fatal(result)
	}
	for _, fmt := range []string{"skill", "playwright"} {
		if out := oko(t, "export", file, "--to", fmt); !strings.Contains(out, "customer") {
			t.Fatal(out)
		}
	}
	changed := strings.ReplaceAll(string(b), "review\\\"", "retired\\\"")
	if changed == string(b) {
		t.Fatalf("selector not found: %s", b)
	}
	if e = os.WriteFile(file, []byte(changed), 0600); e != nil {
		t.Fatal(e)
	}
	if s := oko(t, "!", "replay", file, "--set", "customer=Mira"); !strings.Contains(s, "suggested") {
		t.Fatal(s)
	}
	oko(t, "replay", file, "--set", "customer=Leo", "--heal")
	if s := oko(t, "text", "output"); !strings.Contains(s, "Leo") {
		t.Fatal(s)
	}
}

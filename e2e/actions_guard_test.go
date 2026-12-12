package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestActionExportRetry(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "saved.json")
	oko(t, "open", base+"/actions.html")
	oko(t, "record", "start", "--actions")
	oko(t, "fill", "#customer", "ValueMustStayPrivate")
	oko(t, "!", "record", "stop", "-o", file+".gif")
	oko(t, "click", "#review")
	oko(t, "!", "record", "stop", "-o", filepath.Join(dir, "missing", "test.json"))
	ok := oko(t, "record", "stop", "-o", file, "--json")
	if !json.Valid([]byte(ok)) {
		t.Fatal(ok)
	}
	if data, e := os.ReadFile(file); e != nil || strings.Contains(string(data), "ValueMustStayPrivate") {
		t.Fatal(e)
	}
	oko(t, "!", "export", file, "--to", "skill", "-o", file)
	oko(t, "!", "replay", file, "--set", "customer=Mira", "--set", "customer=Other")
	oko(t, "!", "replay", file, "--set", "customer=Mira", "--set", "typo=bad")
	oko(t, "open", alt+"/actions.html")
	oko(t, "!", "replay", file, "--set", "customer=Dani")
	if text := oko(t, "text", "output"); strings.Contains(text, "Dani") {
		t.Fatal("acted on other origin")
	}
}
func TestActionAmbiguousTargets(t *testing.T) {
	url := base + "/actions.html"
	file := filepath.Join(t.TempDir(), "ambiguous.json")
	flow := map[string]any{"version": 1, "url": url, "steps": []any{map[string]any{"action": "click", "tag": "button", "label": "Prepare order", "selectors": []string{"#review", "#copy"}, "path": "/actions.html"}}}
	b, _ := json.Marshal(flow)
	if e := os.WriteFile(file, b, 0600); e != nil {
		t.Fatal(e)
	}
	oko(t, "open", url)
	oko(t, "eval", `()=>{let b=document.querySelector('button'); const other=b.cloneNode(true);other.id='copy';b.after(other);document.addEventListener("click",()=>window.acted=true,true)}`)
	oko(t, "!", "replay", file, "--here", "--heal", "--timeout", "1500ms")
	if text := oko(t, "eval", "Boolean(window.acted)"); !strings.Contains(text, "false") {
		t.Fatal(text)
	}
}

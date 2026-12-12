package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestQAImpact(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_COMMITTER_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.test", "GIT_COMMITTER_EMAIL=test@example.test", "GIT_CONFIG_GLOBAL=/dev/null")
		b, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %v %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q")
	q := &qaProject{root: filepath.Join(dir, ".qa")}
	put := func(path, data string) {
		f := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(f), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(".qa/product-map.yaml", "features:\n- {id: order, paths: [src/order/]}\n- {id: users, paths: [src/users/]}\n")
	put(".qa/cases/a.yaml", "id: A\ntitle: Orders\nfeature: order\nsteps: [{action: open, target: /}]\n")
	put(".qa/cases/b.yaml", "id: B\ntitle: Users\nfeature: users\nsteps: [{action: open, target: /}]\n")
	put(".qa/cases/c.yaml", "id: C\ntitle: Smoke\ntags: [smoke]\nsteps: [{action: open, target: /}]\n")
	commit := func() { git("add", "."); git("commit", "-qm", "Update fixture") }
	commit()
	t.Setenv("CI_MERGE_REQUEST_DIFF_BASE_SHA", git("rev-parse", "HEAD"))
	put("src/order/new.go", "package order")
	commit()
	got, err := q.selectCases(nil, qaFilter{Changed: "mr"})
	if err != nil || len(got) != 2 || got[0].ID != "A" || got[1].ID != "C" {
		t.Fatal(got, err)
	}
	put("shared.go", "package core")
	commit()
	got, err = q.selectCases(nil, qaFilter{Changed: "mr"})
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
}
func TestQAAssertionsAndExport(t *testing.T) {
	for _, args := range [][]string{{}, {"unknown"}, {"value", "input"}, {"count", "a", "-1"}, {"response", "POST", "/", "999"}, {"visual", "../escape", "1"}, {"visual", "b", "NaN"}} {
		if qaValidateAssert(args) == nil {
			t.Fatal(args)
		}
	}
	q := qaProject{cfg: qaConfig{Base: "http://localhost:3000", Roles: []string{"default"}}}
	var c qaCase
	if err := qaRead("../examples/qa/order.yaml", &c); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OKO_QA_PARAM_customer", "DO_NOT_EXPORT")
	out, err := q.playwright(c)
	if err != nil || strings.Contains(out, "DO_NOT_EXPORT") || strings.Contains(out, "Mira") || !strings.Contains(out, "{{customer}}") {
		t.Fatal(err)
	}
	c.Steps[0].Destructive = true
	if _, e := q.playwright(c); e == nil {
		t.Fatal("exported destructive case")
	}
}
func TestQACasePreflight(t *testing.T) {
	q := qaProject{r: qaRun{Base: "https://site.test", Roles: []string{"owner"}}}
	for _, u := range []string{"//other.test", "https://site.test:1234", "javascript:void(0)", `/\\else`, "https://someone@site.test/"} {
		if _, err := q.resolve(u); err == nil {
			t.Fatal(u)
		}
	}
	for _, st := range []qaSpec{{Action: "click", Target: "#save"}, {Action: "assert", Args: []string{"text", "{{missing}}"}}, {Action: "assert", Role: "unknown", Args: []string{"visible", "a"}}} {
		if _, err := q.compile(qaCase{Steps: []qaSpec{st}}, nil, map[string]bool{}); err == nil {
			t.Fatal(st)
		}
	}
}

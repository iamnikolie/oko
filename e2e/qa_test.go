package e2e

import (
	"encoding/json"
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func qaCLI(t *testing.T, fail bool, args ...string) string {
	t.Helper()
	c := exec.Command(bin, append([]string{"--timeout", "4s"}, args...)...)
	var errout strings.Builder
	c.Stderr = &errout
	out, err := c.Output()
	if (err != nil) != fail {
		t.Fatalf("%v %v %s %.550s", args, err, errout.String(), out)
	}
	return string(out)
}
func qaWorkspace(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".qa")
	t.Setenv("OKO_QA_DIR", dir)
	t.Setenv("OKO_SESSION", "qa-"+filepath.Base(filepath.Dir(filepath.Dir(dir))))
	qaCLI(t, false, "qa", "init", "--base-url", base, "--roles", "owner,viewer")
	return dir
}
func qaFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func qaPut(t *testing.T, name, data string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestQAExploration(t *testing.T) {
	dir := qaWorkspace(t)
	qaCLI(t, false, "qa", "run", "start", "--name", "Orders", "--video")
	qaCLI(t, false, "qa", "case", "start", "ORDER-1")
	qaCLI(t, false, "qa", "step", "Enter customer")
	qaCLI(t, false, "open", "/actions.html?discard=ignored")
	qaCLI(t, false, "assert", "visible", "#customer")
	qaCLI(t, false, "fill", "#customer", "InputMustStayPrivate")
	qaCLI(t, false, "assert", "value", "#customer", "InputMustStayPrivate")
	qaCLI(t, false, "qa", "role", "viewer")
	qaCLI(t, false, "open", "/actions.html")
	qaCLI(t, false, "assert", "value", "#customer", "")
	must(t, qaCLI(t, false, "qa", "case", "finish"), "PASS")
	out := qaCLI(t, false, "qa", "run", "finish")
	must(t, out, "PASS", "report.html")
	files, _ := filepath.Glob(filepath.Join(dir, "runs", "*", "events.jsonl"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	events := qaFile(t, files[0])
	must(t, events, "Enter customer", "viewer", "clip.gif", "input_3")
	mustNot(t, events, "InputMustStayPrivate", "discard", "ignored")
	if len(strings.Split(strings.TrimSpace(events), "\n")) != 6 {
		t.Fatal(events)
	}
	run := filepath.Dir(files[0])
	for _, file := range []string{"evidence/0003-clip.gif", "evidence/0003-after.png", "report.html", "report.md", "junit.xml", "run.json"} {
		if st, err := os.Stat(filepath.Join(run, file)); err != nil || st.Size() == 0 {
			t.Fatal(file, err)
		}
	}
	qaCLI(t, false, "qa", "case", "save", "--from-run", "last")
	draft := qaFile(t, filepath.Join(dir, "cases", "ORDER-1.yaml"))
	must(t, draft, "draft: true", "input_3")
	mustNot(t, draft, "InputMustStayPrivate", "discard")
	qaCLI(t, true, "qa", "run", "ORDER-1")
}
func TestQASuite(t *testing.T) {
	dir := qaWorkspace(t)
	qaPut(t, filepath.Join(dir, "product-map.yaml"), `features:
 - id: orders
   title: Orders
   requirements: [R1,R2]
   paths: [src/orders/]
`)
	qaPut(t, filepath.Join(dir, "fixtures", "order.yaml"), "customer: Ana\n")
	file := filepath.Join(dir, "cases", "order.yaml")
	spec := `id: ORDER-1
title: Order review
feature: orders
tags: [smoke]
priority: critical
requirements: [R1]
fixture: order
setup:
 - {action: open, target: /actions.html}
steps:
 - {action: assert, args: [response, GET, /actions.html, '200']}
 - {action: fill, target: '#customer', value: '{{customer}}'}
 - {action: assert, args: [value, '#customer', '{{customer}}']}
 - {action: click, target: '#review'}
 - {action: assert, args: [text, 'Ready for {{customer}}']}
 - {action: assert, args: [no-console-errors]}
 - {action: assert, args: [count, 'button', '1']}
 - {action: assert, args: [enabled, '#review']}
 - {action: assert, args: [unchecked, '#priority']}
 - {action: assert, args: [accessible-names]}
 - {action: assert, args: [load-under, '60000']}
 - {action: assert, args: [no-layout-issues]}
 - {action: assert, args: [hidden, '#obsolete']}
cleanup:
 - {action: reload}
`
	qaPut(t, file, spec)
	must(t, qaCLI(t, false, "qa", "plan", "--suite", "smoke"), "ORDER-1")
	must(t, qaCLI(t, false, "qa", "run", "--suite", "smoke", "--set", "customer=Mira"), "PASS")
	qaPut(t, file, strings.Replace(spec, "60000", "1", 1))
	must(t, qaCLI(t, true, "qa", "run", "--tag", "critical"), "FAIL")
	must(t, qaCLI(t, false, "qa", "compare", "last", "previous"), "changed_test", "ORDER-1")
	must(t, qaCLI(t, false, "qa", "coverage"), "R2", `"failed": 1`)
	for _, format := range []string{"gitlab", "fibery"} {
		data := qaCLI(t, false, "qa", "bugs", "--format", format)
		if !json.Valid([]byte(data)) {
			t.Fatal(data)
		}
		must(t, data, "Expected", "Actual", "load-under")
	}
	report := strings.TrimSpace(qaCLI(t, false, "qa", "report", "--junit"))
	var suite struct {
		Failures int `xml:"failures,attr"`
	}
	if err := xml.Unmarshal([]byte(qaFile(t, report)), &suite); err != nil || suite.Failures != 1 {
		t.Fatal(err, suite)
	}
	must(t, qaFile(t, filepath.Join(filepath.Dir(report), "events.jsonl")), `"phase":"cleanup"`)
	qaPut(t, file, spec)
	must(t, qaCLI(t, false, "qa", "run", "--failed"), "PASS")
	must(t, qaCLI(t, false, "qa", "compare"), "changed_test")
}
func TestQABoundaries(t *testing.T) {
	dir := qaWorkspace(t)
	file := filepath.Join(dir, "cases", "bad.yaml")
	spec := "id: BAD\ntitle: Invalid\nsteps:\n - {action: open, target: /actions.html}\n - {action: assert, args: [visible, main]}\n"
	for _, extra := range []string{" - {action: open, target: " + alt + "/actions.html}\n", " - {action: click, target: '#review', destructive: true}\n", " - {action: fill, target: '#customer', value: '{{missing}}'}\n", " - {action: click, targte: '#bogus'}\n"} {
		qaPut(t, file, spec+extra)
		qaCLI(t, true, "qa", "run", "BAD")
	}
	if files, _ := os.ReadDir(filepath.Join(dir, "runs")); len(files) != 0 {
		t.Fatal(files)
	}
	qaCLI(t, false, "qa", "run", "start")
	qaCLI(t, true, "qa", "run", "start")
	qaCLI(t, false, "qa", "case", "start", "OBS")
	qaCLI(t, true, "open", alt+"/actions.html")
	qaCLI(t, false, "open", "/actions.html")
	qaCLI(t, true, "eval", "1")
	must(t, qaCLI(t, false, "qa", "case", "finish"), "INCOMPLETE")
	must(t, qaCLI(t, true, "qa", "run", "finish"), "INCOMPLETE")
}

func TestQAVisualAndDiscovery(t *testing.T) {
	dir := qaWorkspace(t)
	qaCLI(t, false, "qa", "run", "start")
	qaCLI(t, false, "qa", "case", "start", "VISUAL")
	qaCLI(t, false, "open", "/actions.html")
	must(t, qaCLI(t, false, "qa", "discover"), "Prepare order", "/actions.html")
	qaCLI(t, false, "qa", "baseline", "orders")
	qaCLI(t, false, "assert", "visual", "orders", "0")
	snapshot := qaCLI(t, false, "snap")
	customer := ref(t, snapshot, `textbox "Customer"`)
	qaCLI(t, false, "fill", customer, "Pat")
	qaCLI(t, false, "click", "#review", "--wait-text", "Ready")
	qaCLI(t, true, "assert", "visual", "orders", "0")
	must(t, qaCLI(t, true, "qa", "run", "finish"), "FAIL")
	qaCLI(t, false, "qa", "case", "save", "QA-DRAFT")
	draft := qaFile(t, filepath.Join(dir, "cases", "QA-DRAFT.yaml"))
	must(t, draft, "customer", "wait_text: Ready")
	files, _ := filepath.Glob(filepath.Join(dir, "runs", "*", "evidence", "*-diff.png"))
	if len(files) != 1 {
		t.Fatal(files)
	}
}

func TestQASuggestionOnly(t *testing.T) {
	dir := qaWorkspace(t)
	qaPut(t, filepath.Join(dir, "cases", "moved.yaml"), `id: MOVED
title: Changed selector
steps:
  - {action: open, target: /actions.html}
  - {action: click, target: '#old-review', label: Prepare order}
  - {action: assert, args: [visible, main]}
`)
	qaCLI(t, true, "qa", "run", "MOVED")
	files, _ := filepath.Glob(filepath.Join(dir, "runs", "*", "events.jsonl"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	events := qaFile(t, files[0])
	must(t, events, "suggestion", "review")
	mustNot(t, events, "visible")
}

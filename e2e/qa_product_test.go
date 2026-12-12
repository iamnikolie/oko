package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQAProduct(t *testing.T) {
	dir := qaWorkspace(t)
	t.Setenv("OKO_QA_BUILD", "b1")
	t.Setenv("OKO_QA_ENVIRONMENT", "e1")
	qaPut(t, filepath.Join(dir, "product-map.yaml"), "features:\n- {id: order, requirements: [TOTAL], roles: [owner, viewer]}\n")
	spec := `id: GRID
title: Verify order
feature: order
requirements: [TOTAL]
examples:
 first: {key: O-1, total: '123.40'}
 second: {key: O-2, total: '0.005'}
steps:
 - {action: open, target: /qa-controls.html}
 - {action: viewport, target: 390x844}
 - {action: assert, args: [ready, '#ref']}
 - {action: fill, target: '#ref', value: '{{ref}}'}
 - {action: assert, args: [focus-within, main]}
 - {action: capture, target: '#ref', args: [saved, value]}
 - {action: click, target: '#clean'}
 - {action: assert, args: [blur-value, '#ref', '{{saved}}']}
 - {action: assert, args: [cell, '#orders', Key, '{{key}}', Total, '{{total}}']}
 - {action: assert, args: [money, 'tbody tr:last-child td:last-child', '0.00', en-US, '2', half-even]}
 - {action: network, target: offline}
 - {action: network, target: online}
 - {action: open, target: /qa-controls.html, role: viewer}
 - {action: assert, args: [value, '#ref', '']}
 - {action: assert, args: [exact-text, 'tbody tr:first-child td:last-child', '123.40']}
`
	file := filepath.Join(dir, "cases", "grid.yaml")
	qaPut(t, file, spec)
	must(t, qaCLI(t, false, "qa", "plan"), "unresolved", "ref", "GRID-first", "GRID-second")
	t.Setenv("OKO_QA_PARAM_ref", "PrivateValue")
	out := qaCLI(t, false, "qa", "run", "--strict")
	var result struct{ Run, Report string }
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Dir(result.Report)
	mustNot(t, qaFile(t, filepath.Join(runDir, "run.json")), "PrivateValue")
	must(t, qaCLI(t, false, "qa", "coverage", result.Run), `"passed": 2`)
	must(t, qaCLI(t, false, "qa", "decision", result.Run), "eligible")
	path := strings.TrimSpace(qaCLI(t, false, "qa", "report", result.Run, "--portable"))
	html := qaFile(t, path)
	must(t, html, "data:image/png;base64,", "GRID-first")
	mustNot(t, html, "PrivateValue", `href="evidence/`, `src="evidence/`)
	if err := os.Remove(filepath.Join(runDir, "evidence", "0001-after.png")); err != nil {
		t.Fatal(err)
	}
	must(t, qaCLI(t, true, "qa", "decision", result.Run), "evidence")
	qaPut(t, file, strings.Replace(spec, "total: '123.40'", "total: '23.40'", 1))
	must(t, qaCLI(t, false, "qa", "coverage", result.Run), `"passed": 1`)
	must(t, qaCLI(t, true, "qa", "run", "--from-run", result.Run, "GRID-first", "--strict"), "changed_test")
}

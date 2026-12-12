package cmd

import (
	"strings"
	"testing"
)

func TestBatchPreflight(t *testing.T) {
	for _, raw := range []string{
		"[]", "{}", "null", "[null]", "[0]", "[{}]", "[true]",
		`[{"action":"wait"}]`,
		`[{"action":"press","value":"NoSuchKey"}]`,
		`[{"action":"click","target":"#a","target":"#b"}]`,
		`[{"action":"fill","target":"#a","value":null}]`,
		`[{"action":"type","target":"","value":"abc"}]`,
		`[{"action":"type","value":"abc","wait_text":"ok"}]`,
		`[{"action":"fill","target":"#a","value":"x","junk":0}]`,
		`[{"action":"click","target":"#a","wait_url":"done","wait_gone":"#a"}]`,
		`[{"action":"snap","offset":-1}]`,
		`[{"action":"snap","max":-1}]`,
		`[{"action":"snap","value":""}]`,
		`[{"action":"snap"}] {}`,
		"[" + strings.Repeat(`{"action":"snap"},`, 1000) + `{"action":"snap"}]`,
	} {
		if _, err := readBatch(strings.NewReader(raw)); err == nil {
			t.Errorf("accepted %.120s", raw)
		}
	}
	steps, err := readBatch(strings.NewReader(`[{"action":"fill","target":"#a","value":""},{"action":"press","value":"Control+a"},{"action":"snap","max":0}]`))
	if err != nil || len(steps) != 3 || steps[0].request.text != "" || *steps[2].Max != 0 {
		t.Fatal(steps, err)
	}
}

func TestSnapshotDuplicateHeadings(t *testing.T) {
	heading := snapItem{Kind: "heading", Name: "Details", Level: 2}
	old, _ := snapshotRows(&snapshotReport{Page: &snapResult{Items: []snapItem{heading, heading}}})
	rows, lines := snapshotRows(&snapshotReport{Page: &snapResult{Items: []snapItem{heading}}})
	changes := snapshotChanges(old, rows, lines)
	if len(changes) != 1 || changes[0] != "- heading" {
		t.Fatal(changes)
	}
}

func TestSnapshotOrder(t *testing.T) {
	a, b, c := snapFingerprint{Key: "a"}, snapFingerprint{Key: "b"}, snapFingerprint{Key: "c"}
	old := []snapFingerprint{a, b}
	changes := snapshotChanges(old, []snapFingerprint{c, a, b}, []string{"c", "a", "b"})
	if len(changes) != 1 || changes[0] != "+ c" {
		t.Fatal(changes)
	}
	changes = snapshotChanges(old, []snapFingerprint{b, a}, []string{"b", "a"})
	if len(changes) != 1 || changes[0] != "~ item order changed" {
		t.Fatal(changes)
	}
}

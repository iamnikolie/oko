package cmd

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/go-rod/rod"
)

// Keep a bounded, document-local cache independent of action observers.
// Only fingerprints and ref IDs cross from a child frame to the top page.
const swapSnapshotJS = `(key, rows, compare) => {
 const cache = window.__okoSnapshots ||= new Map();
 const previous = cache.get(key);
 cache.delete(key);
 cache.set(key, rows);
 if(cache.size>12) cache.delete(cache.keys().next().value);
 return compare && previous || null;
}`

type snapFingerprint struct {
	Key   string `json:"k"`
	Hash  string `json:"h"`
	Label string `json:"l"`
}

func fingerprint(v string) string {
	h := sha256.Sum256([]byte(v))
	return fmt.Sprintf("%x", h[:16])
}

func snapshotRows(out *snapshotReport) ([]snapFingerprint, []string) {
	rows := []snapFingerprint{}
	var lines []string
	counts := map[string]int{}
	add := func(id, label, line string) {
		counts[id]++
		rows = append(rows, snapFingerprint{fmt.Sprintf("%s/%d", id, counts[id]), fingerprint(line), label})
		lines = append(lines, line)
	}
	page := func(prefix string, r *snapResult) {
		if r == nil {
			return
		}
		if sig := r.Signals.line(); sig != "" {
			add(prefix+"signals", "signals", "signals: "+sig)
		}
		for _, it := range r.Items {
			label := it.Kind
			if it.Ref != "" {
				label = "[" + it.Ref + "]"
			}
			add(prefix+fingerprint(itemKey(it)), label, renderItem(it))
		}
	}
	add("title", "title", "page: "+out.Page.Title)
	add("url", "url", "url: "+out.Page.URL)
	add("scope", "scope", "scope: "+out.Page.Scope)
	page("", out.Page)
	for _, fr := range out.Frames {
		header := fmt.Sprintf("frame %s %q (%s)", fr.ID, fr.Title, fr.Origin)
		if fr.Page == nil {
			header += " " + fr.Why
		}
		add(fr.ID, fr.ID, header)
		page(fr.ID+"/", fr.Page)
	}
	return rows, lines
}

func snapshotChanges(old, rows []snapFingerprint, lines []string) []string {
	before := make(map[string]int, len(old))
	for i, row := range old {
		before[row.Key] = i
	}
	changes := []string{}
	lastIndex := -1
	reordered := false
	for i, row := range rows {
		previous, ok := before[row.Key]
		if !ok {
			changes = append(changes, "+ "+lines[i])
			continue
		}
		// Compare the order of surviving rows. Insertions and removals
		// alone can shift every index without changing relative order.
		if previous < lastIndex && !reordered {
			changes = append(changes, "~ item order changed")
			reordered = true
		}
		lastIndex = previous
		if old[previous].Hash != row.Hash {
			changes = append(changes, "~ "+lines[i])
		}
		delete(before, row.Key)
	}
	for _, row := range old {
		if _, ok := before[row.Key]; ok {
			changes = append(changes, "- "+row.Label)
		}
	}
	return changes
}

func explicitSnapshot(p *rod.Page, o snapOpts, compare bool) error {
	out, err := collectSnapshot(p, o)
	if err != nil {
		return err
	}
	rows, lines := snapshotRows(out)
	key := fingerprint(fmt.Sprintf("%q/%t/%t/%q/%d/%d", sessionKey(), o.text, o.viewport, o.within, o.offset, o.max))
	b, err := evalJSON(p, swapSnapshotJS, key, rows, compare)
	if err != nil {
		return err
	}
	var old []snapFingerprint
	if err = json.Unmarshal(b, &old); err != nil {
		return err
	}
	if old == nil {
		out.Baseline = compare
		if jsonOutput {
			return printJSON(out)
		}
		if compare {
			fmt.Fprintln(stdout, "baseline")
		}
		renderSnapshot(out)
		return nil
	}
	changes := snapshotChanges(old, rows, lines)
	if jsonOutput {
		return printJSON(struct {
			Tab        string   `json:"tab"`
			Changes    []string `json:"changes"`
			Truncated  int      `json:"truncated"`
			Incomplete bool     `json:"incomplete,omitempty"`
			NextOffset int      `json:"next_offset,omitempty"`
		}{out.Tab, changes, out.Truncated, out.Incomplete, out.NextOffset})
	}
	if len(changes) == 0 {
		fmt.Fprintln(stdout, "no changes")
	}
	for _, line := range changes {
		fmt.Fprintln(stdout, line)
	}
	renderSnapshotTail(out, out.Truncated)
	return nil
}

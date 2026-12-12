package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestActionStoreRecovery(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "capture")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	st := actionStep{Action: "click", Selectors: []string{"button"}, Tag: "button", Path: "/"}
	flow := actionFlow{1, "https://test.invalid/", []actionStep{st}}
	checkpoint := filepath.Join(dir, "actions.partial")
	if err := saveActions(checkpoint, flow); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(parent, "recovered.json")
	if err := finishActions(dir, output); err == nil {
		t.Fatal("unreviewed partial recording accepted")
	}
	old := recRecover
	recRecover = true
	t.Cleanup(func() { recRecover = old })
	if err := finishActions(dir, filepath.Join(dir, "out.json")); err == nil {
		t.Fatal("saved into deletion path")
	}
	if err := finishActions(dir, output); err != nil {
		t.Fatal(err)
	}
	saved, err := readActions(output)
	if err != nil || len(saved.Steps) != 1 {
		t.Fatal(saved, err)
	}
	if info, err := os.Stat(output); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	link := filepath.Join(parent, "shortcut.json")
	if err := os.Symlink(output, link); err != nil {
		t.Fatal(err)
	}
	if err := writeActions(link, []byte("overwrite")); err == nil {
		t.Fatal("followed output symlink")
	}
	if _, err := readActions(output); err != nil {
		t.Fatal(err)
	}
	for _, tail := range []string{"{}", " garbage"} {
		b, _ := os.ReadFile(output)
		path := filepath.Join(parent, "invalid")
		if err := os.WriteFile(path, append(b, tail...), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readActions(path); err == nil {
			t.Fatal("trailing data accepted")
		}
	}
}
func TestRecordingLock(t *testing.T) {
	file := filepath.Join(t.TempDir(), "one")
	release, err := lockRecording(file)
	if err != nil {
		t.Fatal(err)
	}
	if more, err := lockRecording(file); err == nil {
		more()
		t.Fatal("concurrent record allowed")
	}
	release()
	release, err = lockRecording(file)
	if err != nil {
		t.Fatal(err)
	}
	release()
}
func TestActionValidation(t *testing.T) {
	st := actionStep{Action: "fill", Tag: "input", Param: "q", Selectors: []string{"#q"}, Path: "/"}
	flow := actionFlow{1, "https://example.test/", []actionStep{st, st}}
	if flow.validate() == nil {
		t.Fatal("duplicate parameter")
	}
	flow.Steps = flow.Steps[:1]
	flow.Steps[0].Selectors[0] = strings.Repeat("x", 4097)
	if flow.validate() == nil {
		t.Fatal("long selector")
	}
}

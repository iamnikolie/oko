package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"
)

const actionSizeLimit = 8 << 20

var recRecover bool

func lockRecording(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another recording operation is in progress: %w", err)
	}
	return func() { _ = f.Close() }, nil
}
func writeActions(path string, data []byte) error {
	if path == "" {
		_, err := stdout.Write(data)
		return err
	}
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return errors.New("choose a regular output file")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".oko-actions-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
func readActions(file string) (actionFlow, error) {
	var flow actionFlow
	f, err := os.Open(file)
	if err != nil {
		return flow, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, actionSizeLimit+1))
	if err != nil {
		return flow, err
	}
	if len(raw) > actionSizeLimit || !utf8.Valid(raw) {
		return flow, errors.New("recording must be valid UTF-8 within 8 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&flow); err != nil {
		return flow, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return flow, errors.New("unexpected data after recording")
	}
	return flow, flow.validate()
}
func finishActions(dir, out string) error {
	if !strings.EqualFold(filepath.Ext(out), ".json") {
		return fmt.Errorf("use -o FILE.json, recording retained in %s", dir)
	}
	abs, e := filepath.Abs(out)
	if e != nil {
		return e
	}
	target, e := filepath.EvalSymlinks(filepath.Dir(abs))
	if e != nil {
		return e
	}
	base, e := filepath.EvalSymlinks(dir)
	if e != nil {
		return e
	}
	if target == base || strings.HasPrefix(target, base+string(os.PathSeparator)) {
		return errors.New("write the recording outside its temporary directory")
	}
	file := filepath.Join(dir, "actions.json")
	recovered := false
	if _, e = os.Stat(file); os.IsNotExist(e) {
		if !recRecover {
			return fmt.Errorf("incomplete recording kept in %s, inspect it and use record stop --recover to save the last checkpoint", dir)
		}
		recovered = true
		file = filepath.Join(dir, "actions.partial")
	}
	flow, e := readActions(file)
	if e != nil {
		return e
	}
	if recExpect != "" {
		flow.Steps[len(flow.Steps)-1].Expect = recExpect
	}
	if e = flow.validate(); e != nil {
		return e
	}
	if e = saveActions(out, flow); e != nil {
		return fmt.Errorf("%w, retry record stop with another output path", e)
	}
	if recovered {
		fmt.Fprintln(stderr, "recovered an incomplete recording, review the steps before replay")
	}
	if jsonOutput {
		e = printJSON(map[string]any{"path": out, "steps": len(flow.Steps), "recovered": recovered})
	} else {
		_, e = fmt.Fprintf(stdout, "%s\n%d actions\n", out, len(flow.Steps))
	}
	if e != nil {
		return e
	}
	return os.RemoveAll(dir)
}

package cmd

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// An automated run has two checkpoints (frozen and finished). Between
// them only append transitions, plus one atomic record before dispatch.
func qaAppend(dir, name string, v any) error {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(v)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}
func (q *qaProject) saveAttempt() error {
	if !q.r.Automated {
		return q.save()
	}
	return qaAppend(q.dir(), "attempts.jsonl", q.r.Cases[len(q.r.Cases)-1])
}
func (q *qaProject) pending(e qaEvent) error {
	if !q.r.Automated {
		return q.save()
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return writeActions(filepath.Join(q.dir(), "pending.json"), data)
}
func (q *qaProject) complete(e qaEvent) error {
	if !q.r.Automated {
		if err := q.save(); err != nil {
			return err
		}
	}
	if err := qaAppend(q.dir(), "events.jsonl", e); err != nil {
		return err
	}
	if q.r.Automated {
		return os.Remove(filepath.Join(q.dir(), "pending.json"))
	}
	return nil
}

// An unterminated tail was never committed. The pending file still
// records the uncertain action if an append was torn.
func qaReplay[T any](dir, name string, apply func(T) error) error {
	f, err := os.Open(filepath.Join(dir, name))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	b := bufio.NewReader(f)
	for {
		line, err := b.ReadBytes('\n')
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		var value T
		if err = json.Unmarshal(line, &value); err != nil {
			return err
		}
		if err = apply(value); err != nil {
			return err
		}
	}
}
func qaRecover(dir string, r *qaRun) error {
	if err := qaReplay(dir, "attempts.jsonl", func(c qaResult) error {
		n := len(r.Cases)
		if n > 0 && r.Cases[n-1].Status == qaRunning {
			n--
		}
		if n >= len(r.Plan) || r.Plan[n].ID != c.ID || r.Plan[n].Revision != c.Revision {
			return errors.New("attempt differs from plan")
		}
		r.Cases = append(r.Cases[:n], c)
		return nil
	}); err != nil {
		return err
	}
	add := func(e qaEvent) error {
		if e.Number != len(r.Events)+1 {
			return errors.New("gap in QA journal")
		}
		r.Events = append(r.Events, e)
		r.Role = e.Step.Role
		return nil
	}
	if err := qaReplay(dir, "events.jsonl", add); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(dir, "pending.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var e qaEvent
	if err = json.Unmarshal(b, &e); err != nil {
		return err
	}
	if e.Number <= len(r.Events) {
		return nil
	}
	e.Dispatch = "uncertain"
	e.Actual = "Interrupted. Check committed state before retrying."
	return add(e)
}

package chrome

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// WithRefSequence serializes allocation for a single tab or frame across CLI
// processes and the picker. Legacy state is only a floor. A stale profile
// save cannot roll back a counter. Publish refs only after this returns nil.
func (p *Profile) WithRefSequence(ctx context.Context, key string, fn func(int) (int, error)) error {
	dir := filepath.Join(p.Dir, "refs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(key))))
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	base := p.State.Seq[key]
	if b, err := os.ReadFile(path); err == nil {
		n, err := strconv.Atoi(string(b))
		if err != nil || n < 0 {
			return fmt.Errorf("invalid ref counter for %s", key)
		}
		base = max(n, base)
	} else if !os.IsNotExist(err) {
		return err
	}
	next, err := fn(base)
	if err != nil {
		return err
	}
	if next <= base {
		return nil
	}
	return writeAtomic(path, []byte(strconv.Itoa(next)))
}

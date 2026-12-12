package chrome

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestRefSequence(t *testing.T) {
	p := &Profile{Dir: t.TempDir(), State: State{Seq: map[string]int{"a": 42}}}
	run := func(key string, f func(int) (int, error)) error { return p.WithRefSequence(t.Context(), key, f) }
	var wg sync.WaitGroup
	// Hold one tab while another progresses. A second allocation on the
	// original tab must observe the published counter.
	entered, release := make(chan struct{}), make(chan struct{})
	wg.Go(func() {
		err := run("a", func(n int) (int, error) {
			if n != 42 {
				t.Errorf("legacy base = %d", n)
			}
			close(entered)
			<-release
			return n + 1, nil
		})
		if err != nil {
			t.Error(err)
		}
	})
	<-entered
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.WithRefSequence(ctx, "a", nil); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if err := run("b", func(n int) (int, error) { return 9, nil }); err != nil {
		t.Error(err)
	}
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			if err := run("a", func(n int) (int, error) { return n + 1, nil }); err != nil {
				t.Error(err)
			}
		})
	}
	close(release)
	wg.Wait()
	for _, key := range []string{"a", "b"} {
		for i := 0; i < 2; i++ {
			if err := run(key, func(n int) (int, error) {
				if key == "a" && n != 51 || key == "b" && n != 9 {
					t.Errorf("%s = %d", key, n)
				}
				return 0, nil
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRefSequenceStorageFailure(t *testing.T) {
	p := &Profile{Dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(p.Dir, "refs"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.WithRefSequence(t.Context(), "tab", func(int) (int, error) { return 1, nil }); err == nil {
		t.Fatal("storage failure ignored")
	}
}

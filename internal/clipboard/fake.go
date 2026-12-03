package clipboard

import (
	"context"
	"fmt"
	"sync"
)

// Fake is an in-memory clipboard for tests, and for running beam on a non-Windows machine.
// The zero value is ready to use.
type Fake struct {
	mu    sync.Mutex
	texts []string
	err   error
}

func (f *Fake) SetText(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrBusy, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.texts = append(f.texts, text)
	return nil
}

// SetErr makes every later SetText fail with err (e.g. ErrBusy). nil restores normal behaviour.
func (f *Fake) SetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// Texts returns a copy of everything set so far, oldest first.
func (f *Fake) Texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.texts...) // copy, so callers can't race with later SetText
}

func (f *Fake) Close() error { return nil }

package clipboard

import (
	"context"
	"fmt"
	"sync"
)

// Item is one SetText call as the Fake recorded it.
type Item struct {
	Text string
	Opt  Options
}

// Fake is an in-memory clipboard for tests, and for running beam on a non-Windows machine.
// It records what was set; it doesn't simulate auto-clearing. The zero value is ready to use.
type Fake struct {
	mu    sync.Mutex
	items []Item
	err   error
}

func (f *Fake) SetText(ctx context.Context, text string, opt Options) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrBusy, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.items = append(f.items, Item{Text: text, Opt: opt})
	return nil
}

// SetErr makes every later SetText fail with err (e.g. ErrBusy). nil restores normal behaviour.
func (f *Fake) SetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// Items returns a copy of everything set so far, oldest first.
func (f *Fake) Items() []Item {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Item(nil), f.items...) // copy, so callers can't race with later SetText
}

// Texts returns just the texts, oldest first.
func (f *Fake) Texts() []string {
	var out []string
	for _, it := range f.Items() {
		out = append(out, it.Text)
	}
	return out
}

func (f *Fake) Close() error { return nil }

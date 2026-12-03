package clipboard

import (
	"context"
	"errors"
	"testing"
)

func TestNormalizeNewlines(t *testing.T) {
	cases := map[string]string{
		"":                 "",
		"one line":         "one line",
		"a\nb":             "a\r\nb",
		"a\r\nb":           "a\r\nb", // already Windows: must NOT become a\r\r\nb
		"a\rb":             "a\r\nb", // old Mac
		"a\n\nb\n":         "a\r\n\r\nb\r\n",
		"mixed\r\nx\ny\rz": "mixed\r\nx\r\ny\r\nz",
		"हिंदी\n🚀":         "हिंदी\r\n🚀", // non-ASCII passes through untouched
	}
	for in, want := range cases {
		if got := NormalizeNewlines(in); got != want {
			t.Errorf("NormalizeNewlines(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFake(t *testing.T) {
	var f Fake
	ctx := context.Background()
	if err := f.SetText(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	f.SetErr(ErrBusy)
	if err := f.SetText(ctx, "b"); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	f.SetErr(nil)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := f.SetText(cancelled, "c"); !errors.Is(err, ErrBusy) {
		t.Fatalf("cancelled ctx: err = %v, want ErrBusy", err)
	}
	if got := f.Texts(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("Texts() = %q, want [a]", got)
	}
}

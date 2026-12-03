package clipboard

import (
	"context"
	"errors"
	"testing"
	"time"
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
	secret := Options{Sensitive: true, ClearAfter: 30 * time.Second}
	if err := f.SetText(ctx, "a", secret); err != nil {
		t.Fatal(err)
	}
	f.SetErr(ErrBusy)
	if err := f.SetText(ctx, "b", Options{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	f.SetErr(nil)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := f.SetText(cancelled, "c", Options{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("cancelled ctx: err = %v, want ErrBusy", err)
	}
	items := f.Items()
	if len(items) != 1 || items[0].Text != "a" || items[0].Opt != secret {
		t.Fatalf("Items() = %+v, want one sensitive item \"a\"", items)
	}
}

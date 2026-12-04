package tray

import (
	"testing"
	"unicode/utf16"
)

func TestTruncateUTF16(t *testing.T) {
	enc := func(s string) []uint16 { return utf16.Encode([]rune(s)) }

	if got := truncateUTF16(enc("short"), 128); string(utf16.Decode(got)) != "short" {
		t.Errorf("short string changed: %q", string(utf16.Decode(got)))
	}
	if got := truncateUTF16(enc("abcdef"), 4); string(utf16.Decode(got)) != "abc" {
		t.Errorf("got %q, want abc (3 units + NUL = 4)", string(utf16.Decode(got)))
	}
	// "ab🚀": a, b, then the emoji as TWO units. A 4-unit buffer has room for 3 units: cutting
	// after the first half of the emoji would leave a broken character.
	if got := truncateUTF16(enc("ab🚀"), 4); string(utf16.Decode(got)) != "ab" {
		t.Errorf("got %q, want ab (emoji must not be split)", string(utf16.Decode(got)))
	}
}

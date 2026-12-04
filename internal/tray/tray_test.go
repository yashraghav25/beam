package tray

import (
	"testing"
	"unicode/utf16"
)

func TestIconPixels(t *testing.T) {
	px := iconPixels()
	if len(px) != iconSize*iconSize {
		t.Fatalf("got %d pixels, want %d", len(px), iconSize*iconSize)
	}
	alpha := func(x, y int) uint32 { return px[y*iconSize+x] >> 24 }
	rgb := func(x, y int) uint32 { return px[y*iconSize+x] & 0xFFFFFF }

	if alpha(0, 0) != 0 || alpha(iconSize-1, iconSize-1) != 0 {
		t.Error("corners must be transparent (it's a disc)")
	}
	if alpha(4, iconSize/2) != 255 || rgb(4, iconSize/2) != 0x2F6FED {
		t.Errorf("left middle should be opaque blue disc, got alpha %d rgb %06X", alpha(4, iconSize/2), rgb(4, iconSize/2))
	}
	if rgb(iconSize/2+5, iconSize/2) != 0xFFFFFF {
		t.Errorf("chevron tip should be white, got %06X", rgb(iconSize/2+5, iconSize/2))
	}
	// Anti-aliasing: somewhere on the rim there are partially transparent pixels.
	partial := 0
	for _, p := range px {
		if a := p >> 24; a > 0 && a < 255 {
			partial++
		}
	}
	if partial < 20 {
		t.Errorf("only %d partially transparent pixels; edges aren't anti-aliased", partial)
	}
}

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

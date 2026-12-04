package icon

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestPixels(t *testing.T) {
	px := Pixels()
	if len(px) != Size*Size {
		t.Fatalf("got %d pixels, want %d", len(px), Size*Size)
	}
	alpha := func(x, y int) uint32 { return px[y*Size+x] >> 24 }
	rgb := func(x, y int) uint32 { return px[y*Size+x] & 0xFFFFFF }

	if alpha(0, 0) != 0 || alpha(Size-1, Size-1) != 0 {
		t.Error("corners must be transparent (it's a disc)")
	}
	if alpha(4, Size/2) != 255 || rgb(4, Size/2) != 0x2F6FED {
		t.Errorf("left middle should be opaque blue disc, got alpha %d rgb %06X", alpha(4, Size/2), rgb(4, Size/2))
	}
	if rgb(Size/2+5, Size/2) != 0xFFFFFF {
		t.Errorf("chevron tip should be white, got %06X", rgb(Size/2+5, Size/2))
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

func TestICO(t *testing.T) {
	ico, err := ICO()
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	if le.Uint16(ico[0:]) != 0 || le.Uint16(ico[2:]) != 1 || le.Uint16(ico[4:]) != 1 {
		t.Fatalf("bad ICONDIR header % x", ico[:6])
	}
	if ico[6] != Size || ico[7] != Size || le.Uint16(ico[12:]) != 32 {
		t.Fatalf("bad ICONDIRENTRY % x", ico[6:22])
	}
	size, offset := le.Uint32(ico[14:]), le.Uint32(ico[18:])
	if int(offset+size) != len(ico) {
		t.Fatalf("entry says %d bytes at %d, file is %d bytes", size, offset, len(ico))
	}
	img, err := png.Decode(bytes.NewReader(ico[offset:]))
	if err != nil {
		t.Fatalf("embedded PNG doesn't decode: %v", err)
	}
	// Round trip: the PNG holds exactly our pixels.
	px := Pixels()
	for _, xy := range [][2]int{{0, 0}, {4, Size / 2}, {Size/2 + 5, Size / 2}} {
		r, g, b, a := img.At(xy[0], xy[1]).RGBA()
		want := px[xy[1]*Size+xy[0]]
		if uint32(a>>8) != want>>24 {
			t.Errorf("pixel %v alpha %d, want %d", xy, a>>8, want>>24)
		}
		if want>>24 == 255 && (r>>8)<<16|(g>>8)<<8|(b>>8) != want&0xFFFFFF {
			t.Errorf("pixel %v colour mismatch", xy)
		}
	}
}

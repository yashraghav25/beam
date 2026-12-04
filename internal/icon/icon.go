// Package icon draws beam's icon in code (no image files to ship or embed) and can wrap it as
// a Windows .ico file. The tray uses the pixels; the installer writes the .ico for the Start
// menu shortcut and the Settings -> Apps entry.
package icon

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// Size is the bitmap edge in pixels. Windows scales it for the tray (16 px at 100%, 20 px
// at 125%, 24 px at 150% ...); drawing at 32 keeps it sharp up to 200%.
const Size = 32

// Pixels draws beam's icon: a blue disc with a white chevron (">", "sending this way").
// Returns Size*Size pixels, row by row from the TOP, as 0xAARRGGBB.
//
// Edges are anti-aliased by turning "distance to the shape's edge" into partial opacity: a pixel
// half inside the disc gets alpha ~128 instead of a jagged all-or-nothing step.
func Pixels() []uint32 {
	const (
		r, g, b = 0x2F, 0x6F, 0xED // disc colour
	)
	px := make([]uint32, Size*Size)
	c := float64(Size) / 2
	radius := c - 1
	for y := 0; y < Size; y++ {
		for x := 0; x < Size; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			// Disc coverage: 1 inside, 0 outside, a 1-pixel ramp across the edge.
			disc := clamp01(radius - math.Hypot(fx-c, fy-c) + 0.5)
			if disc == 0 {
				continue // fully transparent
			}
			// Chevron: two strokes meeting at the right, each a thick line segment.
			ink := math.Max(
				stroke(fx, fy, c-6, c-8, c+5, c, 2.4),
				stroke(fx, fy, c+5, c, c-6, c+8, 2.4),
			)
			// Blend white ink over the blue disc.
			rr := lerp(r, 0xFF, ink)
			gg := lerp(g, 0xFF, ink)
			bb := lerp(b, 0xFF, ink)
			a := uint32(math.Round(disc * 255))
			px[y*Size+x] = a<<24 | rr<<16 | gg<<8 | bb
		}
	}
	return px
}

// stroke is the coverage (0..1) of a pixel centre by a line segment (x1,y1)-(x2,y2) of the given
// half-width.
func stroke(px, py, x1, y1, x2, y2, halfWidth float64) float64 {
	dx, dy := x2-x1, y2-y1
	t := clamp01(((px-x1)*dx + (py-y1)*dy) / (dx*dx + dy*dy)) // projection onto the segment
	d := math.Hypot(px-(x1+t*dx), py-(y1+t*dy))
	return clamp01(halfWidth - d + 0.5)
}

func clamp01(v float64) float64 { return math.Max(0, math.Min(1, v)) }

func lerp(from, to uint32, t float64) uint32 {
	return uint32(math.Round(float64(from) + (float64(to)-float64(from))*t))
}

// ICO returns a Windows .ico file containing the icon as a single PNG image.
//
// The .ico format is a tiny directory (a 6-byte header, then a 16-byte entry per image) in front
// of the image data. Since Windows Vista an entry may hold a PNG instead of an old-style bitmap,
// so the standard library's PNG encoder does the hard part.
func ICO() ([]byte, error) {
	img := image.NewNRGBA(image.Rect(0, 0, Size, Size)) // NRGBA = straight (not premultiplied) alpha
	for i, p := range Pixels() {
		img.SetNRGBA(i%Size, i/Size, color.NRGBA{R: uint8(p >> 16), G: uint8(p >> 8), B: uint8(p), A: uint8(p >> 24)})
	}
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, img); err != nil {
		return nil, err
	}

	var out bytes.Buffer
	le := binary.LittleEndian
	// ICONDIR: reserved=0, type=1 (icon), count=1
	binary.Write(&out, le, [3]uint16{0, 1, 1})
	// ICONDIRENTRY: width, height (0 would mean 256), palette size, reserved, planes, bits per
	// pixel, size of the image data, offset of the image data from the start of the file.
	out.WriteByte(Size)
	out.WriteByte(Size)
	out.WriteByte(0)
	out.WriteByte(0)
	binary.Write(&out, le, uint16(1))
	binary.Write(&out, le, uint16(32))
	binary.Write(&out, le, uint32(pngData.Len()))
	binary.Write(&out, le, uint32(6+16))
	out.Write(pngData.Bytes())
	return out.Bytes(), nil
}

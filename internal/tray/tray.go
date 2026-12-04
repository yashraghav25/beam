// Package tray puts beam in the Windows notification area ("system tray"): an icon with a menu,
// and notifications when text or files arrive.
//
// The Windows implementation (tray_windows.go) uses raw Win32: a hidden window, its message loop
// on one locked OS thread, and Shell_NotifyIcon. On Windows 10/11 the tray's "balloon" notices
// are displayed as real toast notifications, which avoids the COM/WinRT machinery toasts
// otherwise need. Elsewhere Start returns ErrUnsupported and beam runs without a tray.
package tray

import (
	"errors"
	"math"
)

var ErrUnsupported = errors.New("tray not supported on this platform")

// Options configures the tray. Every callback runs on its OWN goroutine, never on the tray's
// thread, so a slow callback (copying to the clipboard, shutting the server down) can't freeze
// the icon or the menu.
type Options struct {
	Tooltip           string       // shown when hovering the icon (truncated to 127 characters)
	DownloadDir       string       // opened by "Open download folder" and by clicking the icon
	OnCopyFingerprint func() error // the tray confirms success or failure with a notification
	OnQuit            func()
}

// iconSize is the bitmap edge in pixels. Windows scales it for the tray (16 px at 100%, 20 px
// at 125%, 24 px at 150% ...); drawing at 32 keeps it sharp up to 200%.
const iconSize = 32

// iconPixels draws beam's icon: a blue disc with a white chevron (">", "sending this way").
// Returns iconSize*iconSize pixels, row by row from the TOP, as 0xAARRGGBB.
//
// Edges are anti-aliased by turning "distance to the shape's edge" into partial opacity: a pixel
// half inside the disc gets alpha ~128 instead of a jagged all-or-nothing step.
func iconPixels() []uint32 {
	const (
		r, g, b = 0x2F, 0x6F, 0xED // disc colour
	)
	px := make([]uint32, iconSize*iconSize)
	c := float64(iconSize) / 2
	radius := c - 1
	for y := 0; y < iconSize; y++ {
		for x := 0; x < iconSize; x++ {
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
			px[y*iconSize+x] = a<<24 | rr<<16 | gg<<8 | bb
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

// truncateUTF16 cuts s so it fits in a Windows fixed-size UTF-16 buffer of n units INCLUDING
// the terminating NUL, never splitting a surrogate pair (emoji are 2 UTF-16 units).
func truncateUTF16(units []uint16, n int) []uint16 {
	if len(units) < n {
		return units
	}
	cut := n - 1
	if cut > 0 && units[cut-1] >= 0xD800 && units[cut-1] <= 0xDBFF { // a high surrogate at the end
		cut--
	}
	return units[:cut]
}

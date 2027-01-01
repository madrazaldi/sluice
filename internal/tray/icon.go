package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

// The icon is a sluice gate: two posts, a gate between them, water below. The
// gate is raised while traffic is routed.
type look struct {
	open  bool
	alert bool
	c     color.NRGBA
}

var (
	black = color.NRGBA{A: 255} // template image; macOS recolors it
	teal  = color.NRGBA{R: 0x14, G: 0xb8, B: 0xa6, A: 255}
	gray  = color.NRGBA{R: 0x8a, G: 0x93, B: 0x9e, A: 255}
	amber = color.NRGBA{R: 0xf5, G: 0x9e, B: 0x0b, A: 255}
)

// covers reports whether the unit-square point is part of the drawing.
func (l look) covers(x, y float64) bool {
	rect := func(x0, y0, x1, y1 float64) bool { return x >= x0 && x < x1 && y >= y0 && y < y1 }
	if l.alert {
		// A badge in the corner, with a gap around it.
		d := math.Hypot(x-0.80, y-0.20)
		if d < 0.17 {
			return true
		}
		if d < 0.25 {
			return false
		}
	}
	if rect(0.10, 0.10, 0.22, 0.90) || rect(0.78, 0.10, 0.90, 0.90) || rect(0.10, 0.10, 0.90, 0.20) {
		return true
	}
	if l.open {
		if rect(0.28, 0.26, 0.72, 0.44) {
			return true
		}
		for _, base := range []float64{0.62, 0.80} {
			if w := base + 0.035*math.Sin((x-0.28)*2*math.Pi/0.22); x >= 0.28 && x < 0.72 && math.Abs(y-w) < 0.045 {
				return true
			}
		}
		return false
	}
	return rect(0.28, 0.30, 0.72, 0.90)
}

// png renders the icon with 4x4 supersampling.
func (l look) png(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const n = 4
	for py := range size {
		for px := range size {
			hits := 0
			for i := range n * n {
				x := (float64(px) + (float64(i%n)+0.5)/n) / float64(size)
				y := (float64(py) + (float64(i/n)+0.5)/n) / float64(size)
				if l.covers(x, y) {
					hits++
				}
			}
			c := l.c
			c.A = uint8(255 * hits / (n * n))
			img.SetNRGBA(px, py, c)
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img) // cannot fail
	return b.Bytes()
}

// AppIcon returns a colored PNG for windows and bundles.
func AppIcon(size int) []byte { return look{open: true, c: teal}.png(size) }

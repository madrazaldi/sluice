package apps

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"
	"image/png"
	"os"
)

// LoadIcon reads a PNG file, or the best PNG in an ICNS file.
func LoadIcon(path string) (*image.RGBA, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(b, []byte("icns")) {
		if b = largestPNG(b); b == nil {
			return nil, errors.New("no PNG in the icon")
		}
	}
	c, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if c.Width > 2048 || c.Height > 2048 {
		return nil, errors.New("the icon is too large")
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	out := image.NewRGBA(image.Rect(0, 0, c.Width, c.Height))
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	return out, nil
}

// largestPNG returns the largest image of up to 256 pixels in an ICNS file,
// which is a list of chunks with a type and a length.
func largestPNG(b []byte) (best []byte) {
	width := 0
	for b = b[min(8, len(b)):]; len(b) >= 8; {
		n := int(binary.BigEndian.Uint32(b[4:]))
		if n < 8 || n > len(b) {
			break
		}
		data := b[8:n]
		if c, err := png.DecodeConfig(bytes.NewReader(data)); err == nil && c.Width > width && (c.Width <= 256 || width == 0) {
			best, width = data, c.Width
		}
		b = b[n:]
	}
	return best
}

package imaging

import (
	"fmt"
	"image"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
)

// DecodeFrames treats a still as a single held frame. Animated GIFs keep
// their disposal rules and original delays in hundredths of a second.
func DecodeFrames(path string) ([]*image.RGBA, []int, error) {
	if !strings.EqualFold(filepath.Ext(path), ".gif") {
		img, err := DecodeImageFile(path)
		if err != nil {
			return nil, nil, err
		}
		return []*image.RGBA{ToRGBA(img)}, []int{100}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	m, err := gif.DecodeAll(f)
	if err != nil {
		return nil, nil, fmt.Errorf("GIF decode error: %w", err)
	}
	if len(m.Image) == 0 {
		return nil, nil, fmt.Errorf("GIF has no frames")
	}
	return GIFToFrames(m), m.Delay, nil
}

func DecodeImageFile(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return png.Decode(f)
	case ".jpg", ".jpeg":
		return jpeg.Decode(f)
	default:
		img, _, err := image.Decode(f)
		return img, err
	}
}

func ToRGBA(img image.Image) *image.RGBA {
	if r, ok := img.(*image.RGBA); ok {
		return r
	}
	b := img.Bounds()
	r := image.NewRGBA(b)
	draw.Draw(r, b, img, b.Min, draw.Src)
	return r
}

package video

import (
	"image"
	"image/color"
	"testing"
)

func TestNativeThinDiagonal(t *testing.T) {
	for _, dx := range []int{0, 1, 2, 3, 4, 5, 6, 7} {
		black := solid(color.RGBA{0, 0, 0, 255})
		img := solid(color.RGBA{0, 0, 0, 255})
		for y := 0; y < 144; y++ {
			img.SetRGBA(y+dx, y, color.RGBA{255, 0, 0, 255})
		}
		res, err := BuildNative(t.Context(), []image.Image{black, img}, nil, 24, 4, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		f := probeDecode(t, res.ROM, nil)[1]
		n := 0
		for y := 0; y < 144; y++ {
			if f.palette[0][f.fields[0][y][y+dx]][0] >= 200 {
				n++
			}
		}
		if n != 144 {
			t.Errorf("x=y+%d: only %d of 144 red pixels survived", dx, n)
		}
	}
}

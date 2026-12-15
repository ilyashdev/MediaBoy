package imaging

import (
	"image"
	"image/color"
	"testing"

	"MediaBoy/internal/core"
)

func TestVideoDetail(t *testing.T) {
	frame := blackScreen()
	for i := range 256 {
		frame.Set(i%160, i/160, color.Gray{Y: byte(i)})
	}
	for _, strength := range []int{0, 15, 50, 100} {
		out := EnhanceFrame(frame, image.Rectangle{}, strength, 0)
		prev := 0
		for i := range 256 {
			r, g, b, _ := out.At(i%160, i/160).RGBA()
			v := int(r >> 8)
			if v < prev || r != g || r != b || (i == 0 || i == 255) && v != i {
				t.Fatalf("bad tone curve at %d, strength %d", i, strength)
			}
			prev = v
		}
	}
	for _, scale := range []core.ScalingType{core.ScalingBilinear, core.ScalingNearest} {
		out, err := RunGBPipelineFrame(frame, core.ConvertConfig{Scaling: scale})
		if err != nil {
			t.Fatal(err)
		}
		r, _, _, _ := out.At(127, 0).RGBA()
		if r>>8 != 127 {
			t.Fatal("1:1 conversion lost precision")
		}
	}
}

func TestDetailNoBarHalos(t *testing.T) {
	frame := blackScreen()
	picture := LetterboxRect(160, 90)
	for y := picture.Min.Y; y < picture.Max.Y; y++ {
		for x := range 160 {
			v := uint8(60)
			if x == 79 {
				v = 90
			} else if x == 80 {
				v = 165
			} else if x > 80 {
				v = 195
			}
			frame.Set(x, y, color.Gray{Y: v})
		}
	}
	out := EnhanceFrame(frame, picture, 0, 55)
	at := func(x, y int) uint32 { r, _, _, _ := out.At(x, y).RGBA(); return r >> 8 }
	if at(50, 26) != 0 || at(50, 27) != 60 || at(50, 116) != 60 || at(50, 117) != 0 {
		t.Fatal("letterbox boundary affected the picture")
	}
	if at(80, 40)-at(79, 40) <= 75 || frame.RGBAAt(80, 40).R != 165 {
		t.Fatal("edge not sharpened or source mutated")
	}
}
func TestDisplayFilter(t *testing.T) {
	frame := blackScreen()
	rect := image.Rect(0, 27, 160, 117)
	for y := 27; y < 117; y++ {
		for x := 0; x < 160; x++ {
			frame.Set(x, y, color.Gray{Y: byte(x + 30)})
		}
	}
	a, b := displayFilter(frame, rect, true, true), displayFilter(frame, rect, true, true)
	different := false
	for y := range 144 {
		for x := range 160 {
			if a.At(x, y) != b.At(x, y) {
				t.Fatal("unstable filter")
			}
			if a.At(x, y) != frame.At(x, y) {
				if !image.Pt(x, y).In(rect) {
					t.Fatal("bar changed")
				}
				different = true
			}
		}
	}
	if !different {
		t.Fatal("filter inactive")
	}
}

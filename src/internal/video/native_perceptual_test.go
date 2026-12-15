package video

import (
	"image/color"
	"testing"
)

func TestNativePerceptual(t *testing.T) {
	flat := solid(color.RGBA{128, 128, 128, 255})
	if nativeTolerance(flat, 0, 4) != 8 {
		t.Fatal("flat tile should allow more error")
	}
	flat.SetRGBA(0, 0, color.RGBA{0, 0, 0, 255})
	if nativeTolerance(flat, 0, 4) != 2 {
		t.Fatal("thin stroke should keep priority")
	}
	if nativeTolerance(flat, 0, 0) != 0 {
		t.Fatal("maximum quality must not add skip bias")
	}
	if nativeError(40, 40, 40) <= nativeError(40, -40, 40) || nativeError(40, -40, 40) == 0 {
		t.Fatal("luma and chroma weights")
	}
}
func TestNativePaletteContinuity(t *testing.T) {
	var old, fresh [32][3]int
	for j := range old {
		old[j] = [3]int{82, 82, 82}
		fresh[j] = [3]int{83, 83, 83}
	}
	flat := solid(color.RGBA{83, 83, 83, 255})
	if nativeGroups(flat, old, fresh, 4) != old {
		t.Fatal("changed palette for negligible gain")
	}
	// Preserve one group for the old background, add red on a scene change.
	for x := 0; x < 80; x++ {
		for y := range 144 {
			flat.SetRGBA(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	fresh[0] = [3]int{255, 0, 0}
	got := nativeGroups(flat, old, fresh, 4)
	red, bg := false, false
	for _, c := range got {
		red = red || c == fresh[0]
		bg = bg || c == old[0]
	}
	if !red || !bg {
		t.Fatal("lost scene colours")
	}
}

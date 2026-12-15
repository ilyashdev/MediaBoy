package imaging

import (
	"image"
	"image/draw"
	"math"

	"MediaBoy/internal/core"
)

// EnhanceFrame operates on a 160x144 frame. A fixed curve avoids exposure
// pumping between frames and gives the same result for a cut or split clip.
func EnhanceFrame(frame image.Image, picture image.Rectangle, contrast, sharpness int) image.Image {
	if contrast == 0 && sharpness == 0 {
		return frame
	}
	if picture.Empty() {
		picture = frame.Bounds()
	}
	out := blackScreen()
	draw.Draw(out, picture, frame, picture.Min, draw.Src)
	var luma [core.ScreenH][core.ScreenW]int
	var curve [256]int
	gain := float64(contrast) / 100
	for y := range curve {
		t := (float64(y) - 127.5) / 127.5
		// Monotonic even at maximum contrast, with fixed black and white
		// and a smooth roll-off in deep shadows and bright highlights.
		f := 127.5 * gain * t * (1 - t*t) / (1 + gain*t*t)
		f *= 1 - 0.5*math.Abs(t)
		curve[y] = int(math.Round(f))
	}
	for y := picture.Min.Y; y < picture.Max.Y; y++ {
		for x := picture.Min.X; x < picture.Max.X; x++ {
			p := out.Pix[y*out.Stride+4*x:]
			luma[y][x] = (77*int(p[0]) + 150*int(p[1]) + 29*int(p[2]) + 128) >> 8
		}
	}
	for y := picture.Min.Y; y < picture.Max.Y; y++ {
		up, down := max(y-1, picture.Min.Y), min(y+1, picture.Max.Y-1)
		for x := picture.Min.X; x < picture.Max.X; x++ {
			left, right := max(x-1, picture.Min.X), min(x+1, picture.Max.X-1)
			v := luma[y][x]
			a, b, c, d := luma[y][left], luma[y][right], luma[up][x], luma[down][x]
			// A 3x3 Gaussian residual with a two-level noise floor. Allow
			// at most four levels of overshoot on an already sharp step.
			blur := (4*v + 2*(a+b+c+d) + luma[up][left] + luma[up][right] + luma[down][left] + luma[down][right] + 8) >> 4
			detail := max(0, v-blur-2) - max(0, blur-v-2)
			boost := min(18, max(-18, detail*sharpness/100))
			boost = min(max(a, b, c, d, v)+4-v, max(min(a, b, c, d, v)-4-v, boost))
			p := out.Pix[y*out.Stride+4*x:]
			hiCh := max(int(p[0]), int(p[1]), int(p[2]))
			loCh := min(int(p[0]), int(p[1]), int(p[2]))
			headroom := 255 - hiCh
			if boost > 0 && hiCh > 200 {
				boost = boost * headroom / 55
			} else if boost < 0 && loCh < 55 {
				boost = boost * loCh / 55
			}
			delta := curve[v] + boost
			if delta > headroom {
				delta = headroom
			} else if delta < -loCh {
				delta = -loCh
			}
			for i := range 3 {
				p[i] = uint8(max(0, min(255, int(p[i])+delta)))
			}
		}
	}
	return out
}

// An optional, deliberately mild display preset. The ordered matrix is
// anchored to the screen, and exact flats and letterbox bars stay flat.
func displayFilter(src image.Image, picture image.Rectangle, lcd, ordered bool) image.Image {
	if picture.Empty() {
		picture = src.Bounds()
	}
	out := blackScreen()
	draw.Draw(out, picture, src, picture.Min, draw.Src)
	matrix := [16]int{0, 8, 2, 10, 12, 4, 14, 6, 3, 11, 1, 9, 15, 7, 13, 5}
	var y8 [144][160]int
	for y := picture.Min.Y; y < picture.Max.Y; y++ {
		for x := picture.Min.X; x < picture.Max.X; x++ {
			p := out.Pix[out.PixOffset(x, y):]
			y8[y][x] = (77*int(p[0]) + 150*int(p[1]) + 29*int(p[2]) + 128) >> 8
		}
	}
	for y := picture.Min.Y; y < picture.Max.Y; y++ {
		for x := picture.Min.X; x < picture.Max.X; x++ {
			l := y8[y][x]
			a, b := y8[y][max(picture.Min.X, x-1)], y8[y][min(picture.Max.X-1, x+1)]
			c, d := y8[max(picture.Min.Y, y-1)][x], y8[min(picture.Max.Y-1, y+1)][x]
			span := max(a, b, c, d, l) - min(a, b, c, d, l)
			delta := 0
			if ordered && span > 0 && span <= 28 {
				delta = (2*matrix[(y%4)*4+x%4] - 15) / 4
			}
			if lcd {
				delta += l*(255-l)/1400 + max(-5, min(5, (4*l-a-b-c-d)/12))
			}
			p := out.Pix[out.PixOffset(x, y):]
			for j := range 3 {
				v := int(p[j])
				if lcd {
					v += (v - l) / 8
				}
				p[j] = byte(max(0, min(255, v+delta)))
			}
		}
	}
	return out
}

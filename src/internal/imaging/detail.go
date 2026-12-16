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
	loCnt, hiCnt := 0, 0
	for y := picture.Min.Y; y < picture.Max.Y; y++ {
		for x := picture.Min.X; x < picture.Max.X; x++ {
			p := out.Pix[y*out.Stride+4*x:]
			l := (77*int(p[0]) + 150*int(p[1]) + 29*int(p[2]) + 128) >> 8
			luma[y][x] = l
			if l <= 32 {
				loCnt++
			} else if l >= 224 {
				hiCnt++
			}
		}
	}
	if contrast > 0 {
		n := max(1, picture.Dx()*picture.Dy())
		loPct := loCnt * 100 / n
		hiPct := hiCnt * 100 / n
		gain := float64(contrast) / 100
		var tone [256]int
		tone[0], tone[255] = 0, 255
		for y := 1; y < 255; y++ {
			t := (float64(y) - 127.5) / 127.5
			// Monotonic even at maximum contrast, with fixed black and white
			// and a smooth roll-off in deep shadows and bright highlights.
			f := 127.5 * gain * t * (1 - t*t) / (1 + gain*t*t)
			f *= 1 - 0.5*math.Abs(t)
			if t < 0 && loPct > 15 {
				f *= max(0.0, 1.0-float64(loPct-15)/35.0)
			}
			if t > 0 && hiPct > 15 {
				f *= max(0.0, 1.0-float64(hiPct-15)/35.0)
			}
			deltaY := f
			if hiPct > 15 && y > 140 {
				u := float64(y-140) / 115.0
				hiK := min(1.0, float64(hiPct-15)/40.0) * min(1.0, 0.5+0.5*gain)
				deltaY -= 16.0 * hiK * u * (1.0 - u) * 4.0
			}
			if loPct > 25 && hiPct < 20 && y < 128 {
				u := float64(y) / 128.0
				loK := min(1.0, float64(loPct-25)/40.0) * min(1.0, 0.5+0.5*gain)
				deltaY += 16.0 * loK * u * (1.0 - u) * (1.0 - u) * 6.75
			}
			tone[y] = max(tone[y-1], min(255, int(math.Round(float64(y)+deltaY))))
		}
		for y := range curve {
			curve[y] = tone[y] - y
		}
	}
	for y := picture.Min.Y; y < picture.Max.Y; y++ {
		up, down := max(y-1, picture.Min.Y), min(y+1, picture.Max.Y-1)
		for x := picture.Min.X; x < picture.Max.X; x++ {
			left, right := max(x-1, picture.Min.X), min(x+1, picture.Max.X-1)
			v := luma[y][x]
			a, b, c, d := luma[y][left], luma[y][right], luma[up][x], luma[down][x]
			// A 3x3 Gaussian residual with a one-level noise floor. Allow
			// up to ten levels of overshoot so edges survive RGB555 quantization.
			blur := (4*v + 2*(a+b+c+d) + luma[up][left] + luma[up][right] + luma[down][left] + luma[down][right] + 8) >> 4
			detail := max(0, v-blur-1) - max(0, blur-v-1)
			boost := min(24, max(-24, detail*sharpness*3/200))
			boost = min(max(a, b, c, d, v)+10-v, max(min(a, b, c, d, v)-10-v, boost))
			p := out.Pix[y*out.Stride+4*x:]
			hiCh := max(int(p[0]), int(p[1]), int(p[2]))
			loCh := min(int(p[0]), int(p[1]), int(p[2]))
			headroom := 255 - hiCh
			if boost > 0 && hiCh > 224 {
				boost = boost * headroom / 31
			} else if boost < 0 && loCh < 28 {
				boost = boost * loCh / 28
			}
			targetV := max(0, min(255, v+curve[v]+boost))
			if p[0] == p[1] && p[1] == p[2] || v == 0 {
				p[0], p[1], p[2] = uint8(targetV), uint8(targetV), uint8(targetV)
				continue
			}
			scale := float64(targetV) / float64(v)
			sr, sg, sb := float64(p[0])*scale, float64(p[1])*scale, float64(p[2])*scale
			if hi := max(sr, sg, sb); hi > 255.0 && hi > float64(targetV) {
				t := (hi - 255.0) / (hi - float64(targetV))
				sr += (float64(targetV) - sr) * t
				sg += (float64(targetV) - sg) * t
				sb += (float64(targetV) - sb) * t
			}
			p[0] = uint8(max(0, min(255, int(math.Round(sr)))))
			p[1] = uint8(max(0, min(255, int(math.Round(sg)))))
			p[2] = uint8(max(0, min(255, int(math.Round(sb)))))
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

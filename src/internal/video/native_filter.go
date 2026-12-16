package video

import (
	"image"
	"math"
	"sync"
)

// OKLab coordinates for the RGB555 palette search only. The inner tile
// matcher stays in RGB and luma, including its early-exit bounds.
var paletteLab = sync.OnceValue(func() *[32768][3]int {
	var linear [32]float64
	for i := range linear {
		x := float64(i) / 31
		if x <= .04045 {
			linear[i] = x / 12.92
		} else {
			linear[i] = math.Pow((x+.055)/1.055, 2.4)
		}
	}
	lut := new([32768][3]int)
	for i := range lut {
		r, g, b := linear[i&31], linear[i>>5&31], linear[i>>10]
		l := math.Cbrt(.4122214708*r + .5363325363*g + .0514459929*b)
		m := math.Cbrt(.2119034982*r + .6806995451*g + .1073969566*b)
		s := math.Cbrt(.0883024619*r + .2817188376*g + .6299787005*b)
		lut[i] = [3]int{
			int(math.Round(255 * (.2104542553*l + .793617785*m - .0040720468*s))),
			int(math.Round(400 * (1.9779984951*l - 2.428592205*m + .4505937099*s))),
			int(math.Round(400 * (.0259040371*l + .7827717662*m - .808675766*s))),
		}
	}
	return lut
})

func labDistance(a, b [3]int) int {
	l, x, y := a[0]-b[0], a[1]-b[1], a[2]-b[2]
	return l*l + x*x + y*y
}

// Fit a local linear model around the 2x2 sample. The luma guide keeps
// outlines sharp. Independent chroma variance protects isoluminant edges.
func guidedReduce(in *image.RGBA, x, y int, center [3]int) [3]int {
	if x == 0 || y == 0 || x+2 >= in.Rect.Dx() || y+2 >= in.Rect.Dy() {
		return center
	}
	var sum, sq [3]int
	for j := y - 1; j <= y+2; j++ {
		row := in.Pix[in.PixOffset(x-1, j):]
		for i := 0; i < 16; i += 4 {
			r, g, b := int(row[i]), int(row[i+1]), int(row[i+2])
			v := [3]int{(3*r + 6*g + b) / 10, r - g, b - g}
			for k, c := range v {
				sum[k] += c
				sq[k] += c * c
			}
		}
	}
	var residual [3]int
	for j, c := range [3]int{lum(center), center[0] - center[1], center[2] - center[1]} {
		variance := (16*sq[j] - sum[j]*sum[j]) / 256
		eps := [3]int{9, 36, 36}[j]
		residual[j] = (sum[j] - 16*c) * eps / (16 * (eps + variance))
	}
	dg := residual[0] - (3*residual[1]+residual[2])/10
	for i, d := range [3]int{dg + residual[1], dg, dg + residual[2]} {
		d = max(-3, min(3, d))
		center[i] = max(0, min(255, center[i]+d))
	}
	return center
}

// Couple palette entries only where a smooth fill crosses a tile border.
// Fit their shared gradient together with the original pixel samples.
// Strong source edges and unrelated colours never share observations.
func harmonizePalette(src image.Image, f *nativeFrame, cur *probeMap, v []probeVariant, lcd bool) {
	var splitAt [8]int
	for g := range splitAt {
		splitAt[g] = 144
	}
	harmonizePaletteSplit(src, image.Point{}, f, cur, v, splitAt, lcd)
}

func harmonizePaletteSplit(src image.Image, phase image.Point, f *nativeFrame, cur *probeMap, v []probeVariant, splitAt [8]int, lcd bool) {
	pal := evalPalette(f.palette[0], lcd)
	var samples [32]mean3
	var prev [160]int
	for y := range 144 {
		left := 0
		for x := range 160 {
			p := cur[y/8*32+x/8]
			g := int(p[1] & 7)
			id := 4*g + int(pattern(v, p).pixels[y%8*8+x%8])
			inZone0 := y-phase.Y < splitAt[g]
			a := rgbAt(src, x, y)
			if inZone0 {
				samples[id].add(a)
			}
			link := func(other, dx, dy int) {
				if id/4 == other/4 || dist3(pal[id], pal[other]) > 3000 {
					return
				}
				if !inZone0 || (y+dy-phase.Y >= splitAt[other/4]) {
					return
				}
				b := rgbAt(src, x+dx, y+dy)
				if dist3(a, b) > 200 {
					return
				}
				var u, w [3]int
				for ch := range a {
					step := a[ch] - b[ch]
					u[ch] = (pal[id][ch] + pal[other][ch] + step + 1) / 2
					w[ch] = u[ch] - step
				}
				samples[id].add(u)
				samples[other].add(w)
			}
			if x > 0 && x%8 == 0 {
				link(left, -1, 0)
			}
			if y > 0 && y%8 == 0 {
				link(prev[x], 0, -1)
			}
			left, prev[x] = id, id
		}
	}
	for j, m := range samples {
		if m.n == 0 {
			continue
		}
		var rgb [3]int
		for ch, s := range m.sum {
			rgb[ch] = max(0, min(255, (s+m.n/2)/m.n))
		}
		f.palette[0][j] = snapChannelColor(rgb[0], rgb[1], rgb[2], lcd)
	}
	for g := range 8 {
		if splitAt[g] >= 144 {
			copy(f.palette[1][4*g:4*g+4], f.palette[0][4*g:4*g+4])
		}
	}
}

func harmonizePaletteWrites(src image.Image, phase image.Point, f *nativeFrame, cur *probeMap, v []probeVariant, writes []rasterWrite, lcd bool) {
	var firstSplit [8]int
	for g := range firstSplit {
		firstSplit[g] = 144
	}
	for _, w := range writes {
		g := int(w[0] & 7)
		y := 16 + int(w[0]&120)
		firstSplit[g] = min(firstSplit[g], y)
	}
	harmonizePaletteSplit(src, phase, f, cur, v, firstSplit, lcd)
}

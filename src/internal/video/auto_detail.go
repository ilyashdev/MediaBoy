package video

import (
	"context"
	"image"
	"image/draw"
	"math"

	"MediaBoy/internal/imaging"
)

type detailTarget struct {
	bins         [16]int
	c, s         int
	p5, p50, p95 int
	loPct, hiPct int
}

func measureDetail(f image.Image, picture image.Rectangle, contrast, sharpness int) detailTarget {
	var hist [256]int
	var bins [16]int
	var above [160]int
	edges, n := 0, 0
	for y := picture.Min.Y; y < picture.Max.Y; y++ {
		left := 0
		for x := picture.Min.X; x < picture.Max.X; x++ {
			l := lum(rgbAt(f, x, y))
			hist[l]++
			bins[l/16]++
			gx := 0
			if x > picture.Min.X {
				gx = min(64, abs8(l-left))
			}
			gy := 0
			if y > picture.Min.Y {
				gy = min(64, abs8(l-above[x]))
			}
			switch {
			case x > picture.Min.X && y > picture.Min.Y:
				edges += (gx + gy) / 2
			case x > picture.Min.X:
				edges += gx
			case y > picture.Min.Y:
				edges += gy
			}
			above[x] = l
			left = l
			n++
		}
	}
	percentile := func(target int) int {
		for v, k := range hist {
			target -= k
			if target <= 0 {
				return v
			}
		}
		return 255
	}
	p5 := percentile((n*5 + 99) / 100)
	p50 := percentile((n*50 + 99) / 100)
	p95 := percentile((n*95 + 99) / 100)
	span := p95 - p5
	// Limit gain in fades, near-flat frames and already punchy scenes.
	targetC := min(100, contrast*min(200, max(0, 300-span), 4*span)/100)
	hiPct := (bins[14] + bins[15]) * 100 / max(1, n)
	loPct := (bins[0] + bins[1]) * 100 / max(1, n)
	if extremePct := max(hiPct, loPct); extremePct > 20 {
		scale := max(20, 100-(extremePct-20)*2)
		targetC = targetC * scale / 100
	}
	targetS := min(100, sharpness*min(125, max(65, 135-2*edges/max(1, n)), 4*span)/100)
	return detailTarget{bins, targetC, targetS, p5, p50, p95, loPct, hiPct}
}

func buildShotLUT(targets []detailTarget) ([256]uint8, bool) {
	var lut [256]uint8
	lut[0], lut[255] = 0, 255
	cnt := max(1, len(targets))
	var sumP50, sumP95, sumLo, sumHi, sumC int
	for _, t := range targets {
		sumP50 += t.p50
		sumP95 += t.p95
		sumLo += t.loPct
		sumHi += t.hiPct
		sumC += t.c
	}
	if sumC == 0 {
		return lut, false
	}
	avgP50 := sumP50 / cnt
	avgP95 := sumP95 / cnt
	avgLo := sumLo / cnt
	avgHi := sumHi / cnt

	darkShot := avgP95 < 150 || (avgP50 < 60 && avgLo > 35)
	brightShot := avgP50 > 180 || avgHi > 25
	if !darkShot && !brightShot {
		return lut, false
	}
	var gamma float64 = 1.0
	if darkShot {
		darkness := max(0.0, min(1.0, max(float64(150-avgP95)/90.0, float64(60-avgP50)/50.0)))
		gamma = 1.0 - 0.24*darkness
	}
	var bright float64
	if brightShot {
		bright = max(0.0, min(1.0, max(float64(avgP50-180)/65.0, float64(avgHi-25)/45.0)))
	}
	changed := false
	for y := 1; y < 255; y++ {
		fy := float64(y)
		if darkShot && gamma < 0.999 {
			fy = 255.0 * math.Pow(fy/255.0, gamma)
		}
		if bright > 0 && y > 145 {
			u := float64(y-145) / 110.0
			fy -= 18.0 * bright * u * (1.0 - u) * 4.0
		}
		v := max(int(lut[y-1]), min(255, int(math.Round(fy))))
		lut[y] = uint8(v)
		if v != y {
			changed = true
		}
	}
	return lut, changed
}

func applyShotExposure(src image.Image, picture image.Rectangle, lut [256]uint8) image.Image {
	out := image.NewRGBA(src.Bounds())
	draw.Draw(out, out.Bounds(), image.Black, image.Point{}, draw.Src)
	draw.Draw(out, picture, src, picture.Min, draw.Src)
	for y := picture.Min.Y; y < picture.Max.Y; y++ {
		for x := picture.Min.X; x < picture.Max.X; x++ {
			p := out.Pix[out.PixOffset(x, y):]
			v := (77*int(p[0]) + 150*int(p[1]) + 29*int(p[2]) + 128) >> 8
			tv := int(lut[v])
			if tv == v {
				continue
			}
			if (p[0] == p[1] && p[1] == p[2]) || v == 0 {
				p[0], p[1], p[2] = uint8(tv), uint8(tv), uint8(tv)
				continue
			}
			scale := float64(tv) / float64(v)
			sr, sg, sb := float64(p[0])*scale, float64(p[1])*scale, float64(p[2])*scale
			if hi := max(sr, sg, sb); hi > 255.0 && hi > float64(tv) {
				t := (hi - 255.0) / (hi - float64(tv))
				sr += (float64(tv) - sr) * t
				sg += (float64(tv) - sg) * t
				sb += (float64(tv) - sb) * t
			}
			p[0] = uint8(max(0, min(255, int(math.Round(sr)))))
			p[1] = uint8(max(0, min(255, int(math.Round(sg)))))
			p[2] = uint8(max(0, min(255, int(math.Round(sb)))))
		}
	}
	return out
}

// Only the temporal filter needs playback order. Keep the two image
// passes parallel and the smoothing state continuous across batches.
func autoDetail(ctx context.Context, frames []image.Image, picture image.Rectangle, contrast, sharpness int) error {
	if len(frames) == 0 || contrast == 0 && sharpness == 0 {
		return ctx.Err()
	}
	if picture.Empty() {
		picture = frames[0].Bounds()
	}
	n := picture.Dx() * picture.Dy()
	targets := make([]detailTarget, len(frames))
	parallelCells(len(frames), true, func(i int) {
		if ctx.Err() == nil {
			targets[i] = measureDetail(frames[i], picture, contrast, sharpness)
		}
	})
	if err := ctx.Err(); err != nil {
		return err
	}

	var prior [16]int
	var c, s int
	type shotSpan struct {
		start, end int
		lut        [256]uint8
		active     bool
	}
	var shots []shotSpan
	shotStart := 0
	for i := range targets {
		t := &targets[i]
		targetC, targetS, bins := t.c, t.s, t.bins
		change := 0
		for k, v := range bins {
			change += abs8(v - prior[k])
		}
		prior = bins
		isCut := i > 0 && change > n*3/4
		if isCut {
			lut, active := buildShotLUT(targets[shotStart:i])
			shots = append(shots, shotSpan{shotStart, i, lut, active})
			shotStart = i
		}
		if i == 0 || change > n {
			c, s = targetC*16, targetS*16
		} else {
			c += max(-48, min(48, (targetC*16-c)/6))
			s += max(-80, min(80, (targetS*16-s)/6))
		}
		t.c, t.s = (c+8)/16, (s+8)/16
	}
	lut, active := buildShotLUT(targets[shotStart:])
	shots = append(shots, shotSpan{shotStart, len(targets), lut, active})

	shotIdx := make([]int, len(frames))
	for si, sh := range shots {
		for i := sh.start; i < sh.end; i++ {
			shotIdx[i] = si
		}
	}

	parallelCells(len(frames), true, func(i int) {
		if ctx.Err() != nil {
			return
		}
		f := frames[i]
		if sh := shots[shotIdx[i]]; sh.active {
			f = applyShotExposure(f, picture, sh.lut)
		}
		frames[i] = imaging.EnhanceFrame(f, picture, targets[i].c, targets[i].s)
	})
	return ctx.Err()
}

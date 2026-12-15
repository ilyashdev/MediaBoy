package video

import (
	"context"
	"image"

	"MediaBoy/internal/imaging"
)

type detailTarget struct {
	bins [16]int
	c, s int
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
	span := percentile((n*95+99)/100) - percentile((n*5+99)/100)
	// Limit gain in fades, near-flat frames and already punchy scenes.
	targetC := min(100, contrast*min(200, max(0, 300-span), 4*span)/100)
	hiPct := (bins[14] + bins[15]) * 100 / max(1, n)
	loPct := (bins[0] + bins[1]) * 100 / max(1, n)
	if extremePct := max(hiPct, loPct); extremePct > 20 {
		scale := max(20, 100-(extremePct-20)*2)
		targetC = targetC * scale / 100
	}
	targetS := min(100, sharpness*min(125, max(30, 145-4*edges/n), 4*span)/100)
	return detailTarget{bins, targetC, targetS}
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
	var prior [16]int
	var c, s int
	var batch [64]detailTarget
	for start := 0; start < len(frames); start += len(batch) {
		size := min(len(batch), len(frames)-start)
		parallelCells(size, true, func(j int) {
			if ctx.Err() == nil {
				batch[j] = measureDetail(frames[start+j], picture, contrast, sharpness)
			}
		})
		if err := ctx.Err(); err != nil {
			return err
		}
		for j := range size {
			t := &batch[j]
			targetC, targetS, bins := t.c, t.s, t.bins
			change := 0
			for j, k := range bins {
				change += abs8(k - prior[j])
			}
			prior = bins
			if start+j == 0 || change > n {
				c, s = targetC*16, targetS*16
			} else {
				c += max(-48, min(48, (targetC*16-c)/6))
				s += max(-80, min(80, (targetS*16-s)/6))
			}
			t.c, t.s = (c+8)/16, (s+8)/16
		}
		parallelCells(size, true, func(j int) {
			if ctx.Err() == nil {
				frames[start+j] = imaging.EnhanceFrame(frames[start+j], picture, batch[j].c, batch[j].s)
			}
		})
	}
	return ctx.Err()
}

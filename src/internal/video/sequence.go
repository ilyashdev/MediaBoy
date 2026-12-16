package video

import (
	"context"
	"image"
)

// The encoder revisits the same analysis during quality fitting. Store only
// one byte per cell, never a copy of the input video. A stable run ends at
// a scene cut even if parts of the new background have similar colours.
type sequenceFrame struct {
	cut    bool
	motion int64
	hold   [360]byte
}

// Find an integer translation for one cell. Flat cells keep their position.
// Validate the full block after the sparse search to reject chance matches
// in noise, occlusions and repeating textures.
func localMotion(cur, prev image.Image, x, y int) image.Point {
	score := func(dx, dy, stride, limit int) int {
		sum := 0
		for j := 0; j < 8; j += stride {
			for i := 0; i < 8; i += stride {
				a, b := rgbAt(cur, x+i, y+j), rgbAt(prev, x+i+dx, y+j+dy)
				sum += abs8(a[0]-b[0]) + abs8(a[1]-b[1]) + abs8(a[2]-b[2])
				if sum >= limit {
					return sum
				}
			}
		}
		return sum
	}
	var motion image.Point
	initial := score(0, 0, 2, 1<<30)
	if initial <= 16*10 {
		return motion
	}
	best := min(16*18, initial/2)
	for dy := max(-4, -y); dy <= min(4, 136-y); dy++ {
		for dx := max(-4, -x); dx <= min(4, 152-x); dx++ {
			if v := score(dx, dy, 2, best); v < best {
				best, motion = v, image.Pt(dx, dy)
			}
		}
	}
	if motion != (image.Point{}) {
		limit := min(64*18, score(0, 0, 1, 1<<30)/2)
		if score(motion.X, motion.Y, 1, limit) >= limit {
			return image.Point{}
		}
	}
	return motion
}

func analyzeSequence(ctx context.Context, n int, at func(int) image.Image) ([]sequenceFrame, error) {
	if n == 0 {
		return nil, nil
	}
	seq := make([]sequenceFrame, n)
	seq[0].cut = true
	seq[0].motion = 360 * 24
	for i := 1; i < n; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a, b := at(i-1), at(i)
		changed := 0
		// Sample all pixels so thin contours between tile centres count.
		for k := range 360 {
			sum, moving := 0, 0
			for j := range 64 {
				x, y := k%20*8+j%8, k/20*8+j/8
				p, r := rgbAt(a, x, y), rgbAt(b, x, y)
				d := abs8(p[0]-r[0]) + abs8(p[1]-r[1]) + abs8(p[2]-r[2])
				sum += d
				if d > 24 {
					moving++
				}
			}
			if sum < 64*10 && moving <= 3 {
				seq[i-1].hold[k] = 1
			}
			if sum > 64*90 {
				changed++
			}
			// Cap the cost of cuts. They cannot consume the entire budget.
			seq[i].motion += int64(12 + min(96, sum/64))
		}
		// A coherent pan can replace every pixel without a scene cut.
		if changed > 216 && scroll(a, b, image.Point{}) == (image.Point{}) {
			seq[i].cut = true
			seq[i-1].hold = [360]byte{}
		}
	}
	for i := n - 2; i >= 0; i-- {
		for k, stable := range seq[i].hold {
			if stable != 0 {
				seq[i].hold[k] = min(4, 1+seq[i+1].hold[k])
			}
		}
	}
	return seq, nil
}

package video

import "image"

// Luma carries most fine detail. Keep a separate RGB term so equally
// bright but differently coloured objects do not merge.
func nativeError(x, y, z int) int {
	l := 3*x + 6*y + z
	return (2*(x*x+y*y+z*z) + l*l/32) / 3
}

// Pick a mix of old and freshly trained subpalettes. Replace an old
// group only if its replacement helps more than it hurts the tiles that
// depend on it. Keeping palette IDs stable makes map deltas cheaper.
func nativeGroups(src image.Image, old, fresh [32][3]int, q int) [32][3]int {
	return selectNativeGroups(src, old, fresh, q, false)
}

func selectNativeGroups(src image.Image, old, fresh [32][3]int, q int, lcd bool) [32][3]int {
	var cost [16][360]int
	var pool [64][3]int
	copy(pool[:], old[:])
	copy(pool[32:], fresh[:])
	// Retain the RGB555 codes for the stream; compare only their displayed colours.
	display := pool
	if lcd {
		for j, c := range pool {
			display[j] = cgbDisplayColor(c)
		}
	}
	for k := range 360 {
		for j := range 64 {
			x, y := j%8, j/8
			c := rgbAt(src, k%20*8+x, k/20*8+y)
			for p := range cost {
				best := 1 << 30
				for _, col := range display[4*p : 4*p+4] {
					best = min(best, nativeError(c[0]-col[0], c[1]-col[1], c[2]-col[2]))
				}
				cost[p][k] += best
			}
		}
	}
	ids := [8]int{0, 1, 2, 3, 4, 5, 6, 7}
	// Best and runner-up make all eight possible evictions cheap to score.
	for range 8 {
		var gain [8][8]int
		for k := range 360 {
			best, second, owner := 1<<30, 1<<30, 0
			for slot, id := range ids {
				v := cost[id][k]
				if v < best {
					best, second, owner = v, best, slot
				} else if v < second {
					second = v
				}
			}
			for cand := range 8 {
				v := cost[cand+8][k]
				for slot, id := range ids {
					if id >= 8 {
						continue
					}
					alt := best
					if owner == slot {
						alt = second
					}
					gain[slot][cand] += best - min(alt, v)
				}
			}
		}
		score := 64 * 360 * min(24, q*2)
		replace, with := -1, 0
		for slot, row := range gain {
			for cand, v := range row {
				if v > score {
					score, replace, with = v, slot, cand+8
				}
			}
		}
		if replace < 0 {
			break
		}
		ids[replace] = with
	}
	for i, id := range ids {
		copy(old[i*4:i*4+4], pool[id*4:id*4+4])
	}
	return old
}

// Relax only low-contrast tiles. A thin stroke crossing a flat tile
// raises the range even when it occupies a single pixel.
func nativeTolerance(src image.Image, k, q int) int {
	if q == 0 {
		return 0
	}
	lo, hi := 255, 0
	for j := range 64 {
		c := rgbAt(src, k%20*8+j%8, k/20*8+j/8)
		v := (77*c[0] + 150*c[1] + 29*c[2]) >> 8
		lo, hi = min(lo, v), max(hi, v)
	}
	switch {
	case hi-lo < 24 && (hi-lo < 8 || (hi < 216 && lo > 40)):
		return q * 2
	case hi-lo >= 96:
		return q / 2
	default:
		return q
	}
}

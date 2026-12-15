package video

import (
	"image"
	"sort"
)

// The first pass measures real packets, including bank tails. Keep its
// per-frame decisions independent of bytes spent by the second pass.
type nativeBudgetFrame struct {
	start, uploads, limit, capacity, loss int
	spare, promote                        bool
}

// Approximate local structural loss on the reconstructed background.
// Compare variation about the mean, so even a faint outline on a dark
// background counts. Ignore the two optional sprites for this estimate.
func nativeStructureLoss(src image.Image, phase image.Point, f *nativeFrame, cur *probeMap, variants []probeVariant) int {
	return nativeStructureLossAt(src, phase, f, cur, variants, 64)
}

func nativeStructureLossAt(src image.Image, phase image.Point, f *nativeFrame, cur *probeMap, variants []probeVariant, baseLine int) int {
	total := 0
	for k := range 360 {
		p := cur[k/20*32+k%20]
		var sum, shown, sq, err int64
		for i, id := range pattern(variants, p).pixels {
			x, y := k%20*8+i%8, k/20*8+i/8
			a := int64(lum(rgbAt(src, x, y)))
			zone := 0
			if y >= baseLine+phase.Y {
				zone = 1
			}
			b := int64(lum(f.palette[zone][4*int(p[1]&7)+int(id)]))
			sum += a
			shown += b
			sq += a * a
			err += (a - b) * (a - b)
		}
		variance := 64*sq - sum*sum
		residual := 64*err - (sum-shown)*(sum-shown)
		total += int(min(1024, 1024*residual/(variance+4096*32)))
	}
	return total
}

// Spend the measured slack on the most damaged frames first. Costs are
// estimates: each additional tile can require 16 raw bytes and a map
// entry. Bank alignment and different cache histories can change them.
// Estimate the HDMA prefix from the first pass. The final pass checks
// live references again because the cache may have changed.
func planNativeDetail(stats []nativeBudgetFrame, slack int) bool {
	var rank []int
	for i, s := range stats {
		if !s.spare && s.loss > 0 && s.uploads < s.capacity {
			rank = append(rank, i)
		}
	}
	sort.SliceStable(rank, func(i, j int) bool { return stats[rank[i]].loss > stats[rank[j]].loss })
	changed := false
	for _, i := range rank {
		cost := 64 + 18*(stats[i].capacity-stats[i].uploads)
		if cost <= slack {
			stats[i].promote = true
			slack -= cost
			changed = true
		}
	}
	return changed
}

// A tolerance in absolute RGB units can exceed the energy of the whole
// contour during a fade. Keep a small noise floor, and scale the required
// gain with local contrast instead. Flat cells retain normal hysteresis.
func weakContourThreshold(span, threshold int) int {
	if span < 4 || span > 32 {
		return threshold
	}
	return min(threshold, max(1, span*span/128))
}

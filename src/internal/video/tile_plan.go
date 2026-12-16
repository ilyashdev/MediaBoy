package video

import (
	"bytes"
	"context"
	"image"
	"sort"
)

// A slot that expires soon can only serve near deadlines. Assign those
// slots first, preserving long lifetimes for distant requests. Among
// eligible requests take the highest accumulated avoided loss.
func (c *tileCache) fill(p *cgbPicture, slots []int, end *[512]int, list []tileRequest, i int) (now, future int64) {
	sort.SliceStable(slots, func(a, b int) bool { return end[slots[a]] < end[slots[b]] })
	var changed [512]bool
	left, right := p.cursor, p.cursor+len(p.tiles)
	var head [tileHorizon]int
	for _, id := range slots {
		h := end[id] - i
		for head[h] < len(list) && (list[head[h]].gain == 0 || list[head[h]].due > end[id]) {
			head[h]++
		}
		if head[h] == len(list) {
			continue
		}
		b := &list[head[h]]
		now += b.now
		future += b.gain - b.now
		if len(p.tiles) == 0 && right == left {
			left, right = id, id+1
		}
		left, right = min(left, id), max(right, id+1)
		c.tiles[id], c.ready[id], c.keep[id] = b.tile, true, b.due+1
		changed[id] = true
		b.gain = 0
	}
	if left == right {
		return now, future
	}
	// Intermediate slots can be padding when a later deadline was skipped.
	// Any padding outside the original packet is dead in the baseline.
	data := make([]probeTile, right-left)
	for id := left; id < right; id++ {
		if !changed[id] && id >= p.cursor && id < p.cursor+len(p.tiles) {
			data[id-left] = p.tiles[id-p.cursor]
		} else {
			data[id-left] = c.tiles[id]
		}
	}
	p.cursor, p.tiles = left, data
	return now, future
}

// Branch on immediate restoration versus reserving space for future
// misses. Predicted improvements rank the beam but never accumulate
// across frames. Only actual hits earn a permanent reward.
type tilePath struct {
	cache           tileCache
	score, estimate int64
	start           [tileHorizon]int
	data            [tileHorizon][]probeTile
}

func scheduleTiles(ctx context.Context, pics []cgbPicture, dict []probeTile, bids [][]tileBid, vblank int) []cgbPicture {
	plans := append([]cgbPicture(nil), pics...)
	dead := cgbDead(pics)
	var cache tileCache
	for id, t := range dict {
		cache.tiles[id], cache.ready[id] = t.canonical(), true
	}
	const width = 8
	beam := make([]tilePath, 1, width*2)
	beam[0].cache = cache
	next := make([]tilePath, 0, width*2)
	for i := range plans {
		if ctx.Err() != nil {
			return nil
		}
		p := &plans[i]
		var keys [nativeMaxTilesCH3]probeTile
		for j, t := range p.tiles {
			keys[j] = t.canonical()
		}
		end := tileExpiry(pics, i, vblank)
		var prev *cgbPicture
		if i > 0 {
			prev = &plans[i-1]
		}
		step := i % tileHorizon
		last := step == tileHorizon-1 || i+1 == len(plans)
		for j := range beam {
			path := &beam[j]
			c := &path.cache
			for k := range p.tiles {
				id := p.cursor + k
				c.tiles[id], c.ready[id], c.keep[id] = keys[k], true, 0
			}
			demand, hits := c.demand(bids, i, &end)
			commit := func(requests []tileRequest, slots []int) {
				q := *p
				next = append(next, *path)
				child := &next[len(next)-1]
				var now, predicted int64
				if len(slots) > 0 {
					now, predicted = child.cache.fill(&q, slots, &end, requests, i)
				}
				child.data[step], child.start[step] = q.tiles, q.cursor
				// Bid scores scale pixel errors by a weight near 100.
				// Charge one unit per channel per pixel for an extra slot.
				child.score += hits + now - int64(len(q.tiles)-len(p.tiles))*64*3*100
				child.estimate = child.score + predicted/2
			}
			var slots []int
			if len(demand) > 0 {
				slots = c.placement(p, prev, &dead[i], &end, i, vblank, len(demand))
			}
			if len(slots) > 0 && i+1 < len(plans) {
				var urgent []tileRequest
				for _, b := range demand {
					if b.now > 0 {
						urgent = append(urgent, b)
					}
				}
				if len(urgent) < len(demand) {
					sort.SliceStable(urgent, func(a, b int) bool { return urgent[a].now > urgent[b].now })
					commit(urgent, c.placement(p, prev, &dead[i], &end, i, vblank, len(urgent)))
				}
			}
			commit(demand, slots)
		}
		sort.SliceStable(next, func(a, b int) bool { return next[a].estimate > next[b].estimate })
		beam, next = next[:min(width, len(next))], beam[:0]
		if last {
			for j := 0; j <= step; j++ {
				q := &plans[i-step+j]
				q.cursor, q.tiles = beam[0].start[j], beam[0].data[j]
			}
			beam = beam[:1]
		}
	}
	return plans
}

type tileEdit struct {
	frame, index int
	pair         [2]byte
	gain         int64
}

// Remove unreferenced speculative uploads after the spatial and temporal
// selections. A shorter packet can only reduce the early HDMA prefix.
func applyTileEdits(base, plan []cgbPicture, edits []tileEdit) []cgbPicture {
	pics := append([]cgbPicture(nil), plan...)
	for _, e := range edits {
		pics[e.frame].cells[e.index] = e.pair
	}
	dead := cgbDead(pics)
	for i := range pics {
		p := &pics[i]
		for len(p.tiles) > 0 && dead[i][p.cursor+len(p.tiles)-1] {
			p.tiles = p.tiles[:len(p.tiles)-1]
		}
		for len(p.tiles) > 0 && dead[i][p.cursor] {
			p.tiles = p.tiles[1:]
			p.cursor++
		}
		if len(p.tiles) == 0 {
			p.cursor = base[i].cursor
		}
	}
	return pics
}

func optimizeTileStream(ctx context.Context, rom []byte, used int, frames []image.Image, ref []nativeFrame, pics []cgbPicture, dict []probeTile, codes *rowCodes, maps []probeMap, seq []sequenceFrame, lcd bool, vblank, budget int, fits func(int) bool) ([]byte, int) {
	bids := collectTileBids(ctx, frames, ref, pics, dict, seq, lcd)
	if ctx.Err() != nil {
		return rom, used
	}
	dict = refineStatic(dict, pics, bids)
	header := bytes.Clone(rom[:16384])
	for id, t := range dict {
		copy(header[0x2000+16*id:], t[:])
	}
	for i := range bids {
		bids[i] = sharedMasks(bids[i])
	}
	plan := scheduleTiles(ctx, pics, dict, bids, vblank)
	if ctx.Err() != nil {
		return rom, used
	}
	edits := selectTileEdits(ctx, frames, ref, plan, dict, seq, lcd, vblank)
	edits = guardTileEdits(ctx, frames, ref, plan, dict, seq, lcd, edits)
	if ctx.Err() != nil {
		return rom, used
	}
	// Prefer high gain per incremental byte when map deltas, compression
	// and bank tails prevent keeping all edits. No frame is dropped.
	sort.SliceStable(edits, func(a, b int) bool { return edits[a].gain > edits[b].gain })
	var accepted []cgbPicture
	try := func(n int) bool {
		chosen := edits[:n]
		if n > 0 && n < len(edits) {
			// Thinning may remove a temporal or spatial neighbor on
			// which a previously accepted edit depended.
			chosen = append([]tileEdit(nil), chosen...)
			sort.Slice(chosen, func(i, j int) bool {
				a, b := chosen[i], chosen[j]
				if a.frame != b.frame {
					return a.frame < b.frame
				}
				return a.index < b.index
			})
			chosen = guardTileEdits(ctx, frames, ref, plan, dict, seq, lcd, chosen)
		}
		trial := applyTileEdits(pics, plan, chosen)
		out, size := packTilePlan(ctx, header, ref, trial, codes, budget)
		if ctx.Err() != nil {
			return false
		}
		trained := bytes.Clone(header)
		rows := trainPacketRows(trained, trial)
		alt, altSize := packTilePlan(ctx, trained, ref, trial, rows, budget)
		if ctx.Err() != nil {
			return false
		}
		if len(alt) < len(out) {
			out, size = alt, altSize
		}
		if !fits(len(out)) || len(chosen) == 0 && len(out) >= len(rom) {
			return false
		}
		accepted, rom, used = trial, out, size
		return true
	}
	if !try(len(edits)) && len(edits) > 0 {
		lo, hi := 0, len(edits)
		for step := 0; step < 7 && hi-lo > 1 && ctx.Err() == nil; step++ {
			mid := (lo + hi) / 2
			if try(mid) {
				lo = mid
			} else {
				hi = mid
			}
		}
		if accepted == nil && ctx.Err() == nil {
			try(0)
		}
	}
	if accepted != nil {
		for i := range maps {
			maps[i] = accepted[i].cells
		}
	}
	return rom, used
}

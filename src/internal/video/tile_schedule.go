package video

import (
	"bytes"
	"context"
	"image"
	"math/bits"
	"sort"
)

const tileHorizon = 12

func tileID(p [2]byte) int { return int(p[0]) + 32*int(p[1]&8) }

func eachTileRef(p *cgbPicture, visit func(int)) {
	for k := range 360 {
		visit(tileID(p.cells[k/20*32+k%20]))
	}
	if p.fx.sx|p.fx.sy != 0 {
		for _, e := range p.fx.edges {
			visit(tileID(e))
		}
	}
	for _, o := range p.fx.objs[:p.fx.objCount] {
		visit(tileID([2]byte{o[2], o[3]}))
	}
}

type tileBid struct {
	tile probeTile
	gain int64
}

// The first encode gives exact scroll, raster palettes and sprite coverage.
// Estimate only removable pattern error above the best four-colour fit.
func collectTileBids(ctx context.Context, frames []image.Image, ref []nativeFrame, pics []cgbPicture, dict []probeTile, seq []sequenceFrame, lcd bool) [][]tileBid {
	bids := make([][]tileBid, len(pics))
	v := make([]probeVariant, 512*4)
	copy(v, probeVariants(dict))
	var debt [360]int
	var grid repairGrid
	for i := range pics {
		if ctx.Err() != nil {
			return nil
		}
		p := &pics[i]
		copy(v[p.cursor*4:], probeVariants(p.tiles))
		cgbGrid(&grid, frames[i], nil, nil, p, ref[i].palette[0], v, lcd)
		if seq[i].cut || i > 0 && (p.fx.sx != pics[i-1].fx.sx || p.fx.sy != pics[i-1].fx.sy) {
			clear(debt[:])
		}
		unique := make(map[probeTile]int)
		for k := range grid {
			c := &grid[k]
			end := c.options[c.n-1]
			if !end.upload {
				debt[k] = 0
				continue
			}
			base := c.options[0].cost
			if c.n == 3 {
				base = min(base, c.options[1].cost)
			}
			gain := base - end.cost
			if gain <= 0 {
				debt[k] = 0
				continue
			}
			if i > 0 && seq[i-1].hold[k] == 0 {
				debt[k] = 0
			}
			// Increase the weight of large local errors and persistent defects.
			score := int64(gain) * int64(focusWeight(k)+min(100, gain/4096)+debt[k]*18)
			debt[k] = min(5, debt[k]+1)
			tile := end.tile.canonical()
			if j, ok := unique[tile]; ok {
				bids[i][j].gain += score
			} else {
				unique[tile] = len(bids[i])
				bids[i] = append(bids[i], tileBid{tile, score})
			}
		}
		sort.SliceStable(bids[i], func(a, b int) bool { return bids[i][a].gain > bids[i][b].gain })
		// Keep the search and storage bounded on long, noisy clips.
		if len(bids[i]) > 128 {
			bids[i] = append([]tileBid(nil), bids[i][:128]...)
		}
	}
	return bids
}

// Reassign only immutable slots that the accepted stream never reads.
// This also protects border and sprite patterns on loop restart.
func refineStatic(dict []probeTile, pics []cgbPicture, bids [][]tileBid) []probeTile {
	out := append([]probeTile(nil), dict...)
	var busy [512]bool
	for i := range pics {
		eachTileRef(&pics[i], func(id int) { busy[id] = true })
	}
	var free []int
	seen := map[probeTile]bool{}
	for id, t := range dict {
		if busy[id] || id < 10 {
			seen[t.canonical()] = true
		} else {
			free = append(free, id)
		}
	}
	if len(free) == 0 {
		return out
	}
	scores := map[probeTile]int64{}
	for _, list := range bids {
		for _, b := range list {
			if !seen[b.tile] {
				scores[b.tile] += b.gain
			}
		}
	}
	rank := make([]tileBid, 0, len(scores))
	for tile, g := range scores {
		rank = append(rank, tileBid{tile, g})
	}
	sort.Slice(rank, func(i, j int) bool {
		a, b := rank[i], rank[j]
		if a.gain == b.gain {
			return bytes.Compare(a.tile[:], b.tile[:]) < 0
		}
		return a.gain > b.gain
	})
	for j, b := range rank[:min(len(rank), len(free))] {
		out[free[j]] = b.tile
	}
	return out
}

// A centroid has one 2bpp index per pixel. Only combine close, consistently
// oriented masks; the actual palette-dependent error is checked again later.
func sharedMasks(list []tileBid) []tileBid {
	n := min(32, len(list))
	var extra []tileBid
	var used [32]bool
	for i, a := range list[:n] {
		if used[i] {
			continue
		}
		group := []tileBid{a}
		for j := i + 1; j < n; j++ {
			if used[j] {
				continue
			}
			d := 0
			for r := 0; r < 16; r += 2 {
				b := list[j].tile
				d += bits.OnesCount8((a.tile[r] ^ b[r]) | (a.tile[r+1] ^ b[r+1]))
			}
			if d <= 6 {
				group = append(group, list[j])
				used[j] = true
			}
		}
		if len(group) < 2 {
			continue
		}
		var center tileBid
		for _, b := range group {
			center.gain += b.gain
		}
		for px := range 64 {
			var votes [4]int64
			var best byte
			for _, b := range group {
				v := b.tile.pixel(px)
				votes[v] += b.gain
				if votes[v] > votes[best] {
					best = v
				}
			}
			center.tile.put(px, best)
		}
		center.tile = center.tile.canonical()
		center.gain = center.gain * 3 / 4
		extra = append(extra, center)
	}
	return append(list, extra...)
}

// Determine the last display on which a new cache entry can be read.
// The prefix of a transfer is written a refresh before presentation.
func tileExpiry(pics []cgbPicture, i, vblank int) [512]int {
	var end [512]int
	last := min(len(pics), i+tileHorizon)
	for id := 272; id < 512; id++ {
		end[id] = last - 1
	}
	for j := last - 1; j > i; j-- {
		p := &pics[j]
		for k := range p.tiles {
			until := j - 1
			if k < len(p.tiles)-vblank {
				until--
			}
			end[p.cursor+k] = until
		}
	}
	return end
}

type tileRequest struct {
	tileBid
	due int
	now int64
}

// Only alter slots after their final baseline read. Future uses of
// speculative patterns are protected separately until their deadlines.
type tileCache struct {
	tiles [512]probeTile
	ready [512]bool
	keep  [512]int // exclusive
}

func (c *tileCache) demand(bids [][]tileBid, i int, end *[512]int) ([]tileRequest, int64) {
	type slot struct{ until, id int }
	resident := make(map[probeTile]slot, 512)
	var hits int64
	for id, t := range c.tiles {
		if !c.ready[id] {
			continue
		}
		until := end[id] + 1
		if id < 272 {
			until = len(bids)
		}
		if until > resident[t].until {
			resident[t] = slot{until, id}
		}
	}
	var list []tileRequest
	byTile := map[probeTile]int{}
	for j := i; j < min(i+tileHorizon, len(bids)); j++ {
		for _, b := range bids[j] {
			if s := resident[b.tile]; s.until > j {
				id := s.id
				if i == j {
					hits += b.gain
				}
				c.keep[id] = max(c.keep[id], j+1)
				continue
			}
			gain := b.gain * 4 / int64(4+j-i)
			if at, ok := byTile[b.tile]; ok {
				list[at].gain += gain
			} else {
				byTile[b.tile] = len(list)
				list = append(list, tileRequest{tileBid: tileBid{b.tile, gain}, due: j})
			}
			if j == i {
				list[byTile[b.tile]].now += b.gain
			}
		}
	}
	sort.SliceStable(list, func(a, b int) bool { return list[a].gain > list[b].gain })
	return list, hits
}

// Enumerate feasible contiguous ranges around the original packet. Moving
// its start left is legal only if every new early write is hidden.
func (c *tileCache) placement(p *cgbPicture, prev *cgbPicture, dead *[512]bool, end *[512]int, i, vblank, room int) []int {
	var free earlySlots
	if prev != nil {
		free = availableSlots(&prev.cells, &prev.fx)
		// A predicted use on the preceding display may be released
		// during VBlank, but never by the preceding HDMA prefix.
		for id := 511; id >= 272; id-- {
			if c.keep[id] == i {
				free[id] = 0
			} else {
				free[id] = min(free[id], 1+free[id+1])
			}
		}
	}
	start, stop := p.cursor, p.cursor+len(p.tiles)
	allowed := func(id int) bool { return dead[id] && c.keep[id] <= i && end[id] >= i }
	var holes []int
	for id := start; id < stop; id++ {
		if allowed(id) {
			holes = append(holes, id)
		}
	}
	if len(holes) >= room {
		return holes
	}
	// Score all start addresses with prefix sums. Prefer ranges whose
	// contents survive future uploads. No gap may be introduced in a packet.
	var weight [513]int
	for j := 272; j < 512; j++ {
		weight[j+1] = weight[j] + 32 + end[j] - i
	}
	best, left, right := 0, start, stop
	first := start
	if len(p.tiles) == 0 {
		first = 511
	}
	for a := first; a >= 272; a-- {
		if a < start || len(p.tiles) == 0 {
			if !allowed(a) {
				if len(p.tiles) > 0 {
					break
				}
				continue
			}
		}
		b := stop
		if len(p.tiles) == 0 {
			b = a
		}
		limit := min(512, a+vblank+free[a], a+len(p.tiles)+room-len(holes))
		if b > limit {
			continue
		}
		for b < limit && allowed(b) {
			b++
		}
		score := weight[b] - weight[a]
		if score > best {
			best, left, right = score, a, b
		}
	}
	for id := left; id < right; id++ {
		if id < start || id >= stop {
			holes = append(holes, id)
		}
	}
	return holes
}

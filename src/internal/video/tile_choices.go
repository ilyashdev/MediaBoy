package video

import (
	"context"
	"image"
	"sort"
)

// Keep physical IDs when compacting the search list. No slot is
// addressable before its first upload or during its next HDMA overwrite.
func cacheVariants(v []probeVariant, ready *[512]bool, next *cgbPicture, vblank int, dst []probeVariant) []probeVariant {
	dst = dst[:0]
	for id, ok := range ready {
		if !ok || next != nil && id >= next.cursor && id < next.cursor+len(next.tiles)-vblank {
			continue
		}
		dst = append(dst, v[id*4:id*4+4]...)
	}
	return dst
}

func tileChoices(g *repairGrid, src image.Image, p *cgbPicture, top [32][3]int, v, legal []probeVariant, lcd bool) {
	sx, sy := int(p.fx.sx&7), int(p.fx.sy)
	pal := buildRowPalettesWrites(top, p.writes, image.Pt(sx, sy), lcd)
	for k := range g {
		c := &g[k]
		*c = repairCell{n: 1}
		pair := p.cells[k/20*32+k%20]
		x, y := k%20*8-sx, k/20*8-sy
		locked := x < 0 || y < 0
		for _, o := range p.fx.objs[:p.fx.objCount] {
			if abs8(int(o[1])-8-x) < 8 && abs8(int(o[0])-16-y) < 8 {
				locked = true
			}
		}
		var pixels [64][3]int
		for j := range pixels {
			pixels[j] = rgbAt(src, max(0, x+j%8), max(0, y+j/8))
			c.target[j] = byte(lum(pixels[j]))
		}
		evaluate := func(pair [2]byte) (repairOption, int) {
			o := repairOption{pair: pair}
			base := int(pair[1]&7) * 4
			rgb, peak := 0, 0
			for j, idx := range pattern(v, pair).pixels {
				b := pal[k/20*8+j/8][base+int(idx)]
				r := lum(b) - int(c.target[j])
				o.residual[j] = int16(r)
				rgb += dist3(pixels[j], b)
				o.cost += 2 * r * r
				peak = max(peak, r*r)
				// Penalize missing and invented edges inside a tile as well as seams.
				if j%8 != 0 {
					d := r - int(o.residual[j-1])
					o.cost += d * d / 2
				}
				if j >= 8 {
					d := r - int(o.residual[j-8])
					o.cost += d * d / 2
				}
			}
			o.cost += rgb + peak*2
			return o, rgb
		}
		current, original := evaluate(pair)
		c.options[0] = current
		if locked || current.cost < 512 {
			continue
		}
		var d probeCosts
		for j, a := range pixels {
			for b, col := range pal[k/20*8+j/8] {
				delta := lum(col) - int(c.target[j])
				d[b][j] = dist3(a, col) + 2*delta*delta
			}
		}
		// Score palettes by their achievable lower bound. Keep a second
		// palette when its best shape could beat the actual displayed tile.
		var lower [8]int
		for b := range 8 {
			for j := range 64 {
				lower[b] += min(d[4*b][j], d[4*b+1][j], d[4*b+2][j], d[4*b+3][j])
			}
		}
		for pass := 0; pass < 2; pass++ {
			b := 0
			for h := 1; h < 8; h++ {
				if lower[h] < lower[b] {
					b = h
				}
			}
			floor := lower[b]
			if floor >= current.cost {
				break
			}
			lower[b] = 1 << 30
			candidate, _ := d.improve(4*b, legal, pair, current.cost, floor)
			if candidate == pair {
				continue
			}
			alt, rgb := evaluate(candidate)
			// Keep the accepted rendering as a per-cell fallback. A cache
			// substitution may not increase its RGB error or local structure loss.
			if rgb <= original && alt.cost+64 < current.cost {
				c.options[c.n] = alt
				c.n++
			}
		}
	}
}

// Compare reconstruction residuals along the motion vector. Pixels outside
// the common area or newly revealed at occlusions contribute no inertia.
func temporalTileCost(a, b *repairCell, u, w int, m image.Point) int {
	cost := 0
	for y := max(0, -m.Y); y < min(8, 8-m.Y); y++ {
		for x := max(0, -m.X); x < min(8, 8-m.X); x++ {
			j := y*8 + x
			i := j + m.X + 8*m.Y
			if abs8(int(a.target[i])-int(b.target[j])) > 12 {
				continue
			}
			d := int(a.options[u].residual[i]) - int(b.options[w].residual[j])
			cost += d * d
		}
	}
	return cost
}

func stabilizeTiles(grids []repairGrid, k int, motion []image.Point) {
	var dp [tileHorizon][3]int64
	var via [tileHorizon][3]int
	for i := range grids {
		c := &grids[i][k]
		for j := range c.n {
			dp[i][j] = int64(c.options[j].cost)
			if i == 0 {
				continue
			}
			prev := &grids[i-1][k]
			best := int64(1 << 62)
			for u := range prev.n {
				x := dp[i-1][u] + int64(temporalTileCost(prev, c, u, j, motion[i]))
				if x < best {
					best, via[i][j] = x, u
				}
			}
			dp[i][j] += best
		}
	}
	last := len(grids) - 1
	pick := 0
	for u := range grids[last][k].n {
		if dp[last][u] < dp[last][pick] {
			pick = u
		}
	}
	for i := last; i >= 0; i-- {
		grids[i][k].pick = pick
		pick = via[i][pick]
	}
}

func selectTileEdits(ctx context.Context, frames []image.Image, ref []nativeFrame, pics []cgbPicture, dict []probeTile, seq []sequenceFrame, lcd bool, vblank int) []tileEdit {
	var edits []tileEdit
	var ready [512]bool
	v := make([]probeVariant, 512*4)
	copy(v, probeVariants(dict))
	for id := range dict {
		ready[id] = true
	}
	grids := make([]repairGrid, tileHorizon)
	legal := make([]probeVariant, 0, len(v))
	for start := 0; start < len(pics); {
		end := start + 1
		for end < len(pics) && end-start < tileHorizon && !seq[end].cut {
			end++
		}
		block := grids[:end-start]
		for j := range block {
			if ctx.Err() != nil {
				return nil
			}
			i := start + j
			p := &pics[i]
			add := probeVariants(p.tiles)
			for k := range add {
				id := p.cursor + k/4
				ready[id] = true
				add[k].entry[0] = byte(id)
				add[k].entry[1] |= 8
			}
			copy(v[4*p.cursor:], add)
			var next *cgbPicture
			if i+1 < len(pics) {
				next = &pics[i+1]
			}
			legal = cacheVariants(v, &ready, next, vblank, legal)
			tileChoices(&block[j], frames[i], p, ref[i].palette[0], v, legal, lcd)
		}
		for k := range 360 {
			active := false
			for j := range block {
				active = active || block[j][k].n > 1
			}
			if !active {
				continue
			}
			var motion [tileHorizon]image.Point
			for j := 1; j < len(block); j++ {
				i := start + j
				a, b := &pics[i-1].fx, &pics[i].fx
				x, y := k%20*8-int(b.sx&7), k/20*8-int(b.sy)
				if x < 0 || y < 0 {
					motion[j] = image.Pt(8, 8)
					continue
				}
				m := localMotion(frames[i], frames[i-1], x, y)
				motion[j] = m.Add(image.Pt(int(a.sx&7)-int(b.sx&7), int(a.sy)-int(b.sy)))
			}
			stabilizeTiles(block, k, motion[:])
			// Freeze the Viterbi neighbours while solving overlapping 2x2 windows.
			for j := range block {
				c := &block[j][k]
				for u := range c.n {
					if j > 0 {
						prev := &block[j-1][k]
						c.options[u].cost += temporalTileCost(prev, c, prev.pick, u, motion[j]) / 2
					}
					if j+1 < len(block) {
						next := &block[j+1][k]
						c.options[u].cost += temporalTileCost(c, next, u, next.pick, motion[j+1]) / 2
					}
				}
			}
		}
		for j := range block {
			g := &block[j]
			for _, off := range []int{0, 21, 1, 20} {
				for y := off / 20; y < 17; y += 2 {
					for x := off % 20; x < 19; x += 2 {
						g.window(y*20 + x)
					}
				}
			}
			p := &pics[start+j]
			var losses [360]int
			for k := range g {
				losses[k] = g[k].options[0].cost
			}
			sort.Ints(losses[:])
			for k := range g {
				c := &g[k]
				if c.pick == 0 {
					continue
				}
				o := c.options[c.pick]
				weight := focusWeight(k)
				if c.options[0].cost >= losses[342] {
					weight *= 2
				}
				price := 2
				id := tileID(o.pair)
				if id >= p.cursor && id < p.cursor+len(p.tiles) {
					price += 16
				}
				gain := int64(max(1, c.options[0].cost-o.cost)) * int64(weight) / int64(price)
				edits = append(edits, tileEdit{start + j, k/20*32 + k%20, o.pair, gain})
			}
		}
		start = end
	}
	return edits
}

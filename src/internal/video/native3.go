package video

import (
	"MediaBoy/internal/safe"
	"context"
	_ "embed"
	"image"
	"image/color"
	"runtime"
	"sort"
)

//go:embed native3.bin
var player3 []byte

// Keep the most frequent patterns fixed. Lloyd iterations over a bounded
// sample update the remaining centres using frequency-weighted index means.
func trainVQ(ctx context.Context, tiles []probeTile, counts map[probeTile]int) []probeTile {
	n := min(272, len(tiles))
	dst := append([]probeTile(nil), tiles[:n]...)
	if len(tiles) <= n {
		return dst
	}
	samples := tiles[208:min(len(tiles), 2256)]
	for pass := 0; pass < 4 && ctx.Err() == nil; pass++ {
		var sum [64][64]int64
		var weight [64]int64
		for _, p := range samples {
			var pix [64]int
			for j := range pix {
				pix[j] = int(p.pixel(j))
			}
			best, id := 1000, 0
			for k, q := range dst[208:] {
				score := 0
				for j, v := range pix {
					x := v - int(q.pixel(j))
					score += x * x
					if score >= best {
						break
					}
				}
				if score < best {
					best, id = score, k
				}
			}
			w := int64(counts[p])
			weight[id] += w
			for j, v := range pix {
				sum[id][j] += w * int64(v)
			}
		}
		for i, w := range weight {
			if w > 0 {
				var p probeTile
				for j, v := range sum[i] {
					p.put(j, byte((v+w/2)/w))
				}
				dst[i+208] = p
			}
		}
	}
	return dst
}

func rgbAt(src image.Image, x, y int) [3]int {
	if img, ok := src.(*image.RGBA); ok {
		off := img.PixOffset(x, y)
		return [3]int{int(img.Pix[off]), int(img.Pix[off+1]), int(img.Pix[off+2])}
	}
	r, g, b, _ := src.At(x, y).RGBA()
	return [3]int{int(r >> 8), int(g >> 8), int(b >> 8)}
}

// Allowed split scanlines (multiples of 8 in [16..136], excluding 80 and 120 near CH3 interrupts).
var nativeSplitLines = [...]int{16, 24, 32, 40, 48, 56, 64, 72, 88, 96, 104, 112, 128, 136}

// initTilePalettes builds 8 subpalettes by clustering local 4-color tile palettes
// on the 8x8 tile grid, optionally seeding from the previous frame's subpalettes.
func initTilePalettes(src image.Image, prev *[32][3]int) [32][3]int {
	var locals [360][4][3]int
	var tilePix [360][64][3]int
	lab := paletteLab()
	parallelCells(360, true, func(k int) {
		var pix [64][3]int
		lo, hi := 1<<30, -1
		c0, c1 := [3]int{}, [3]int{}
		for i := range 64 {
			c := rgbAt(src, k%20*8+i%8, k/20*8+i/8)
			pix[i] = c
			l := lum(c)
			if l < lo {
				lo, c0 = l, c
			}
			if l > hi {
				hi, c1 = l, c
			}
		}
		tilePix[k] = pix
		pal := [4][3]int{c0, c1, c0, c1}
		for s := 2; s < 4; s++ {
			bestD, bestC := -1, c0
			for i := range 64 {
				d := 1 << 30
				for j := range s {
					d = min(d, dist3(pix[i], pal[j]))
				}
				if d > bestD {
					bestD, bestC = d, pix[i]
				}
			}
			pal[s] = bestC
		}
		var sums [4][3]int
		var cnt [4]int
		for i := range 64 {
			bestJ, bestD := 0, 1<<30
			for j := range 4 {
				if d := dist3(pix[i], pal[j]); d < bestD {
					bestJ, bestD = j, d
				}
			}
			cnt[bestJ]++
			for ch := range 3 {
				sums[bestJ][ch] += pix[i][ch]
			}
		}
		for j := range 4 {
			if cnt[j] > 0 {
				for ch := range 3 {
					pal[j][ch] = int(gbvp3Snap[(sums[j][ch]+cnt[j]/2)/cnt[j]])
				}
			} else {
				for ch := range 3 {
					pal[j][ch] = int(gbvp3Snap[pal[j][ch]])
				}
			}
		}
		sort.SliceStable(pal[:], func(a, b int) bool { return lum(pal[a]) < lum(pal[b]) })
		locals[k] = pal
	})

	var pool [48][4][3]int
	nPool := 0
	if prev != nil {
		for g := range 8 {
			var p [4][3]int
			copy(p[:], prev[4*g:4*g+4])
			sort.SliceStable(p[:], func(a, b int) bool { return lum(p[a]) < lum(p[b]) })
			pool[nPool] = p
			nPool++
		}
	}
	palDist := func(a, b [4][3]int) int {
		d := 0
		for j := range 4 {
			d += labDistance(lab[rgbTo555(a[j])], lab[rgbTo555(b[j])])
		}
		return d
	}
	var minDist [360]int
	for k := range 360 {
		if nPool == 0 {
			minDist[k] = 1 << 30
		} else {
			best := 1 << 30
			for i := range nPool {
				best = min(best, palDist(locals[k], pool[i]))
			}
			minDist[k] = best
		}
	}
	for nPool < len(pool) {
		bestK, bestD := 0, -1
		for k := range 360 {
			if minDist[k] > bestD {
				bestK, bestD = k, minDist[k]
			}
		}
		if bestD <= 0 {
			break
		}
		pool[nPool] = locals[bestK]
		for k := range 360 {
			minDist[k] = min(minDist[k], palDist(locals[k], pool[nPool]))
		}
		nPool++
	}

	var cost [48][360]int
	parallelCells(nPool, true, func(p int) {
		var colors [4][3]int
		for j, c := range pool[p] {
			colors[j] = lab[rgbTo555(c)]
		}
		for k := range 360 {
			sum := 0
			for i := range 64 {
				c := tilePix[k][i]
				labColor := lab[rgbTo555(c)]
				best := 1 << 30
				for j := range 4 {
					best = min(best, dist3(c, pool[p][j])+labDistance(labColor, colors[j]))
				}
				sum += best
			}
			cost[p][k] = sum
		}
	})

	var bestTile [360]int
	for k := range 360 {
		bestTile[k] = 1 << 30
	}
	var out [32][3]int
	var used [48]bool
	for g := range 8 {
		bestP, bestGain := 0, int64(-1)
		for p := range nPool {
			if used[p] {
				continue
			}
			var gain int64
			for k := range 360 {
				if cost[p][k] < bestTile[k] {
					gain += int64(bestTile[k] - cost[p][k])
				}
			}
			if gain > bestGain {
				bestP, bestGain = p, gain
			}
		}
		used[bestP] = true
		for k := range 360 {
			if cost[bestP][k] < bestTile[k] {
				bestTile[k] = cost[bestP][k]
			}
		}
		copy(out[4*g:4*g+4], pool[bestP][:])
	}
	return out
}
func lum(c [3]int) int      { return (3*c[0] + 6*c[1] + c[2]) / 10 }
func dist3(a, b [3]int) int { return nativeError(a[0]-b[0], a[1]-b[1], a[2]-b[2]) }

// A coherent edge gets more detail than isolated noise with the same range.
func importance(src image.Image, k int) (weight, span int) {
	var l [64]int
	lo, hi := 255, 0
	for i := range l {
		l[i] = lum(rgbAt(src, k%20*8+i%8, k/20*8+i/8))
		lo, hi = min(lo, l[i]), max(hi, l[i])
	}
	peak, rough := 0, 0
	for y := 1; y < 7; y++ {
		for x := 1; x < 7; x++ {
			i := 8*y + x
			gx := l[i-9] + 2*l[i-1] + l[i+7] - l[i-7] - 2*l[i+1] - l[i+9]
			gy := l[i-9] + 2*l[i-8] + l[i-7] - l[i+7] - 2*l[i+8] - l[i+9]
			peak = max(peak, abs8(gx)+abs8(gy))
			rough += abs8(4*l[i] - l[i-1] - l[i+1] - l[i-8] - l[i+8])
		}
	}
	return 100 + min(55, peak/14) - min(35, rough/250), hi - lo
}

// Estimate screen translation on a sparse grid. Preserve the sub-tile
// phase only for convincing matches; cuts reset the grid.
func scroll(prev, cur image.Image, last image.Point) image.Point {
	if prev == nil {
		return image.Point{}
	}
	score := func(dx, dy int) int {
		s := 0
		for y := 8; y < 136; y += 7 {
			for x := 8; x < 152; x += 7 {
				s += abs8(lum(rgbAt(cur, x, y)) - lum(rgbAt(prev, x+dx, y+dy)))
			}
		}
		return s
	}
	initial := score(0, 0)
	best := initial
	shift := image.Point{}
	if best < 360 {
		return last
	}
	for y := -4; y <= 4; y++ {
		for x := -4; x <= 4; x++ {
			if v := score(x, y); v < best {
				best = v
				shift = image.Pt(x, y)
			}
		}
	}
	if best*4 < initial*3 && best < 6000 {
		return image.Pt((last.X+shift.X)&7, (last.Y+shift.Y)&7)
	}
	if initial < 2000 {
		return last
	}
	return image.Point{}
}
func shifted(src image.Image, p image.Point) image.Image {
	if p == (image.Point{}) {
		return src
	}
	out := image.NewRGBA(image.Rect(0, 0, 168, 152))
	for y := range 152 {
		for x := range 168 {
			out.Set(x, y, src.At(max(0, min(159, x-p.X)), max(0, min(143, y-p.Y))))
		}
	}
	return out
}

type tileWindow struct {
	image.Image
	offset image.Point
}

func (w tileWindow) At(x, y int) color.Color { return w.Image.At(x+w.offset.X, y+w.offset.Y) }
func pattern(v []probeVariant, p [2]byte) *probeVariant {
	return &v[4*(int(p[0])+32*int(p[1]&8))+int(p[1]>>5)]
}

// Give luminance structure extra weight when choosing a tile. Palette
// centroids still use all three channels.
func (d *probeCosts) detailCosts(src image.Image, k int, pal [32][3]int) {
	for i := range 64 {
		a := rgbAt(src, k%20*8+i%8, k/20*8+i/8)
		for j, b := range pal {
			delta := lum(a) - lum(b)
			d[j][i] = dist3(a, b) + 3*delta*delta
		}
	}
}

// Refit single-use uploads after the palette has converged. Do not
// rewrite shared patterns or speculative uploads for the next frame.
func retuneTiles(src image.Image, pal [32][3]int, cur *probeMap, v []probeVariant, cursor int, updates []probeTile) {
	if len(updates) == 0 {
		return
	}
	var refs [512]int
	for _, p := range cur {
		refs[int(p[0])+int(p[1]&8)*32]++
	}
	write := func(id, idx, base int, mask probeTile) {
		t, flip := mask.oriented()
		updates[id-cursor] = t
		cur[idx] = [2]byte{byte(id), 8 + byte(base/4) + flip}
		for j, off := range [...]int{0, 7, 56, 63} {
			for i := range 64 {
				v[id*4+j].pixels[i] = t.pixel(i ^ off)
			}
		}
	}
	// Palette refinement may have dropped the original reference. Spend
	// those slots on the largest remaining errors in this same frame.
	type slot struct {
		id, idx, loss int
		fallback      [2]byte
	}
	var free []slot
	for off := range updates {
		if refs[cursor+off] == 0 {
			free = append(free, slot{id: cursor + off, idx: -1})
		}
	}
	type repair struct {
		idx, base, gain int
		mask            probeTile
	}
	var list []repair
	for k := range 360 {
		idx := k/20*32 + k%20
		p := cur[idx]
		id := int(p[0]) + int(p[1]&8)*32
		private := id >= cursor && id < cursor+len(updates) && refs[id] == 1
		var d probeCosts
		d.detailCosts(src, k, pal)
		seamCosts(&d, src, k, pal, cur, v)
		mask, base := d.bestMask()
		if private {
			write(id, idx, base, mask)
			// A nearly equivalent cached pattern can release this upload.
			// Exclude the whole rewrite range so swaps cannot invalidate
			// each other's fallback references.
			floor := 0
			for j := range 64 {
				floor += d[base+int(mask.pixel(j))][j]
			}
			alt, loss := d.choose(base, v[:4*cursor], p, false, 0, floor)
			if suffix := v[4*(cursor+len(updates)):]; len(suffix) > 0 {
				if other, cost := d.choose(base, suffix, p, false, 0, floor); cost < loss {
					alt, loss = other, cost
				}
			}
			free = append(free, slot{id, idx, loss, alt})
			continue
		}
		gain := 0
		for i, x := range pattern(v, p).pixels {
			gain += d[int(p[1]&7)*4+int(x)][i] - d[base+int(mask.pixel(i))][i]
		}
		if gain > 0 {
			list = append(list, repair{idx, base, gain, mask})
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].gain > list[j].gain })
	sort.SliceStable(free, func(i, j int) bool { return free[i].loss < free[j].loss })
	for i, r := range list[:min(len(list), len(free))] {
		s := free[i]
		if r.gain <= s.loss*5/4 {
			break
		}
		if s.idx >= 0 {
			cur[s.idx] = s.fallback
		}
		write(s.id, r.idx, r.base, r.mask)
	}
}

// Compare reconstruction errors across smooth boundaries. A source
// discontinuity belongs to the picture and must not be blended away.
func seamCosts(d *probeCosts, src image.Image, k int, pal [32][3]int, cur *probeMap, v []probeVariant) {
	seamRows(d, src, k, cur, func(y int) *[32][3]int { return &pal }, func(p [2]byte, i int) byte { return pattern(v, p).pixels[i] })
}

// Compare gradients against the actual colour on each side of the
// boundary. The two rows can be on opposite sides of a raster write.
func seamRows(d *probeCosts, src image.Image, k int, cur *probeMap, row func(int) *[32][3]int, pixel func([2]byte, int) byte) {
	idx := k/20*32 + k%20
	edge := func(i, dx, dy int) {
		x, y := k%20*8+i%8, k/20*8+i/8
		a, b := rgbAt(src, x, y), rgbAt(src, x+dx, y+dy)
		diff := dist3(a, b)
		if diff >= 1600 {
			return
		}
		p := cur[idx+dx+32*dy]
		j := i ^ 56
		if dx != 0 {
			j = i ^ 7
		}
		c := row(y + dy)[int(p[1]&7)*4+int(pixel(p, j))]
		pal := row(y)
		for ch := range a {
			a[ch] += max(-48, min(48, c[ch]-b[ch]))
		}
		for id := range pal {
			col := pal[id]
			d[id][i] += dist3(a, col) * (1600 - diff) / 2400
		}
	}
	for i := range 8 {
		if k%20 > 0 {
			edge(8*i, -1, 0)
		}
		if k%20 < 19 {
			edge(8*i+7, 1, 0)
		}
		if k >= 20 {
			edge(i, 0, -1)
		}
		if k < 340 {
			edge(i+56, 0, 1)
		}
	}
}

// Alternate assignment and centroid refitting. Keep the best complete
// reconstruction because snapping centroids to RGB555 can increase error.
func refine(src image.Image, f *nativeFrame, cur *probeMap, v []probeVariant, lcd bool) {
	bestMap, bestPal := *cur, f.palette
	best := int64(1 << 62)
	for pass := range 3 {
		neighbors := *cur
		pal := evalPalette(f.palette[0], lcd)
		var scores [360]int
		parallelCells(360, true, func(k int) {
			idx := k/20*32 + k%20
			pair := cur[idx]
			var d probeCosts
			d.detailCosts(src, k, pal)
			seamCosts(&d, src, k, pal, &neighbors, v)
			base := d.bestGroup()
			score := 1 << 30
			bestPair := pair
			try := func(p [2]byte) {
				cost := 0
				for j, x := range pattern(v, p).pixels {
					cost += d[4*int(p[1]&7)+int(x)][j]
					if cost >= score {
						return
					}
				}
				score, bestPair = cost, p
			}
			try(pair)
			if pass > 0 && score > 0 {
				for b := range 8 {
					try([2]byte{pair[0], pair[1]&248 | byte(b)})
				}
				if score > 20000 {
					// A palette can only help if its unconstrained error beats the incumbent.
					for j := range 8 {
						b := (base + 4*j) % 32
						bound := 0
						for i := range 64 {
							bound += min(d[b][i], d[b+1][i], d[b+2][i], d[b+3][i])
							if bound >= score {
								break
							}
						}
						if bound >= score {
							continue
						}
						p, extra := d.improve(b, v, bestPair, score, bound)
						bestPair, score = p, bound+extra
					}
				}
			}
			cur[idx] = bestPair
			scores[k] = score
		})
		var total int64
		for _, score := range scores {
			total += int64(score)
		}
		if total >= best {
			break
		}
		best, bestMap, bestPal = total, *cur, f.palette
		if pass < 2 {
			probePaletteLCD(src, f, cur, v, lcd)
		}
	}
	*cur, f.palette = bestMap, bestPal
}

// Stage expensive misses a frame early without displacing visible cells.
func (free *earlySlots) preload(src image.Image, pal [32][3]int, v []probeVariant, cur *probeMap, updates []probeTile, room int) []probeTile {
	type miss struct {
		tile probeTile
		gain int
	}
	var list []miss
	seen := map[probeTile]bool{}
	for _, p := range updates {
		seen[p] = true
	}
	var d probeCosts
	for k := range 360 {
		p, b := d.fit(src, k, pal)
		key := p.canonical()
		if seen[key] {
			continue
		}
		seen[key] = true
		floor := 0
		for j := range 64 {
			floor += d[b+int(p.pixel(j))][j]
		}
		_, gain := d.choose(b, v, [2]byte{}, false, 0, floor)
		if gain > 50000 {
			list = append(list, miss{key, gain})
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].gain > list[j].gain })
	for _, m := range list[:min(len(list), room)] {
		n := len(updates) + 1
		at := free.slot(cur, len(v)/4, n)
		for _, p := range cur {
			if p[1]&8 != 0 && int(p[0])+256 >= at && int(p[0])+256 < at+n {
				return updates
			}
		}
		updates = append(updates, m.tile)
	}
	return updates
}

type mean3 struct {
	sum [3]int
	n   int
}

func (m *mean3) add(c [3]int) {
	m.n++
	for i, x := range c {
		m.sum[i] += x
	}
}
func (m mean3) get(c [3]int) [3]int {
	if m.n > 0 {
		for i, x := range m.sum {
			c[i] = int(gbvp3Snap[(x+m.n/2)/m.n])
		}
	}
	return c
}
func putColor(dst []byte, c [3]int) {
	x := c[0]>>3 | c[1]>>3<<5 | c[2]>>3<<10
	dst[0], dst[1] = byte(x), byte(x>>8)
}

// renderNativeScreen reconstructs the 160x144 RGB555 frame displayed on the CGB,
// including SCX/SCY phase, edge tiles, per-group palette splits, and up to two OBJ sprites.
func renderNativeScreen(cur *probeMap, v []probeVariant, fx []byte, pal [2][32][3]int, splitAt [8]int) [144][160][3]int {
	var out [144][160][3]int
	sx, sy := int(fx[0]&7), int(fx[1])
	for y := range 144 {
		wy := y + sy
		for x := range 160 {
			ux := x + sx
			var p [2]byte
			switch {
			case wy >= 144:
				at := 31 + 2*(18+ux/8)
				if at+1 < len(fx) {
					p = [2]byte{fx[at], fx[at+1]}
				}
			case ux >= 160:
				at := 31 + 2*(wy/8)
				if at+1 < len(fx) {
					p = [2]byte{fx[at], fx[at+1]}
				}
			default:
				p = cur[wy/8*32+ux/8]
			}
			g := int(p[1] & 7)
			z := 0
			if y >= splitAt[g] {
				z = 1
			}
			c := pattern(v, p).pixels[(wy&7)*8+(ux&7)]
			out[y][x] = pal[z][4*g+int(c)]
		}
	}
	for i := range 2 {
		b := fx[11+4*i:]
		if b[0] == 0 {
			continue
		}
		p := pattern(v, [2]byte{b[2], b[3]})
		var objPal [4][3]int
		for j := 1; j < 4; j++ {
			off := 19 + i*6 + (j-1)*2
			word := int(fx[off]) | int(fx[off+1])<<8
			for ch := range 3 {
				x := (word >> (5 * ch)) & 31
				objPal[j][ch] = x<<3 | x>>2
			}
		}
		for k := range 64 {
			px := int(b[1]) - 8 + k%8
			py := int(b[0]) - 16 + k/8
			if px < 0 || py < 0 || px >= 160 || py >= 144 {
				continue
			}
			if idx := p.pixels[k]; idx != 0 {
				out[py][px] = objPal[idx]
			}
		}
	}
	return out
}

func serializeFX(fx []byte, writes []rasterWrite, odd bool) []byte {
	var flags byte
	if odd {
		flags |= 0x80
	}
	if len(writes) > 0 {
		flags |= 0x08
	}
	if fx[11] != 0 {
		flags |= 0x02
	}
	if fx[15] != 0 {
		flags |= 0x04
	}
	if fx[0]|fx[1] != 0 {
		flags |= 0x01
	}
	out := make([]byte, 1, 64)
	out[0] = flags
	if len(writes) > 0 {
		sorted := append([]rasterWrite(nil), writes...)
		sort.Slice(sorted, func(i, j int) bool { return (sorted[i][0] & 120) < (sorted[j][0] & 120) })
		for i, w := range sorted {
			if i+1 < len(sorted) {
				w[0] |= 0x80
			} else {
				w[0] &^= 0x80
			}
			out = append(out, w[:]...)
		}
	}
	if flags&0x02 != 0 {
		out = append(out, fx[11:15]...)
		out = append(out, fx[19:25]...)
	}
	if flags&0x04 != 0 {
		out = append(out, fx[15:19]...)
		out = append(out, fx[25:31]...)
	}
	if flags&0x01 != 0 {
		sx, sy := fx[0]&7, fx[1]&7
		out = append(out, (sy<<4)|sx)
		if sx != 0 {
			out = append(out, fx[31:31+18*2]...)
		}
		if sy != 0 {
			out = append(out, fx[31+18*2:31+38*2]...)
			if sx != 0 {
				out = append(out, fx[31+38*2:31+39*2]...)
			}
		}
	}
	return out
}

// Alternate non-adjacent cells so every decision sees a stable neighbourhood.
// Only the initial pass can change arbitrary tile references. The packed
// pass uses immutable tiles and cells explicitly replaced by the next frame.
type rasterFit struct {
	cells probeMap
	top   [32][3]int
}

func (fit *rasterFit) optimize(src image.Image, v []probeVariant, pixel func([2]byte, int) byte, bottom [32][3]int, splitAt [8]int, phase image.Point, writable *[360]bool) {
	var rows [144][32][3]int
	for y := range rows {
		rows[y] = fit.top
		for g, split := range splitAt {
			if y-phase.Y >= split {
				copy(rows[y][4*g:4*g+4], bottom[4*g:4*g+4])
			}
		}
	}
	for parity := range 2 {
		parallelCells(180, true, func(cell int) {
			k := cell*2 + (parity ^ (cell / 10 & 1))
			if writable != nil && !writable[k] {
				return
			}
			idx := k/20*32 + k%20
			pair := fit.cells[idx]
			curG := int(pair[1] & 7)
			var d probeCosts
			for i := range 64 {
				y := k/20*8 + i/8
				a := rgbAt(src, k%20*8+i%8, y)
				for j, b := range rows[y] {
					dl := lum(a) - lum(b)
					d[j][i] = dist3(a, b) + 3*dl*dl
				}
			}
			seamRows(&d, src, k, &fit.cells, func(y int) *[32][3]int { return &rows[y] }, pixel)
			var scores [8]int
			for i := range 64 {
				c := int(pixel(pair, i))
				for g := range 8 {
					scores[g] += d[4*g+c][i]
				}
			}
			best := scores[curG]
			winner := pair
			// A neighbouring palette may have a closer common fill. Reuse
			// the pattern when legal, otherwise search the immutable set.
			if writable == nil {
				for g, cost := range scores {
					if cost < best {
						best = cost
						winner[1] = pair[1]&^7 | byte(g)
					}
				}
			}
			base := d.bestGroup()
			floor := 0
			for i := range 64 {
				floor += min(d[base][i], d[base+1][i], d[base+2][i], d[base+3][i])
			}
			next, extra := d.improve(base, v, winner, best, floor)
			if floor+extra+64*9 < scores[curG] {
				fit.cells[idx] = next
			}
		})
	}
}

func refineWithSplits(src image.Image, f *nativeFrame, cur *probeMap, v []probeVariant, splitAt [8]int, phase image.Point, lcd bool) {
	fit := rasterFit{*cur, evalPalette(f.palette[0], lcd)}
	fit.optimize(src, v, func(p [2]byte, i int) byte { return pattern(v, p).pixels[i] }, evalPalette(f.palette[1], lcd), splitAt, phase, nil)
	*cur = fit.cells
}

// One or more palettes are split along nativeSplitLines. Two 8x8 OBJ
// overlays use independent three-colour fits; index zero is transparent.
func effects(src, prevSrc image.Image, prevShown *[144][160][3]int, phase image.Point, f *nativeFrame, cur *probeMap, v []probeVariant, maxSplits int, lcd bool) ([]byte, []rasterWrite, [8]int) {
	fx := make([]byte, 31)
	fx[0], fx[1] = byte(phase.X), byte(phase.Y)
	var splitAt [8]int
	for g := range splitAt {
		splitAt[g] = 144
	}
	type rowStat struct {
		n     int
		sum   [3]int64
		sq    [3]int64
		sn    int
		sPrev [3]int64
		sSq   [3]int64
	}
	var rows [144][32]rowStat
	var pixels [360][64][3]int
	for k := range 360 {
		p := cur[k/20*32+k%20]
		pat := pattern(v, p).pixels
		base := 4 * int(p[1]&7)
		for i, x := range pat {
			ty := k/20*8 + i/8
			tx := k%20*8 + i%8
			c := rgbAt(src, tx, ty)
			pixels[k][i] = c
			sy := ty - phase.Y
			sx := tx - phase.X
			if sy < 0 || sy >= 144 || sx < 0 || sx >= 160 {
				continue
			}
			r := &rows[sy][base+int(x)]
			r.n++
			for ch := range 3 {
				v64 := int64(c[ch])
				r.sum[ch] += v64
				r.sq[ch] += v64 * v64
			}
			if prevSrc != nil && prevShown != nil {
				old := rgbAt(prevSrc, sx, sy)
				if abs8(c[0]-old[0])+abs8(c[1]-old[1])+abs8(c[2]-old[2]) <= 6 {
					sh := prevShown[sy][sx]
					r.sn++
					for ch := range 3 {
						s64 := int64(sh[ch])
						r.sPrev[ch] += s64
						r.sSq[ch] += s64 * s64
					}
				}
			}
		}
	}
	var pref [145][32]rowStat
	for y := range 144 {
		for j := range 32 {
			pref[y+1][j] = pref[y][j]
			a, b := &pref[y+1][j], &rows[y][j]
			a.n += b.n
			a.sn += b.sn
			for ch := range 3 {
				a.sum[ch] += b.sum[ch]
				a.sq[ch] += b.sq[ch]
				a.sPrev[ch] += b.sPrev[ch]
				a.sSq[ch] += b.sSq[ch]
			}
		}
	}
	eval0 := evalPalette(f.palette[0], lcd)
	fitRange := func(lo, hi, j int) ([3]int, int64) {
		n := pref[hi][j].n - pref[lo][j].n
		if n == 0 {
			return f.palette[0][j], 0
		}
		sn := pref[hi][j].sn - pref[lo][j].sn
		var rgb [3]int
		for ch := range rgb {
			sum := pref[hi][j].sum[ch] - pref[lo][j].sum[ch]
			prev := pref[hi][j].sPrev[ch] - pref[lo][j].sPrev[ch]
			rgb[ch] = rasterMean(sum, prev, n, sn)
		}
		col := snapChannelColor(rgb[0], rgb[1], rgb[2], lcd)
		dCol := col
		if lcd {
			dCol = cgbDisplayColor(col)
		}
		// Compute gain relative to eval0[j] minus temporal flicker penalty on static pixels.
		old := eval0[j]
		var gain int64
		for ch := range 3 {
			sum := pref[hi][j].sum[ch] - pref[lo][j].sum[ch]
			a, b := int64(old[ch]), int64(dCol[ch])
			gain += (a - b) * ((a+b)*int64(n) - 2*sum)
		}
		if sn > 0 {
			for ch := range 3 {
				sSum := pref[hi][j].sPrev[ch] - pref[lo][j].sPrev[ch]
				a, b := int64(old[ch]), int64(dCol[ch])
				tDiff := int64(sn)*(b*b-a*a) - 2*(b-a)*sSum
				gain -= tDiff / 2
			}
		}
		return col, gain
	}

	var writes []rasterWrite
	f.palette[1] = f.palette[0]
	if maxSplits > 0 {
		type splitCand struct {
			g, y int
			gain int64
			top  [4][3]int
			bot  [4][3]int
		}
		var cands []splitCand
		for _, splitY := range nativeSplitLines {
			for g := range 8 {
				var gGain int64
				var topC, botC [4][3]int
				for j := range 4 {
					var gTop, gBot int64
					topC[j], gTop = fitRange(0, splitY, 4*g+j)
					botC[j], gBot = fitRange(splitY, 144, 4*g+j)
					gGain += gTop + gBot
				}
				if gGain > 0 {
					cands = append(cands, splitCand{g, splitY, gGain, topC, botC})
				}
			}
		}
		sort.SliceStable(cands, func(i, j int) bool { return cands[i].gain > cands[j].gain })
		var usedLine [145]bool
		var usedGroup [8]bool
		for _, sc := range cands {
			if len(writes) >= maxSplits {
				break
			}
			if usedLine[sc.y] || usedGroup[sc.g] {
				continue
			}
			if len(writes) > 0 && prevShown != nil && sc.gain < 9*512 {
				continue
			}
			usedLine[sc.y], usedGroup[sc.g] = true, true
			splitAt[sc.g] = sc.y
			copy(f.palette[0][sc.g*4:sc.g*4+4], sc.top[:])
			copy(f.palette[1][sc.g*4:sc.g*4+4], sc.bot[:])
			var w rasterWrite
			w[0] = byte(sc.y - 16 + sc.g)
			for j := range 4 {
				putColor(w[1+2*j:], sc.bot[j])
			}
			writes = append(writes, w)
		}
		if len(writes) > 0 {
			fx[2] = (writes[0][0] & 7) * 8
			copy(fx[3:11], writes[0][1:])
			refineWithSplits(src, f, cur, v, splitAt, phase, lcd)
		}
	}
	palTop := evalPalette(f.palette[0], lcd)
	palBot := evalPalette(f.palette[1], lcd)
	type cell struct{ k, err int }
	var cells []cell
	var residual [360][64]int
	for k := range 360 {
		p := cur[k/20*32+k%20]
		g := int(p[1] & 7)
		sum := 0
		for i, x := range pattern(v, p).pixels {
			pal := &palTop
			if k/20*8+i/8-phase.Y >= splitAt[g] {
				pal = &palBot
			}
			a := dist3(pixels[k][i], pal[4*g+int(x)])
			residual[k][i] = a
			sum += a
		}
		if sum > 18000 {
			cells = append(cells, cell{k, sum})
		}
	}
	sort.SliceStable(cells, func(i, j int) bool { return cells[i].err > cells[j].err })
	type sprite struct {
		k, gain int
		pair    [2]byte
		colors  [4][3]int
	}
	winners := make([]sprite, min(6, len(cells)))
	parallelCells(len(winners), true, func(index int) {
		c := cells[index]
		best := sprite{k: c.k}
		for j := range v {
			q := &v[j]
			var m [4]mean3
			for i, x := range q.pixels {
				if x != 0 {
					m[x].add(pixels[c.k][i])
				}
			}
			var colors [4][3]int
			for x := 1; x < 4; x++ {
				if m[x].n > 0 {
					colors[x] = snapChannelColor((m[x].sum[0]+m[x].n/2)/m[x].n, (m[x].sum[1]+m[x].n/2)/m[x].n, (m[x].sum[2]+m[x].n/2)/m[x].n, lcd)
				}
			}
			var dCol [4][3]int
			for x := 1; x < 4; x++ {
				dCol[x] = colors[x]
				if lcd {
					dCol[x] = cgbDisplayColor(colors[x])
				}
			}
			gain := 0
			for i, x := range q.pixels {
				if x != 0 {
					gain += residual[c.k][i] - dist3(pixels[c.k][i], dCol[x])
				}
			}
			if gain > best.gain {
				best = sprite{c.k, gain, q.entry, colors}
			}
		}
		winners[index] = best
	})
	sort.SliceStable(winners, func(i, j int) bool { return winners[i].gain > winners[j].gain })
	for i, s := range winners[:min(2, len(winners))] {
		if s.gain == 0 {
			break
		}
		copy(fx[11+4*i:], []byte{byte(s.k/20*8 + 16 - phase.Y), byte(s.k%20*8 + 8 - phase.X), s.pair[0], s.pair[1] | byte(i)})
		for j := range 3 {
			putColor(fx[19+i*6+j*2:], s.colors[j+1])
		}
	}
	if phase != (image.Point{}) {
		var d probeCosts
		for i := range 39 {
			tx, ty := 20, i
			if i >= 18 {
				tx, ty = i-18, 18
			}
			d = probeCosts{}
			for j := range 64 {
				sx := 8*tx + j%8 - phase.X
				sy := 8*ty + j/8 - phase.Y
				if sx < 0 || sx >= 160 || sy < 0 || sy >= 144 {
					continue
				}
				rgb := rgbAt(src, 8*tx+j%8, 8*ty+j/8)
				for g := range 8 {
					pal := &palTop
					if sy >= splitAt[g] {
						pal = &palBot
					}
					for c := range 4 {
						idx := 4*g + c
						col := pal[idx]
						d[idx][j] = nativeError(rgb[0]-col[0], rgb[1]-col[1], rgb[2]-col[2])
					}
				}
			}
			b := d.bestGroup()
			p, _ := d.choose(b, v, [2]byte{}, false, 0, 0)
			fx = append(fx, p[:]...)
		}
	}
	return fx, writes, splitAt
}

// Reduce a 2x area-filtered frame. Along a coherent diagonal lean towards
// the matching pair, bounded to avoid ringing or a hue shift on flat areas.
func edgeReduce(in *image.RGBA, guided bool) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, in.Bounds().Dx()/2, in.Bounds().Dy()/2))
	for y := range out.Rect.Dy() {
		for x := range out.Rect.Dx() {
			a, b, c, d := rgbAt(in, 2*x, 2*y), rgbAt(in, 2*x+1, 2*y), rgbAt(in, 2*x, 2*y+1), rgbAt(in, 2*x+1, 2*y+1)
			w := max(-3, min(3, (abs8(lum(b)-lum(c))-abs8(lum(a)-lum(d)))/24))
			off := out.PixOffset(x, y)
			var center [3]int
			for i := range 3 {
				center[i] = ((16+w)*(a[i]+d[i]) + (16-w)*(b[i]+c[i]) + 32) / 64
			}
			if guided {
				center = guidedReduce(in, 2*x, 2*y, center)
			}
			for i, v := range center {
				out.Pix[off+i] = byte(v)
			}
			out.Pix[off+3] = 255
		}
	}
	return out
}

// Penalize changes only where the unshifted source stayed still. Bound the
// pull from the previous reconstruction so old quantization errors can heal.
func steady(src, old image.Image, prevShown *[144][160][3]int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for y := range 144 {
		for x := range 160 {
			a, b := rgbAt(src, x, y), rgbAt(old, x, y)
			shown := prevShown[y][x]
			dst := img.Pix[img.PixOffset(x, y):]
			stable := abs8(a[0]-b[0])+abs8(a[1]-b[1])+abs8(a[2]-b[2]) <= 8
			for j, val := range a {
				if stable {
					val += min(8, max(-8, (shown[j]-val)/3))
				}
				dst[j] = byte(val)
			}
			dst[3] = 255
		}
	}
	return img
}

// Indexed writes and serial reduction keep equal-cost choices deterministic.
func parallelCells(n int, parallel bool, fn func(int)) {
	workers := min(n, 8, runtime.GOMAXPROCS(0))
	if !parallel || workers < 2 {
		for i := range n {
			fn(i)
		}
		return
	}
	var group safe.Group
	for start := range workers {
		group.Go(func() {
			for i := start; i < n; i += workers {
				fn(i)
			}
		})
	}
	group.Wait()
}

const (
	nativeVBlankTiles = 88
	nativeStreamTiles = 127 - nativeVBlankTiles // bit 7 selects packed tiles
	nativeMaxTiles    = nativeVBlankTiles + nativeStreamTiles
)

// For each possible destination, count the consecutive bank-1 slots
// that may change before the currently displayed map is switched out.
type earlySlots [513]int

func availableSlots(prev *probeMap, fx []byte) earlySlots {
	var busy [512]bool
	mark := func(id, attr byte) {
		if attr&8 != 0 {
			busy[256+int(id)] = true
		}
	}
	for _, p := range prev {
		mark(p[0], p[1])
	}
	for _, i := range []int{13, 17} {
		mark(fx[i], fx[i+1])
	}
	for i := 31; i < len(fx); i += 2 {
		mark(fx[i], fx[i+1])
	}
	var free earlySlots
	for i := 511; i >= 272; i-- {
		if !busy[i] {
			free[i] = min(nativeStreamTiles, free[i+1]+1)
		}
	}
	return free
}

func (free *earlySlots) capacity(loaded int) int {
	best := nativeVBlankTiles
	for i := 272; i <= loaded && i+best < 512; i++ {
		best = max(best, min(512-i, nativeVBlankTiles+free[i]))
	}
	return best
}

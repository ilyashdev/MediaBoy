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

//go:embed native3_ch3.bin
var player3CH3 []byte

// Each pattern occurs with different four-colour palettes. Accumulate the
// actual displayed cost of the six possible index substitutions.
type vqMetric [6]int64

func (m vqMetric) table() (cost [4][4]int64) {
	k := 0
	for i := 0; i < 4; i++ {
		for j := i + 1; j < 4; j++ {
			cost[i][j], cost[j][i] = m[k], m[k]
			k++
		}
	}
	return
}

func trainVQ(ctx context.Context, tiles []probeTile, metrics map[probeTile]vqMetric) []probeTile {
	const fixed = 208
	n := min(272, len(tiles))
	dst := append([]probeTile(nil), tiles[:n]...)
	if len(tiles) <= n {
		return dst
	}
	samples := tiles[fixed:min(len(tiles), 2256)]
	loss := make([]int64, len(samples))
	for pass := 0; pass < 4 && ctx.Err() == nil; pass++ {
		var costs [64][64][4]int64
		var used [64]bool
		for i, p := range samples {
			cost := metrics[p].table()
			var pix [64]byte
			for j := range pix {
				pix[j] = p.pixel(j)
			}
			best, id := int64(1<<62), 0
			for k, q := range dst[fixed:] {
				var score int64
				for j, v := range pix {
					score += cost[v][q.pixel(j)]
					if score >= best {
						break
					}
				}
				if score < best {
					best, id = score, k
				}
			}
			loss[i] = best
			used[id] = true
			for j, v := range pix {
				for c := range 4 {
					costs[id][j][c] += cost[v][c]
				}
			}
		}
		seen := make(map[probeTile]bool, n)
		for _, p := range dst[:fixed] {
			seen[p] = true
		}
		for i := range used {
			if !used[i] {
				continue
			}
			var p probeTile
			for j, row := range costs[i] {
				best := dst[fixed+i].pixel(j)
				for c, v := range row {
					if v < row[best] {
						best = byte(c)
					}
				}
				p.put(j, best)
			}
			key := p.canonical()
			if seen[key] {
				used[i] = false
				continue
			}
			dst[fixed+i], seen[key] = p, true
		}
		// Empty or duplicate centres go to the largest remaining errors.
		for i, ok := range used {
			if ok {
				continue
			}
			best := -1
			for j, p := range samples {
				if (best < 0 || loss[j] > loss[best]) && !seen[p] {
					best = j
				}
			}
			if best >= 0 {
				p := samples[best]
				dst[fixed+i], seen[p] = p, true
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

// Allowed split scanlines (multiples of 8 in [16..136]).
var (
	nativeSplitLines    = [...]int{16, 24, 32, 40, 48, 56, 64, 72, 80, 88, 96, 104, 112, 120, 128, 136}
	nativeSplitLinesCH3 = [...]int{16, 24, 32, 40, 48, 56, 64, 72, 88, 96, 104, 112, 128, 136}
)

func splitLinesFor(ch3 bool) []int {
	if ch3 {
		return nativeSplitLinesCH3[:]
	}
	return nativeSplitLines[:]
}

// initTilePalettes builds 8 subpalettes by clustering local 4-color tile palettes
// on the 8x8 tile grid, optionally seeding from the previous frame's subpalettes.
func initTilePalettes(src image.Image, prev *[32][3]int) [32][3]int {
	var locals [360][4][3]int
	var tilePix [360][64][3]int
	var tileWeight [360]int
	lab := paletteLab()
	parallelCells(360, true, func(k int) {
		var pix [64][3]int
		var lums [64]int
		lo, hi := 1<<30, -1
		c0, c1 := [3]int{}, [3]int{}
		for i := range 64 {
			c := rgbAt(src, k%20*8+i%8, k/20*8+i/8)
			pix[i] = c
			l := lum(c)
			lums[i] = l
			if l < lo {
				lo, c0 = l, c
			}
			if l > hi {
				hi, c1 = l, c
			}
		}
		edgeSum := 0
		for y := range 8 {
			for x := range 8 {
				l := lums[y*8+x]
				if x > 0 {
					edgeSum += abs8(l - lums[y*8+x-1])
				}
				if y > 0 {
					edgeSum += abs8(l - lums[(y-1)*8+x])
				}
			}
		}
		tileWeight[k] = 100 + min(60, (hi-lo)/2) + min(60, edgeSum/16)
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
					gain += int64(tileWeight[k]) * int64(bestTile[k]-cost[p][k])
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
	var rows [144][32][3]int
	for y := range rows {
		rows[y] = pal
	}
	retuneTilesRows(src, &rows, cur, v, cursor, updates)
}

func retuneTilesRows(src image.Image, rowPal *[144][32][3]int, cur *probeMap, v []probeVariant, cursor int, updates []probeTile) {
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
	rowFn := func(y int) *[32][3]int { return &rowPal[min(143, max(0, y))] }
	pixFn := func(p [2]byte, i int) byte { return pattern(v, p).pixels[i] }
	for k := range 360 {
		idx := k/20*32 + k%20
		p := cur[idx]
		id := int(p[0]) + int(p[1]&8)*32
		private := id >= cursor && id < cursor+len(updates) && refs[id] == 1
		var d probeCosts
		for i := range 64 {
			ty := min(143, k/20*8+i/8)
			a := rgbAt(src, k%20*8+i%8, k/20*8+i/8)
			for j, b := range rowPal[ty] {
				delta := lum(a) - lum(b)
				d[j][i] = dist3(a, b) + 3*delta*delta
			}
		}
		seamRows(&d, src, k, cur, rowFn, pixFn)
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
		// The fitter charges luminance separately inside a tile. Apply
		// the same metric across smooth edges, tapering at real contours.
		// Limit the correction so a bad neighbour cannot spread a tint.
		ya := lum(a)
		for id, col := range pal {
			dy := ya - lum(col)
			d[id][i] += (dist3(a, col) + 3*dy*dy) * (1600 - diff) / 3000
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
	refineWrites(src, image.Point{}, f, cur, v, nil, lcd)
}

func refineWrites(src image.Image, phase image.Point, f *nativeFrame, cur *probeMap, v []probeVariant, writes []rasterWrite, lcd bool) {
	bestMap, bestPal := *cur, f.palette
	bestWrites := append([]rasterWrite(nil), writes...)
	best := int64(1 << 62)
	pixFn := func(p [2]byte, i int) byte { return pattern(v, p).pixels[i] }
	for pass := range 3 {
		neighbors := *cur
		rowPal := buildRowPalettesWrites(f.palette[0], writes, phase, lcd)
		rowFn := func(y int) *[32][3]int { return &rowPal[min(143, max(0, y))] }
		var scores [360]int
		parallelCells(360, true, func(k int) {
			idx := k/20*32 + k%20
			pair := cur[idx]
			var d probeCosts
			for i := range 64 {
				ty := min(143, k/20*8+i/8)
				a := rgbAt(src, k%20*8+i%8, k/20*8+i/8)
				for j, b := range rowPal[ty] {
					delta := lum(a) - lum(b)
					d[j][i] = dist3(a, b) + 3*delta*delta
				}
			}
			seamRows(&d, src, k, &neighbors, rowFn, pixFn)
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
		bestWrites = append(bestWrites[:0], writes...)
		if pass < 2 {
			probePaletteWrites(src, phase, f, cur, v, writes, lcd)
		}
	}
	*cur, f.palette = bestMap, bestPal
	copy(writes, bestWrites)
}

// Stage expensive misses a frame early without displacing visible cells.
func (free *earlySlots) preload(src image.Image, pal [32][3]int, v []probeVariant, cur *probeMap, updates []probeTile, room int) []probeTile {
	return free.preloadWith(src, pal, v, cur, updates, room, nativeVBlankTiles)
}

func (free *earlySlots) preloadWith(src image.Image, pal [32][3]int, v []probeVariant, cur *probeMap, updates []probeTile, room, vblank int) []probeTile {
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
		at := free.slotWith(cur, len(v)/4, n, vblank)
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

type nativeFX struct {
	sx, sy   byte
	objCount int
	objs     [10][4]byte
	objPal   [8][4][3]int
	palMask  byte
	edges    [39][2]byte
}

// renderNativeScreen reconstructs the 160x144 RGB555 frame displayed on the CGB,
// including SCX/SCY phase, edge tiles, multi-zone raster writes, and up to 10 OBJ sprites.
func renderNativeScreen(cur *probeMap, v []probeVariant, fx *nativeFX, writes []rasterWrite, palTop [32][3]int) [144][160][3]int {
	var out [144][160][3]int
	sx, sy := int(fx.sx&7), int(fx.sy)
	rowPal := buildRowPalettesWrites(palTop, writes, image.Point{}, false)
	for y := range 144 {
		wy := y + sy
		for x := range 160 {
			ux := x + sx
			var p [2]byte
			switch {
			case wy >= 144:
				p = fx.edges[18+ux/8]
			case ux >= 160:
				p = fx.edges[wy/8]
			default:
				p = cur[wy/8*32+ux/8]
			}
			g := int(p[1] & 7)
			c := pattern(v, p).pixels[(wy&7)*8+(ux&7)]
			out[y][x] = rowPal[y][4*g+int(c)]
		}
	}
	for i := fx.objCount - 1; i >= 0; i-- {
		b := fx.objs[i]
		if b[0] == 0 {
			continue
		}
		p := pattern(v, [2]byte{b[2], b[3]})
		pal := &fx.objPal[b[3]&7]
		for k := range 64 {
			px := int(b[1]) - 8 + k%8
			py := int(b[0]) - 16 + k/8
			if px < 0 || py < 0 || px >= 160 || py >= 144 {
				continue
			}
			if idx := p.pixels[k]; idx != 0 {
				out[py][px] = pal[idx]
			}
		}
	}
	return out
}

func serializeFXV3(fx *nativeFX, writes []rasterWrite, odd bool) []byte {
	var flags byte
	if odd {
		flags |= 0x80
	}
	if len(writes) > 0 {
		flags |= 0x08
	}
	if fx.objCount > 0 {
		flags |= 0x02
	}
	if fx.sx|fx.sy != 0 {
		flags |= 0x01
	}
	out := make([]byte, 1, 96)
	out[0] = flags
	if len(writes) > 0 {
		sorted := append([]rasterWrite(nil), writes...)
		sort.SliceStable(sorted, func(i, j int) bool { return (sorted[i][0] & 120) < (sorted[j][0] & 120) })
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
		out = append(out, byte(fx.objCount), fx.palMask)
		for p := range 8 {
			if fx.palMask&(1<<p) != 0 {
				var buf [6]byte
				for c := 1; c < 4; c++ {
					putColor(buf[(c-1)*2:], fx.objPal[p][c])
				}
				out = append(out, buf[:]...)
			}
		}
		for i := range fx.objCount {
			out = append(out, fx.objs[i][:]...)
		}
	}
	if flags&0x01 != 0 {
		sx, sy := fx.sx&7, fx.sy&7
		out = append(out, (sy<<4)|sx)
		if sx != 0 {
			for i := range 18 {
				out = append(out, fx.edges[i][:]...)
			}
		}
		if sy != 0 {
			for i := 18; i < 38; i++ {
				out = append(out, fx.edges[i][:]...)
			}
			if sx != 0 {
				out = append(out, fx.edges[38][:]...)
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

func (fit *rasterFit) optimizeWrites(src image.Image, v []probeVariant, pixel func([2]byte, int) byte, writes []rasterWrite, phase image.Point, writable *[360]bool, lcd bool) {
	rows := buildRowPalettesWrites(fit.top, writes, phase, lcd)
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
				y := min(143, k/20*8+i/8)
				a := rgbAt(src, k%20*8+i%8, k/20*8+i/8)
				for j, b := range rows[y] {
					dl := lum(a) - lum(b)
					d[j][i] = dist3(a, b) + 3*dl*dl
				}
			}
			seamRows(&d, src, k, &fit.cells, func(y int) *[32][3]int { return &rows[min(143, max(0, y))] }, pixel)
			var scores [8]int
			for i := range 64 {
				c := int(pixel(pair, i))
				for g := range 8 {
					scores[g] += d[4*g+c][i]
				}
			}
			best := scores[curG]
			winner := pair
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

func refineWithWrites(src image.Image, f *nativeFrame, cur *probeMap, v []probeVariant, writes []rasterWrite, phase image.Point, lcd bool) {
	fit := rasterFit{*cur, f.palette[0]}
	fit.optimizeWrites(src, v, func(p [2]byte, i int) byte { return pattern(v, p).pixels[i] }, writes, phase, nil, lcd)
	*cur = fit.cells
}

func buildRowPalettesWrites(top [32][3]int, writes []rasterWrite, phase image.Point, lcd bool) [144][32][3]int {
	var rows [144][32][3]int
	evalTop := evalPalette(top, lcd)
	for y := range rows {
		rows[y] = evalTop
	}
	if len(writes) == 0 {
		return rows
	}
	sorted := append([]rasterWrite(nil), writes...)
	sort.SliceStable(sorted, func(i, j int) bool { return (sorted[i][0] & 120) < (sorted[j][0] & 120) })
	for _, w := range sorted {
		g := int(w[0] & 7)
		splitY := 16 + int(w[0]&120)
		var bot [4][3]int
		for j := range 4 {
			c := from555(uint16(w[1+2*j]) | uint16(w[2+2*j])<<8)
			if lcd {
				c = cgbDisplayColor(c)
			}
			bot[j] = c
		}
		for y := range rows {
			if y-phase.Y >= splitY {
				copy(rows[y][4*g:4*g+4], bot[:])
			}
		}
	}
	return rows
}

func (d *probeCosts) fitRows(src image.Image, k int, rowPal *[144][32][3]int, phase image.Point, dither bool) (probeTile, int) {
	var pix [64][3]int
	for i := range 64 {
		tx, ty := k%20*8+i%8, k/20*8+i/8
		rgb := rgbAt(src, tx, ty)
		pix[i] = rgb
		pal := &rowPal[min(143, max(0, ty))]
		for j, c := range pal {
			d[j][i] = nativeError(rgb[0]-c[0], rgb[1]-c[1], rgb[2]-c[2])
		}
	}
	mask, base := d.bestMask()
	if !dither {
		return mask, base
	}
	b := src.Bounds()
	for i := range 64 {
		tx, ty := k%20*8+i%8, k/20*8+i/8
		l0 := lum(pix[i])
		lo, hi := l0, l0
		for _, off := range [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
			nx, ny := tx+off[0], ty+off[1]
			if nx >= b.Min.X && nx < b.Max.X && ny >= b.Min.Y && ny < b.Max.Y {
				l := lum(rgbAt(src, nx, ny))
				lo, hi = min(lo, l), max(hi, l)
			}
		}
		if hi-lo > 20 {
			continue
		}
		idx1 := int(mask.pixel(i))
		if d[base+idx1][i] <= 200 {
			continue
		}
		idx2, best2 := -1, 1<<30
		for j := range 4 {
			if j != idx1 && d[base+j][i] < best2 {
				idx2, best2 = j, d[base+j][i]
			}
		}
		if idx2 < 0 {
			continue
		}
		pal := &rowPal[min(143, max(0, ty))]
		c1, c2 := pal[base+idx1], pal[base+idx2]
		if dist3(c1, c2) <= 900 {
			continue
		}
		var dot, norm2 int
		for ch := range 3 {
			dc := c2[ch] - c1[ch]
			dot += (pix[i][ch] - c1[ch]) * dc
			norm2 += dc * dc
		}
		if norm2 == 0 {
			continue
		}
		if dot*100 < 30*norm2 || dot*100 > 70*norm2 {
			continue
		}
		mid := [3]int{(c1[0] + c2[0]) / 2, (c1[1] + c2[1]) / 2, (c1[2] + c2[2]) / 2}
		if dist3(pix[i], mid)*4 >= dist3(pix[i], c1)*3 {
			continue
		}
		chosen := idx1
		if ((tx+phase.X)^(ty+phase.Y))&1 != 0 {
			chosen = idx2
		}
		if chosen != idx1 {
			row, bit := (i/8)*2, 7-i%8
			mask[row] = (mask[row] &^ (1 << bit)) | ((byte(chosen) & 1) << bit)
			mask[row+1] = (mask[row+1] &^ (1 << bit)) | ((byte(chosen) >> 1) << bit)
		}
	}
	return mask, base
}

// planFrameSplits reserves up to maxSplits mid-frame palette writes before
// tile matching, allowing up to 2 swaps per group and multi-seed repurposing
// of top-only groups for distinct lower-screen regions.
func planFrameSplits(src image.Image, phase image.Point, f *nativeFrame, maxSplits int, lcd, ch3 bool) []rasterWrite {
	if maxSplits <= 0 {
		return nil
	}
	eval0 := evalPalette(f.palette[0], lcd)
	var tileGroup [360]int
	var tileErr [360]int
	var tileBotMinY [360]int
	var tilePix [360][64][3]int
	var tileIndices [360][64]byte

	parallelCells(360, true, func(k int) {
		var d probeCosts
		for i := range 64 {
			c := rgbAt(src, k%20*8+i%8, k/20*8+i/8)
			tilePix[k][i] = c
			for j, col := range eval0 {
				d[j][i] = nativeError(c[0]-col[0], c[1]-col[1], c[2]-col[2])
			}
		}
		mask, base := d.bestMask()
		tileGroup[k] = base / 4
		sum := 0
		for i := range 64 {
			idx := mask.pixel(i)
			tileIndices[k][i] = idx
			sum += d[base+int(idx)][i]
		}
		tileErr[k] = sum
		tileBotMinY[k] = k/20*8 - phase.Y
	})

	type seedEntry struct {
		pal  [4][3]int
		gain int64
	}
	type splitCand struct {
		g, y int
		gain int64
		top  [4][3]int
		bot  [4][3]int
	}
	var cands []splitCand
	for _, splitY := range splitLinesFor(ch3) {
		// Build up to 3 distinct local 4-color palettes for lower-region tiles.
		var seeds []seedEntry
		covered := make([]bool, 360)
		for range 3 {
			bestK, bestE := -1, 20000
			for k := range 360 {
				if !covered[k] && tileBotMinY[k] >= splitY && tileErr[k] > bestE {
					bestE = tileErr[k]
					bestK = k
				}
			}
			if bestK < 0 {
				break
			}
			pix := tilePix[bestK]
			lo, hi := 1<<30, -1
			c0, c1 := pix[0], pix[0]
			for i := range 64 {
				l := lum(pix[i])
				if l < lo {
					lo, c0 = l, pix[i]
				}
				if l > hi {
					hi, c1 = l, pix[i]
				}
			}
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
			var seedPal, seedEval [4][3]int
			for j := range 4 {
				seedPal[j] = snapChannelColor(pal[j][0], pal[j][1], pal[j][2], lcd)
				seedEval[j] = seedPal[j]
				if lcd {
					seedEval[j] = cgbDisplayColor(seedPal[j])
				}
			}
			var sums [4][3]int
			var cnt [4]int
			for k := range 360 {
				if covered[k] || tileBotMinY[k] < splitY {
					continue
				}
				gs := 0
				var bestIdx [64]byte
				for i := range 64 {
					c := tilePix[k][i]
					bi, bd := 0, 1<<30
					for j := range 4 {
						if d := dist3(c, seedEval[j]); d < bd {
							bi, bd = j, d
						}
					}
					bestIdx[i] = byte(bi)
					gs += bd
				}
				if gs < tileErr[k] {
					for i := range 64 {
						j := bestIdx[i]
						cnt[j]++
						for ch := range 3 {
							sums[j][ch] += tilePix[k][i][ch]
						}
					}
				}
			}
			for j := range 4 {
				if cnt[j] > 0 {
					seedPal[j] = snapChannelColor((sums[j][0]+cnt[j]/2)/cnt[j], (sums[j][1]+cnt[j]/2)/cnt[j], (sums[j][2]+cnt[j]/2)/cnt[j], lcd)
					seedEval[j] = seedPal[j]
					if lcd {
						seedEval[j] = cgbDisplayColor(seedPal[j])
					}
				}
			}
			var sGain int64
			for k := range 360 {
				if covered[k] || tileBotMinY[k] < splitY {
					continue
				}
				gs := 0
				for i := range 64 {
					c := tilePix[k][i]
					bd := 1 << 30
					for j := range 4 {
						bd = min(bd, dist3(c, seedEval[j]))
					}
					gs += bd
				}
				if gs < tileErr[k] {
					sGain += int64(tileErr[k] - gs)
					covered[k] = true
				}
			}
			if sGain > 9*512 {
				seeds = append(seeds, seedEntry{seedPal, sGain})
			}
		}

		var freeGroups []int
		for g := range 8 {
			var topCnt, botCnt int
			var topSum, botSum [4][3]int64
			var topN, botN [4]int
			for k := range 360 {
				if tileGroup[k] != g {
					continue
				}
				for i := range 64 {
					sy := k/20*8 + i/8 - phase.Y
					if sy < 0 || sy >= 144 {
						continue
					}
					idx := tileIndices[k][i]
					c := tilePix[k][i]
					if sy < splitY {
						topCnt++
						topN[idx]++
						for ch := range 3 {
							topSum[idx][ch] += int64(c[ch])
						}
					} else {
						botCnt++
						botN[idx]++
						for ch := range 3 {
							botSum[idx][ch] += int64(c[ch])
						}
					}
				}
			}
			if botCnt < 64 && topCnt >= 64 {
				freeGroups = append(freeGroups, g)
				continue
			}
			if topCnt < 64 || botCnt < 64 {
				continue
			}
			var topC, botC [4][3]int
			var gGain int64
			for j := range 4 {
				old := eval0[4*g+j]
				topC[j] = f.palette[0][4*g+j]
				if topN[j] > 0 {
					n := int64(topN[j])
					col := snapChannelColor(int((topSum[j][0]+n/2)/n), int((topSum[j][1]+n/2)/n), int((topSum[j][2]+n/2)/n), lcd)
					topC[j] = col
					dCol := col
					if lcd {
						dCol = cgbDisplayColor(col)
					}
					for ch := range 3 {
						a, b := int64(old[ch]), int64(dCol[ch])
						gGain += (a - b) * ((a+b)*n - 2*topSum[j][ch])
					}
				}
				botC[j] = f.palette[0][4*g+j]
				if botN[j] > 0 {
					n := int64(botN[j])
					col := snapChannelColor(int((botSum[j][0]+n/2)/n), int((botSum[j][1]+n/2)/n), int((botSum[j][2]+n/2)/n), lcd)
					botC[j] = col
					dCol := col
					if lcd {
						dCol = cgbDisplayColor(col)
					}
					for ch := range 3 {
						a, b := int64(old[ch]), int64(dCol[ch])
						gGain += (a - b) * ((a+b)*n - 2*botSum[j][ch])
					}
				}
			}
			if gGain > 9*512 {
				cands = append(cands, splitCand{g, splitY, gGain, topC, botC})
			}
		}
		for idx, g := range freeGroups {
			if idx >= len(seeds) {
				break
			}
			var topC [4][3]int
			for j := range 4 {
				topC[j] = f.palette[0][4*g+j]
			}
			cands = append(cands, splitCand{g, splitY, seeds[idx].gain, topC, seeds[idx].pal})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].gain > cands[j].gain })
	var usedLine [145]bool
	var groupLines [8][]int
	var writes []rasterWrite
	for _, sc := range cands {
		if len(writes) >= maxSplits || len(writes) >= 12 {
			break
		}
		if usedLine[sc.y] || len(groupLines[sc.g]) >= 2 {
			continue
		}
		tooClose := false
		for _, prevY := range groupLines[sc.g] {
			if abs8(sc.y-prevY) < 24 {
				tooClose = true
				break
			}
		}
		if tooClose {
			continue
		}
		usedLine[sc.y] = true
		groupLines[sc.g] = append(groupLines[sc.g], sc.y)
		if len(groupLines[sc.g]) == 1 {
			copy(f.palette[0][sc.g*4:sc.g*4+4], sc.top[:])
		}
		var w rasterWrite
		w[0] = byte(sc.y - 16 + sc.g)
		for j := range 4 {
			putColor(w[1+2*j:], sc.bot[j])
		}
		writes = append(writes, w)
	}
	sort.SliceStable(writes, func(i, j int) bool { return (writes[i][0] & 120) < (writes[j][0] & 120) })
	return writes
}

// Up to 12 raster writes (max 2 per group) split palettes down the screen.
// Up to 10 pixel-accurate 8x8 OBJ overlays use 8 OBJ palettes; index 0 is transparent.
func effects(src, prevSrc image.Image, prevShown *[144][160][3]int, phase image.Point, f *nativeFrame, cur *probeMap, v []probeVariant, preWrites []rasterWrite, maxSplits int, lcd, ch3 bool, cursor int, detail []probeTile) (nativeFX, []rasterWrite) {
	fx := nativeFX{
		sx: byte(phase.X),
		sy: byte(phase.Y),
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

	fitRangeAgainst := func(lo, hi, j int, old [3]int) ([3]int, int64) {
		n := pref[hi][j].n - pref[lo][j].n
		if n == 0 {
			return old, 0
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
		dOld := old
		if lcd {
			dOld = cgbDisplayColor(old)
		}
		var gain int64
		for ch := range 3 {
			sum := pref[hi][j].sum[ch] - pref[lo][j].sum[ch]
			a, b := int64(dOld[ch]), int64(dCol[ch])
			gain += (a - b) * ((a+b)*int64(n) - 2*sum)
		}
		if sn > 0 {
			for ch := range 3 {
				sSum := pref[hi][j].sPrev[ch] - pref[lo][j].sPrev[ch]
				a, b := int64(dOld[ch]), int64(dCol[ch])
				tDiff := int64(sn)*(b*b-a*a) - 2*(b-a)*sSum
				gain -= tDiff / 2
			}
		}
		return col, gain
	}

	var writes []rasterWrite
	f.palette[1] = f.palette[0]
	if maxSplits > 0 {
		var usedLine [145]bool
		var groupLines [8][]int
		sortedPre := append([]rasterWrite(nil), preWrites...)
		sort.SliceStable(sortedPre, func(i, j int) bool { return (sortedPre[i][0] & 120) < (sortedPre[j][0] & 120) })
		for idx, w := range sortedPre {
			g := int(w[0] & 7)
			y := 16 + int(w[0]&120)
			if y >= 144 || usedLine[y] || len(groupLines[g]) >= 2 || len(writes) >= maxSplits || len(writes) >= 12 {
				continue
			}
			yHi := 144
			for _, w2 := range sortedPre[idx+1:] {
				if int(w2[0]&7) == g {
					yHi = 16 + int(w2[0]&120)
					break
				}
			}
			usedLine[y] = true
			if len(groupLines[g]) == 0 {
				for j := range 4 {
					topC, _ := fitRangeAgainst(0, y, 4*g+j, f.palette[0][4*g+j])
					f.palette[0][4*g+j] = topC
				}
			}
			groupLines[g] = append(groupLines[g], y)
			var nw rasterWrite
			nw[0] = byte(y - 16 + g)
			for j := range 4 {
				preC := from555(uint16(w[1+2*j]) | uint16(w[2+2*j])<<8)
				botC, _ := fitRangeAgainst(y, yHi, 4*g+j, preC)
				putColor(nw[1+2*j:], botC)
			}
			writes = append(writes, nw)
		}

		type splitCand struct {
			g, y int
			gain int64
			top  [4][3]int
			bot  [4][3]int
		}
		var cands []splitCand
		for _, splitY := range splitLinesFor(ch3) {
			if usedLine[splitY] {
				continue
			}
			for g := range 8 {
				if len(groupLines[g]) >= 2 {
					continue
				}
				tooClose := false
				prevY, nextY := 0, 144
				for _, gy := range groupLines[g] {
					if abs8(splitY-gy) < 24 {
						tooClose = true
						break
					}
					if gy < splitY {
						prevY = max(prevY, gy)
					} else {
						nextY = min(nextY, gy)
					}
				}
				if tooClose {
					continue
				}
				basePal := [4][3]int(f.palette[0][4*g : 4*g+4])
				if prevY > 0 {
					for _, w := range writes {
						if int(w[0]&7) == g && 16+int(w[0]&120) == prevY {
							for j := range 4 {
								basePal[j] = from555(uint16(w[1+2*j]) | uint16(w[2+2*j])<<8)
							}
							break
						}
					}
				}
				var gGain int64
				var topC, botC [4][3]int
				for j := range 4 {
					var gTop, gBot int64
					topC[j], gTop = fitRangeAgainst(prevY, splitY, 4*g+j, basePal[j])
					botC[j], gBot = fitRangeAgainst(splitY, nextY, 4*g+j, basePal[j])
					gGain += gTop + gBot
				}
				if gGain > 0 {
					cands = append(cands, splitCand{g, splitY, gGain, topC, botC})
				}
			}
		}
		sort.SliceStable(cands, func(i, j int) bool { return cands[i].gain > cands[j].gain })
		for _, sc := range cands {
			if len(writes) >= maxSplits || len(writes) >= 12 {
				break
			}
			if usedLine[sc.y] || len(groupLines[sc.g]) >= 2 {
				continue
			}
			tooClose := false
			for _, gy := range groupLines[sc.g] {
				if abs8(sc.y-gy) < 24 {
					tooClose = true
					break
				}
			}
			if tooClose {
				continue
			}
			if len(groupLines[sc.g]) == 1 {
				gy := groupLines[sc.g][0]
				prevY, nextY := 0, 144
				if gy < sc.y {
					prevY = gy
				} else {
					nextY = gy
				}
				basePal := [4][3]int(f.palette[0][4*sc.g : 4*sc.g+4])
				prevIdx := -1
				if prevY > 0 {
					for idx, w := range writes {
						if int(w[0]&7) == sc.g && 16+int(w[0]&120) == prevY {
							prevIdx = idx
							for j := range 4 {
								basePal[j] = from555(uint16(w[1+2*j]) | uint16(w[2+2*j])<<8)
							}
							break
						}
					}
				}
				var gGain int64
				var topC, botC [4][3]int
				for j := range 4 {
					var gTop, gBot int64
					topC[j], gTop = fitRangeAgainst(prevY, sc.y, 4*sc.g+j, basePal[j])
					botC[j], gBot = fitRangeAgainst(sc.y, nextY, 4*sc.g+j, basePal[j])
					gGain += gTop + gBot
				}
				if gGain <= 0 || (len(writes) > 0 && prevShown != nil && gGain < 9*512) {
					continue
				}
				sc.gain, sc.top, sc.bot = gGain, topC, botC
				if prevY == 0 {
					copy(f.palette[0][sc.g*4:sc.g*4+4], sc.top[:])
				} else if prevIdx >= 0 {
					for j := range 4 {
						putColor(writes[prevIdx][1+2*j:], sc.top[j])
					}
				}
			} else {
				if len(writes) > 0 && prevShown != nil && sc.gain < 9*512 {
					continue
				}
				copy(f.palette[0][sc.g*4:sc.g*4+4], sc.top[:])
			}
			usedLine[sc.y] = true
			groupLines[sc.g] = append(groupLines[sc.g], sc.y)
			var w rasterWrite
			w[0] = byte(sc.y - 16 + sc.g)
			for j := range 4 {
				putColor(w[1+2*j:], sc.bot[j])
			}
			writes = append(writes, w)
		}
		sort.SliceStable(writes, func(i, j int) bool { return (writes[i][0] & 120) < (writes[j][0] & 120) })
		if len(writes) > 0 {
			refineWithWrites(src, f, cur, v, writes, phase, lcd)
			// Raster refitting changes both colours and references. Reclaim
			// abandoned uploads before the border and sprites borrow them.
			if len(detail) > 0 {
				tileRows := buildRowPalettesWrites(f.palette[0], writes, phase, lcd)
				retuneTilesRows(src, &tileRows, cur, v, cursor, detail)
			}
		}
	}
	rowPal := buildRowPalettesWrites(f.palette[0], writes, image.Point{}, lcd)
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
				for idx, col := range rowPal[sy] {
					d[idx][j] = nativeError(rgb[0]-col[0], rgb[1]-col[1], rgb[2]-col[2])
				}
			}
			b := d.bestGroup()
			p, _ := d.choose(b, v, [2]byte{}, false, 0, 0)
			fx.edges[i] = p
		}
	}
	var resPix [144][160]int
	b := src.Bounds()
	for y := range 144 {
		sy := y + phase.Y
		for x := range 160 {
			sx := x + phase.X
			var p [2]byte
			switch {
			case sy >= 144:
				p = fx.edges[18+sx/8]
			case sx >= 160:
				p = fx.edges[sy/8]
			default:
				p = cur[sy/8*32+sx/8]
			}
			g := int(p[1] & 7)
			c := pattern(v, p).pixels[(sy&7)*8+(sx&7)]
			tx, ty := min(b.Max.X-1, max(b.Min.X, sx)), min(b.Max.Y-1, max(b.Min.Y, sy))
			a := rgbAt(src, tx, ty)
			col := rowPal[y][4*g+int(c)]
			dRG := (a[0] - a[1]) - (col[0] - col[1])
			dBG := (a[2] - a[1]) - (col[2] - col[1])
			resPix[y][x] = dist3(a, col) + (dRG*dRG+dBG*dBG)/8
		}
	}
	var sumPref [145][161]int
	for y := range 144 {
		rowSum := 0
		for x := range 160 {
			rowSum += resPix[y][x]
			sumPref[y+1][x+1] = sumPref[y][x+1] + rowSum
		}
	}
	type winCell struct{ px, py, err int }
	var wins []winCell
	for py := 0; py <= 136; py += 2 {
		for px := 0; px <= 152; px += 2 {
			e := sumPref[py+8][px+8] - sumPref[py][px+8] - sumPref[py+8][px] + sumPref[py][px]
			if e > 18000 {
				wins = append(wins, winCell{px, py, e})
			}
		}
	}
	sort.SliceStable(wins, func(i, j int) bool { return wins[i].err > wins[j].err })
	var picked []winCell
	for _, w := range wins {
		overlap := false
		for _, p := range picked {
			if abs8(w.px-p.px) < 8 && abs8(w.py-p.py) < 8 {
				overlap = true
				break
			}
		}
		if !overlap {
			picked = append(picked, w)
			if len(picked) == 16 {
				break
			}
		}
	}
	type sprite struct {
		px, py, gain int
		pair         [2]byte
		colors       [4][3]int
	}
	winners := make([]sprite, len(picked))
	parallelCells(len(winners), true, func(index int) {
		wc := picked[index]
		best := sprite{px: wc.px, py: wc.py}
		var winPix [64][3]int
		var winRes [64]int
		for i := range 64 {
			x, y := wc.px+i%8, wc.py+i/8
			tx := min(b.Max.X-1, max(b.Min.X, x+phase.X))
			ty := min(b.Max.Y-1, max(b.Min.Y, y+phase.Y))
			winPix[i] = rgbAt(src, tx, ty)
			winRes[i] = resPix[y][x]
		}
		for j := range v {
			q := &v[j]
			var m [4]mean3
			for i, x := range q.pixels {
				if x != 0 {
					m[x].add(winPix[i])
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
					gain += winRes[i] - dist3(winPix[i], dCol[x])
				}
			}
			if gain > best.gain {
				best = sprite{wc.px, wc.py, gain, q.entry, colors}
			}
		}
		winners[index] = best
	})
	sort.SliceStable(winners, func(i, j int) bool { return winners[i].gain > winners[j].gain })
	var placedBoxes []sprite
	for _, s := range winners {
		if s.gain <= 0 || fx.objCount >= 10 {
			break
		}
		overlap := false
		for _, p := range placedBoxes {
			if abs8(s.px-p.px) < 8 && abs8(s.py-p.py) < 8 {
				overlap = true
				break
			}
		}
		if overlap {
			continue
		}
		if fx.objCount < 8 {
			p := fx.objCount
			fx.palMask |= 1 << p
			fx.objPal[p] = s.colors
			fx.objs[p] = [4]byte{byte(s.py + 16), byte(s.px + 8), s.pair[0], (s.pair[1] &^ 7) | byte(p)}
			fx.objCount++
			placedBoxes = append(placedBoxes, s)
			continue
		}
		// Sprites 8 and 9 share the best matching palette from 0..7.
		var winPix [64][3]int
		var winRes [64]int
		for i := range 64 {
			x, y := s.px+i%8, s.py+i/8
			tx := min(b.Max.X-1, max(b.Min.X, x+phase.X))
			ty := min(b.Max.Y-1, max(b.Min.Y, y+phase.Y))
			winPix[i] = rgbAt(src, tx, ty)
			winRes[i] = resPix[y][x]
		}
		bestGain, bestPal, bestPair := 0, 0, s.pair
		for p := range 8 {
			if fx.palMask&(1<<p) == 0 {
				continue
			}
			var dCol [4][3]int
			for x := 1; x < 4; x++ {
				dCol[x] = fx.objPal[p][x]
				if lcd {
					dCol[x] = cgbDisplayColor(dCol[x])
				}
			}
			for j := range v {
				q := &v[j]
				gain := 0
				for i, x := range q.pixels {
					if x != 0 {
						gain += winRes[i] - dist3(winPix[i], dCol[x])
					}
				}
				if gain > bestGain {
					bestGain, bestPal, bestPair = gain, p, q.entry
				}
			}
		}
		if bestGain > 0 {
			idx := fx.objCount
			fx.objs[idx] = [4]byte{byte(s.py + 16), byte(s.px + 8), bestPair[0], (bestPair[1] &^ 7) | byte(bestPal)}
			fx.objCount++
			placedBoxes = append(placedBoxes, s)
		}
	}
	return fx, writes
}

// Reduce a 2x area-filtered frame. Along a coherent diagonal lean towards
// the matching pair, bounded to avoid ringing or a hue shift on flat areas.
func edgeReduce(in *image.RGBA, guided bool) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, in.Bounds().Dx()/2, in.Bounds().Dy()/2))
	for y := range out.Rect.Dy() {
		for x := range out.Rect.Dx() {
			a, b, c, d := rgbAt(in, 2*x, 2*y), rgbAt(in, 2*x+1, 2*y), rgbAt(in, 2*x, 2*y+1), rgbAt(in, 2*x+1, 2*y+1)
			la, lb, lc, ld := lum(a), lum(b), lum(c), lum(d)
			w := max(-5, min(5, (abs8(lb-lc)-abs8(la-ld))/18))
			off := out.PixOffset(x, y)
			var center [3]int
			for i := range 3 {
				center[i] = ((16+w)*(a[i]+d[i]) + (16-w)*(b[i]+c[i]) + 32) / 64
			}
			pts := [4][3]int{a, b, c, d}
			lums := [4]int{la, lb, lc, ld}
			minL, secondMinL, maxL, secondMaxL := 256, 256, -1, -1
			var pMin, pMax [3]int
			for i, l := range lums {
				if l < minL {
					secondMinL = minL
					minL, pMin = l, pts[i]
				} else if l < secondMinL {
					secondMinL = l
				}
				if l > maxL {
					secondMaxL = maxL
					maxL, pMax = l, pts[i]
				} else if l > secondMaxL {
					secondMaxL = l
				}
			}
			span := maxL - minL
			if span >= 48 {
				if secondMinL-minL >= 36 && minL < 110 {
					for i := range 3 {
						center[i] = (center[i]*13 + pMin[i]*7 + 10) / 20
					}
				} else if maxL-secondMaxL >= 48 && maxL > 180 {
					for i := range 3 {
						center[i] = (center[i]*3 + pMax[i] + 2) / 4
					}
				}
			} else if guided && span < 32 {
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

// Follow moving details only where source pixels confirm the block match.
func steady(src, old image.Image, prevShown *[144][160][3]int, hold *[360]byte) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 160, 144))
	var offsets [360]image.Point
	for k := range offsets {
		offsets[k] = localMotion(src, old, k%20*8, k/20*8)
	}
	for y := range 144 {
		for x := range 160 {
			offset := offsets[y/8*20+x/8]
			a, b := rgbAt(src, x, y), rgbAt(old, x+offset.X, y+offset.Y)
			shown := prevShown[y+offset.Y][x+offset.X]
			dst := img.Pix[img.PixOffset(x, y):]
			stable := abs8(a[0]-b[0])+abs8(a[1]-b[1])+abs8(a[2]-b[2]) <= 5
			run := int(hold[y/8*20+x/8])
			for j, val := range a {
				if stable {
					limit := 4 + run
					val += min(limit, max(-limit, (shown[j]-val)*(4+run)/16))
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
	nativeVBlankTiles    = 35
	nativeVBlankTilesCH3 = 72
	nativeStreamTiles    = 55
	nativeMaxTiles       = nativeVBlankTiles + nativeStreamTiles
	nativeMaxTilesCH3    = nativeVBlankTilesCH3 + nativeStreamTiles
)

// For each possible destination, count the consecutive bank-1 slots
// that may change before the currently displayed map is switched out.
type earlySlots [513]int

func availableSlots(prev *probeMap, fx *nativeFX) earlySlots {
	var busy [512]bool
	mark := func(id, attr byte) {
		if attr&8 != 0 {
			busy[256+int(id)] = true
		}
	}
	for _, p := range prev {
		mark(p[0], p[1])
	}
	if fx != nil {
		for i := range fx.objCount {
			mark(fx.objs[i][2], fx.objs[i][3])
		}
		if fx.sx|fx.sy != 0 {
			for _, e := range fx.edges {
				mark(e[0], e[1])
			}
		}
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
	return free.capacityWith(loaded, nativeVBlankTiles)
}

func (free *earlySlots) capacityWith(loaded, vblank int) int {
	best := vblank
	for i := 272; i <= loaded && i+best < 512; i++ {
		best = max(best, min(512-i, vblank+free[i]))
	}
	return best
}

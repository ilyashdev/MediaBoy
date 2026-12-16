package video

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"image"
	"math"
	"math/bits"
	"sort"
)

//go:embed dmg.bin
var dmgPlayer []byte

// Keep the dither anchored to screen coordinates. Four physical shades
// otherwise collapse a broad range of nearby midtones to the same value.
func dmgTiles(src image.Image) [360]probeTile {
	var tone dmgToneState
	lut, cut := tone.next(src)
	return dmgQuantizeFrame(src, nil, nil, lut, cut)
}

type dmgToneState struct {
	bins   [16]int
	lo, hi int
	shift  [3]int
	init   bool
}

func (ts *dmgToneState) next(src image.Image) ([256]byte, bool) {
	var luma [144][160]int
	minY, maxY := 144, -1
	for y := range 144 {
		rowMax := 0
		for x := range 160 {
			l := lum(rgbAt(src, x, y))
			luma[y][x] = l
			if l > rowMax {
				rowMax = l
			}
		}
		if rowMax > 0 {
			if y < minY {
				minY = y
			}
			maxY = y
		}
	}
	if maxY < minY {
		minY, maxY = 0, 143
	}
	var hist [256]int
	var bins [16]int
	n := 0
	for y := minY; y <= maxY; y++ {
		for x := range 160 {
			l := luma[y][x]
			hist[l]++
			bins[l/16]++
			n++
		}
	}
	pct := func(target int) int {
		for v, k := range hist {
			target -= k
			if target <= 0 {
				return v
			}
		}
		return 255
	}
	p2, p98 := pct((n*2+99)/100), pct((n*98+99)/100)
	hiPct := (bins[14] + bins[15]) * 100 / max(1, n)
	loPct := (bins[0] + bins[1]) * 100 / max(1, n)
	targetLo, targetHi := 0, 255
	if span := p98 - p2; span >= 20 && span < 220 {
		// Limit contrast gain to 1.6x so dark/flat scenes don't blow up noise.
		minSpan := int(math.Round(239.0 / 1.6))
		if span < minSpan {
			mid := (p2 + p98) / 2
			targetLo = max(0, mid-minSpan/2)
			targetHi = min(255, targetLo+minSpan)
			targetLo = max(0, targetHi-minSpan)
		} else {
			targetLo, targetHi = p2, p98
		}
	}
	if hiPct > 25 && hiPct >= loPct {
		targetHi = 255
		targetLo = min(targetLo, p2/2)
	} else if loPct > 25 && loPct > hiPct {
		targetLo = 0
		targetHi = max(targetHi, 255-(255-p98)/2)
	}
	change := 0
	for i, k := range bins {
		change += abs8(k - ts.bins[i])
	}
	sceneCut := !ts.init || change > n
	ts.bins = bins
	if sceneCut {
		ts.lo, ts.hi, ts.init = targetLo, targetHi, true
	} else {
		ts.lo += max(-6, min(6, targetLo-ts.lo))
		ts.hi += max(-6, min(6, targetHi-ts.hi))
	}
	var lut [256]byte
	if ts.lo == 0 && ts.hi == 255 || ts.hi <= ts.lo {
		for i := range lut {
			lut[i] = byte(i)
		}
	} else {
		lut[255] = 255
		for i := 1; i < 255; i++ {
			v := 8 + (i-ts.lo)*239/(ts.hi-ts.lo)
			lut[i] = byte(max(0, min(255, v)))
		}
	}
	if hiPct > 25 {
		knee := min(100, (hiPct-25)*2)
		for i := 1; i < 255; i++ {
			v := int(lut[i])
			if v > 170 {
				pull := (v - 170) * (255 - v) * knee * 22 / (42 * 43 * 100)
				lut[i] = byte(v - pull)
			}
		}
	}
	if loPct > 25 {
		knee := min(100, (loPct-25)*2)
		for i := 1; i < 255; i++ {
			v := int(lut[i])
			if v < 85 {
				lift := v * (85 - v) * knee * 22 / (42 * 43 * 100)
				lut[i] = byte(v + lift)
			}
		}
	}
	// Move each threshold out of dense fills. Limit motion within a shot
	// and leave the four exact shade centres fixed.
	var mapped [256]int
	for i, count := range hist {
		mapped[lut[i]] += count
	}
	for j := range ts.shift {
		center := 43 + 85*j
		best, cost := 0, math.MaxInt
		for delta := -9; delta <= 9; delta++ {
			score := delta * delta * max(1, n/256)
			for k := -4; k <= 4; k++ {
				score += mapped[center+delta+k] * (5 - abs8(k))
			}
			if score < cost {
				best, cost = delta, score
			}
		}
		if sceneCut {
			ts.shift[j] = best
		} else {
			ts.shift[j] += max(-1, min(1, best-ts.shift[j]))
		}
	}
	for i, c := range lut {
		v := int(c)
		if v < 255 {
			j := v / 85
			weight := min(24, v%85, 85-v%85)
			lut[i] = byte(v - ts.shift[j]*weight/24)
		}
	}
	return lut, sceneCut
}

// Average weak texture. A coherent step or a dark line with support
// along either axis should survive even if it is only one pixel wide.
func dmgContour(v, l, r, u, d, corners int) int {
	mean := (4*v + 2*(l+r+u+d) + corners + 8) / 16
	step := max(abs8(l-r), abs8(u-d))
	line := max(min(l-v, r-v)-abs8(u-d), min(u-v, d-v)-abs8(l-r))
	edge := min(64, max(0, step-12, 2*line))
	detail := v - mean
	// Flat regions retain 1/4 of the residual, strong contours up to 9/8.
	return max(0, min(255, mean+detail*(128+7*edge)/512))
}

func dmgQuantizeFrame(src, prevSrc image.Image, prevShown *[144][160]byte, lut [256]byte, sceneCut bool) (out [360]probeTile) {
	matrix := [16]int{0, 8, 2, 10, 12, 4, 14, 6, 3, 11, 1, 9, 15, 7, 13, 5}
	var luma [144][160]int
	for y := range 144 {
		for x := range 160 {
			luma[y][x] = lum(rgbAt(src, x, y))
		}
	}
	for y := range 144 {
		up, down := max(0, y-1), min(143, y+1)
		for x := range 160 {
			left, right := max(0, x-1), min(159, x+1)
			rawL := luma[y][x]
			l, r, u, d := luma[y][left], luma[y][right], luma[up][x], luma[down][x]
			corners := luma[up][left] + luma[up][right] + luma[down][left] + luma[down][right]
			level := dmgContour(rawL, l, r, u, d, corners)
			v := 255 - int(lut[level])
			if !sceneCut && prevSrc != nil && prevShown != nil && abs8(rawL-lum(rgbAt(prevSrc, x, y))) <= 6 {
				prevShade := int(prevShown[y][x])
				if abs8(v-prevShade*85) <= 52 {
					out[y/8*20+x/8].put(y%8*8+x%8, byte(prevShade))
					continue
				}
			}
			// Use a little dither on shallow ramps only. Neither uniform
			// fills nor thin outlines need a second texture.
			span := max(rawL, l, r, u, d) - min(rawL, l, r, u, d)
			// A 4x4 pattern near a threshold can break a smooth fill into
			// isolated dots. Limit it to a narrow band around midtones.
			strength := max(0, min(12, 2*span, 36-span, v/6, (255-v)/6))
			offset := (2*matrix[y%4*4+x%4] - 15) * 85 * strength
			shade := (v*4096 + 85*2048 + offset) / (85 * 4096)
			out[y/8*20+x/8].put(y%8*8+x%8, byte(shade))
		}
	}
	return
}

// DMGPreview shows the exact four-shade input before tile substitution.
func DMGPreview(src image.Image) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, 160, 144))
	for k, t := range dmgTiles(src) {
		for j := range 64 {
			img.Pix[(k/20*8+j/8)*160+k%20*8+j%8] = 255 - 85*t.pixel(j)
		}
	}
	return img
}

type dmgPattern struct{ lo, hi uint64 }

func dmgPlanes(t probeTile) (p dmgPattern) {
	for i := range 8 {
		p.lo |= uint64(t[2*i]) << (8 * i)
		p.hi |= uint64(t[2*i+1]) << (8 * i)
	}
	return
}
func (p dmgPattern) distance(q dmgPattern) int {
	// (lo + 2*hi)^2, counting equal and opposite signs separately.
	a, b := p.lo^q.lo, p.hi^q.hi
	return bits.OnesCount64(a) + 4*bits.OnesCount64(b&^a) + 8*bits.OnesCount64(a&b&^(p.lo^p.hi))
}

func (p dmgPattern) shade(i int) int {
	bit := i ^ 7
	return int((p.lo>>bit)&1 | ((p.hi>>bit)&1)<<1)
}

// The closest pattern in isolation may cut a line at the tile boundary.
// Minimize the error in the signed step across each border as well. Only
// use patterns already resident on this page, with no extra tile uploads.
func (pic *dmgImage) joinContours(frame *dmgFrame, shared, page []dmgPattern) {
	var patterns [256]dmgPattern
	copy(patterns[:], page)
	copy(patterns[128:], shared)
	var target [360]dmgPattern
	for k, ref := range frame.refs {
		if ref < 0 {
			target[k] = patterns[^ref]
		} else {
			target[k] = dmgPlanes(frame.tiles[ref])
		}
	}
	for k, want := range target {
		current := patterns[pic.ids[k]]
		if current == want {
			continue
		}
		// Each corner touches two neighbours.
		var edge [32]struct{ index, level int }
		n := 0
		add := func(i, other, j int) {
			a, b := want.shade(i), target[other].shade(j)
			// Keep an authentic strong edge independent of errors on its far side.
			if abs8(a-b) >= 2 {
				return
			}
			edge[n].index = i
			edge[n].level = a + patterns[pic.ids[other]].shade(j) - b
			n++
		}
		for i := range 8 {
			if k%20 > 0 {
				add(i*8, k-1, i*8+7)
			}
			if k%20 < 19 {
				add(i*8+7, k+1, i*8)
			}
			if k >= 20 {
				add(i, k-20, i+56)
			}
			if k < 340 {
				add(i+56, k+20, i)
			}
		}
		score := func(p dmgPattern, best int) int {
			cost := p.distance(want)
			if cost >= best {
				return cost
			}
			for _, e := range edge[:n] {
				delta := e.level - p.shade(e.index)
				cost += delta * delta
			}
			return cost
		}
		best := score(current, math.MaxInt)
		for id, p := range patterns {
			if id >= len(page) && id < 128 || id >= 128+len(shared) {
				continue
			}
			if cost := score(p, best); cost < best {
				best, pic.ids[k] = cost, byte(id)
			}
		}
	}
}

type dmgImage struct {
	uploads []dmgUpload
	tiles   []byte
	ids     [18 * 20]byte
}

// The bank planner and the fitter share a single index. Nonnegative
// references address the compact private list, negative ones encode
// shared IDs as their bitwise complement.
type dmgFrame struct {
	tiles [360]probeTile
	refs  [360]int16
	hold  [360]byte
	n     int
}

func (f *dmgFrame) index(common map[probeTile]int16) {
	seen := make(map[probeTile]int16, 360)
	for k := range f.tiles {
		t := f.tiles[k]
		id, ok := common[t]
		if !ok {
			id, ok = seen[t]
			if !ok {
				id = int16(f.n)
				seen[t] = id
				f.tiles[f.n] = t
				f.n++
			}
		}
		f.refs[k] = id
	}
}

// IDs 128..255 are shared by both LCDC addressing modes. Fill the
// private slots by weighted farthest-first selection, reassigning all
// cells after each insertion. No CGB flips or attributes on DMG.
func dmgFit(frame *dmgFrame, shared []dmgPattern, q, budget int) (pic dmgImage) {
	type cell struct {
		planes      dmgPattern
		count, cost int
		id          byte
	}
	var cells [360]cell
	for _, ref := range frame.refs {
		if ref >= 0 {
			cells[ref].count++
		}
	}
	pick, best := -1, q/4
	for i, t := range frame.tiles[:frame.n] {
		c := &cells[i]
		c.planes, c.cost = dmgPlanes(t), 1000
		for j, p := range shared {
			if d := p.distance(c.planes); d < c.cost {
				c.cost, c.id = d, 128+byte(j)
			}
		}
		if score := c.cost * c.count; score > best {
			pick, best = i, score
		}
	}
	pic.tiles = make([]byte, 0, 16*min(budget, frame.n))
	for i := 0; i < budget && pick >= 0; i++ {
		p := cells[pick].planes
		pic.tiles = append(pic.tiles, frame.tiles[pick][:]...)
		pick, best = -1, q/4
		for j := range frame.n {
			c := &cells[j]
			if d := p.distance(c.planes); d < c.cost {
				c.cost, c.id = d, byte(i)
			}
			if score := c.cost * c.count; score > best {
				pick, best = j, score
			}
		}
	}
	for k, ref := range frame.refs {
		if ref < 0 {
			pic.ids[k] = byte(^ref)
		} else {
			pic.ids[k] = cells[ref].id
		}
	}
	return
}

// Four chunks per refresh. The fourth starts at LY 116 and has
// less time before VBlank. Chunks 9..11 carry the map, then the cache.
var dmgChunkTiles = [...]int{15, 15, 15, 13, 15, 15, 15, 13, 12}

func (pic *dmgImage) packetSize(ticks, audio int) int {
	return 1 + ticks*4 + audio + len(pic.tiles) + len(pic.ids) + 17*len(pic.uploads)
}

func (pic *dmgImage) packet(ticks int, pcm []byte) []byte {
	return pic.packetWithPrev(ticks, pcm, nil)
}

func (pic *dmgImage) packetWithPrev(ticks int, pcm []byte, prevMap *[18 * 20]byte) []byte {
	out := make([]byte, 1, pic.packetSize(ticks, len(pcm)))
	out[0] = byte(ticks)
	start := 0
	uploads := pic.uploads
	for j := range ticks * 4 {
		if len(pcm) > 0 {
			out = append(out, pcm[j*16:j*16+16]...)
		}
		var block []byte
		flag := byte(0)
		switch {
		case j < 9:
			end := min(start+16*dmgChunkTiles[j], len(pic.tiles))
			block = pic.tiles[start:end]
			start = end
			out = append(out, flag|byte(len(block)/8))
			out = append(out, block...)
		case j < 12:
			if j == 9 {
				flag = 128
			}
			r0 := (j - 9) * 6
			var mask byte
			for r := range 6 {
				row := (r0 + r) * 20
				if prevMap == nil || !bytes.Equal(pic.ids[row:row+20], prevMap[row:row+20]) {
					mask |= 1 << r
					block = append(block, pic.ids[row:row+20]...)
				}
			}
			out = append(out, flag|(mask<<1)|1)
			out = append(out, block...)
		case len(uploads) > 0:
			n := min(len(uploads), dmgSharedChunk[j%4])
			out = append(out, 128|byte(n*2))
			for _, u := range uploads[:n] {
				out = append(out, u.slot)
				out = append(out, u.data[:]...)
			}
			uploads = uploads[n:]
		default:
			out = append(out, 0)
		}
	}
	return out
}

func dmgPadding(pos, size int) int {
	if off := pos % 16384; off+size+1 > 16384 {
		return 16384 - off
	}
	return 0
}

func dmgAppend(rom, packet []byte) []byte {
	if pad := dmgPadding(len(rom), len(packet)); pad > 0 {
		rom = append(rom, bytes.Repeat([]byte{255}, pad)...)
	}
	return append(rom, packet...)
}

// The packet for the next image carries the current image's sound.
// Distinct non-shared patterns bound its size even before quality pruning.
// Search for the highest cap that fits all banks, including the loop.
func dmgTileBudget(ctx context.Context, selected []dmgFrame, shared []probeTile, boundary func(int) int, limit int, sound bool) ([]int, error) {
	n := len(selected)
	header := 4
	if sound {
		header += 64
	}
	sizes := make([]int, n)
	common := make(map[probeTile]int16, len(shared))
	for i, p := range shared {
		common[p] = ^int16(128 + i)
	}
	parallelCells(n, true, func(i int) {
		if ctx.Err() == nil {
			selected[i].index(common)
			sizes[i] = min(128, selected[i].n)
		}
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Packet i prepares image i+1. A bank needs one byte for the
	// next-bank marker or the end of the stream.
	const room = 16383
	const floor = 64
	banks := limit/16384 - 1
	packetSize := func(i, cap int) int {
		ticks := boundary(i+1) - boundary(i)
		return 1 + ticks*header + 360 + 16*min(cap, sizes[(i+1)%n])
	}
	// Pack from the end to find how many banks each suffix needs.
	suffix := make([]int, n+1)
	measure := func(cap int) int {
		left := 0
		for i := n - 1; i >= 0; i-- {
			size := packetSize(i, cap)
			suffix[i] = suffix[i+1]
			if size > left {
				suffix[i]++
				left = room
			}
			left -= size
		}
		return suffix[0]
	}
	low := max(floor, floor+sort.Search(128-floor+1, func(extra int) bool {
		return measure(floor+extra) > banks
	})-1)
	budgets := make([]int, n)
	// Re-quantization with temporal feedback can create more distinct
	// patterns than the first pass saw. Honour the actual reservation.
	if measure(low) > banks || low == 128 {
		for i := range budgets {
			budgets[i] = min(low, sizes[i])
		}
		return budgets, nil
	}
	// Keep the common minimum, distribute spare banks across the
	// clip, and spend the remaining space within each bank locally.
	for start := 0; start < n; banks-- {
		end, left := start, room
		target := start + max(1, (n-start)/banks)
		for end < n && (end < target || suffix[end] >= banks) {
			size := packetSize(end, low)
			if size > left {
				break
			}
			left -= size
			end++
		}
		for i := start; i < end; i++ {
			f := (i + 1) % n
			budgets[f] = min(low, sizes[f])
		}
		for level := low + 1; level <= 128 && left >= 16; level++ {
			for i := start; i < end && left >= 16; i++ {
				f := (i + 1) % n
				if sizes[f] >= level {
					budgets[f] = level
					left -= 16
				}
			}
		}
		start = end
	}
	return budgets, nil
}

func dmgFreshPage(frame *dmgFrame, shared []dmgPattern, q, budget int) (dmgImage, []dmgPattern) {
	pic := dmgFit(frame, shared, q, budget)
	page := make([]dmgPattern, len(pic.tiles)/16)
	for i := range page {
		page[i] = dmgPlanes(probeTile(pic.tiles[i*16:]))
	}
	return pic, page
}

func dmgFitWithPrev(frame *dmgFrame, shared, prevPage []dmgPattern, q, budget int) (pic dmgImage, nextPage []dmgPattern) {
	if len(prevPage) == 0 {
		return dmgFreshPage(frame, shared, q, budget)
	}
	type cell struct {
		planes      dmgPattern
		count, cost int
		id          byte
	}
	var cells [360]cell
	for _, ref := range frame.refs {
		if ref >= 0 {
			cells[ref].count++
		}
	}
	prevLen := len(prevPage)
	bestWithoutSlot := func(c *cell, k int) (int, byte) {
		bestCost, bestID := 1000, byte(0)
		for j, p := range shared {
			if d := p.distance(c.planes); d < bestCost {
				bestCost, bestID = d, 128+byte(j)
			}
		}
		for j := range k {
			var t probeTile
			copy(t[:], pic.tiles[j*16:j*16+16])
			if d := dmgPlanes(t).distance(c.planes); d < bestCost {
				bestCost, bestID = d, byte(j)
			}
		}
		for j := k + 1; j < prevLen; j++ {
			if d := prevPage[j].distance(c.planes); d < bestCost {
				bestCost, bestID = d, byte(j)
			}
		}
		return bestCost, bestID
	}
	for i, t := range frame.tiles[:frame.n] {
		c := &cells[i]
		c.planes, c.cost = dmgPlanes(t), 1000
		for j, p := range shared {
			if d := p.distance(c.planes); d < c.cost {
				c.cost, c.id = d, 128+byte(j)
			}
		}
		for j, p := range prevPage {
			if d := p.distance(c.planes); d < c.cost {
				c.cost, c.id = d, byte(j)
			}
		}
	}
	pic.tiles = make([]byte, 0, 16*min(budget, frame.n))
	var newPlanes []dmgPattern
	committed := 0
	for k := 0; k < budget; k++ {
		var altCost [360]int
		var altID [360]byte
		evictLoss := 0
		if k < prevLen {
			for j := range frame.n {
				c := &cells[j]
				if int(c.id) == k {
					ac, aid := bestWithoutSlot(c, k)
					altCost[j], altID[j] = ac, aid
					evictLoss += (ac - c.cost) * c.count
				} else {
					altCost[j], altID[j] = c.cost, c.id
				}
			}
		} else {
			for j := range frame.n {
				altCost[j], altID[j] = cells[j].cost, cells[j].id
			}
		}
		pick, bestGain := -1, evictLoss+q/4
		for i := range frame.n {
			p := cells[i].planes
			gain := 0
			for j := range frame.n {
				c := &cells[j]
				if c.count == 0 {
					continue
				}
				if d := p.distance(c.planes); d < altCost[j] {
					gain += (altCost[j] - d) * c.count
				}
			}
			if gain > bestGain {
				pick, bestGain = i, gain
			}
		}
		if pick < 0 {
			// Private uploads are contiguous. Replay an expensive slot if
			// reaching a later slot can still pay for that prefix. Drop
			// trailing replays when no subsequent replacement was useful.
			if k < prevLen && k+1 < budget && evictLoss > 0 {
				loss := 0
				for _, c := range cells[:frame.n] {
					loss += c.cost * c.count
				}
				if loss > (k+2-committed)*(q/4) {
					p := prevPage[k]
					for row := range 8 {
						pic.tiles = append(pic.tiles, byte(p.lo>>(8*row)), byte(p.hi>>(8*row)))
					}
					newPlanes = append(newPlanes, p)
					continue
				}
			}
			break
		}
		p := cells[pick].planes
		pic.tiles = append(pic.tiles, frame.tiles[pick][:]...)
		newPlanes = append(newPlanes, p)
		committed = len(newPlanes)
		for j := range frame.n {
			c := &cells[j]
			if d := p.distance(c.planes); d < altCost[j] {
				c.cost, c.id = d, byte(k)
			} else {
				c.cost, c.id = altCost[j], altID[j]
			}
		}
	}
	newPlanes = newPlanes[:committed]
	pic.tiles = pic.tiles[:16*committed]
	// Uploads replace a prefix. A valuable early slot can block the whole
	// prefix even on a cut. Compare a fresh fit when many errors remain.
	if len(newPlanes) < budget {
		loss := 0
		for _, c := range cells[:frame.n] {
			loss += c.cost * c.count
		}
		if loss > q/4 {
			fresh, page := dmgFreshPage(frame, shared, q, budget)
			cost := 0
			for k, ref := range frame.refs {
				if ref < 0 {
					continue
				}
				id := fresh.ids[k]
				if id >= 128 {
					cost += cells[ref].planes.distance(shared[id-128])
				} else {
					cost += cells[ref].planes.distance(page[id])
				}
			}
			if cost+max(0, len(page)-len(newPlanes))*(q/4) < loss {
				if len(page) < prevLen {
					page = append(page, prevPage[len(page):]...)
				}
				return fresh, page
			}
		}
	}
	for k, ref := range frame.refs {
		if ref < 0 {
			pic.ids[k] = byte(^ref)
		} else {
			pic.ids[k] = cells[ref].id
		}
	}
	nextLen := max(len(newPlanes), prevLen)
	nextPage = make([]dmgPattern, nextLen)
	copy(nextPage, newPlanes)
	if len(newPlanes) < prevLen {
		copy(nextPage[len(newPlanes):], prevPage[len(newPlanes):])
	}
	return pic, nextPage
}

func dmgReconstruct(pic *dmgImage, shared, page []dmgPattern) [144][160]byte {
	var out [144][160]byte
	for k, id := range pic.ids {
		var p dmgPattern
		if id >= 128 {
			p = shared[id-128]
		} else {
			p = page[id]
		}
		for i := range 64 {
			x, y := k%20*8+i%8, k/20*8+i/8
			out[y][x] = byte(p.shade(i))
		}
	}
	return out
}

func buildDMG(ctx context.Context, frames []image.Image, pcm []byte, fps float64, q, maxMB int, progress func(int, int)) (Result, error) {
	return buildDMGTimed(ctx, frames, nil, nil, len(frames), pcm, fps, q, maxMB, progress)
}

func buildDMGTimed(ctx context.Context, frames []image.Image, ticks, ends []int, totalFrames int, pcm []byte, fps float64, q, maxMB int, progress func(int, int)) (Result, error) {
	limit := 1 << (19 + bits.Len(uint(maxMB)))
	var n, total int
	var boundary func(int) int
	var frameAt func(int) image.Image
	var usedAt func(int) int
	if ticks == nil {
		total = max(3, int(math.Round(float64(len(frames))*gbFPSConst/fps)))
		n = min(len(frames), total/3)
		boundary = func(i int) int { return int(int64(i) * int64(total) / int64(n)) }
		frameAt = func(i int) image.Image { return frames[int(int64(i)*int64(len(frames))/int64(n))] }
		usedAt = func(i int) int { return int(int64(i+1) * int64(len(frames)) / int64(n)) }
	} else {
		n = len(frames)
		boundaries := make([]int, n+1)
		for i, t := range ticks {
			boundaries[i+1] = boundaries[i] + t
		}
		total = boundaries[n]
		boundary = func(i int) int { return boundaries[i] }
		frameAt = func(i int) image.Image { return frames[i] }
		usedAt = func(i int) int { return ends[i] }
	}
	counts := map[probeTile]int{}
	selected := make([]dmgFrame, n)
	luts := make([][256]byte, n)
	cuts := make([]bool, n)
	var tone dmgToneState
	for i := range n {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		src := frameAt(i)
		if src == nil || src.Bounds() != image.Rect(0, 0, 160, 144) {
			return Result{}, fmt.Errorf("DMG frame %d must be 160x144", i)
		}
		luts[i], cuts[i] = tone.next(src)
	}
	sequence, err := analyzeSequence(ctx, n, frameAt)
	if err != nil {
		return Result{}, err
	}
	// First pass with tone-mapped edge-aware quantization to build the shared dictionary.
	for i := range n {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if i%32 == 0 {
			size := min(32, n-i)
			parallelCells(size, true, func(j int) {
				selected[i+j].tiles = dmgQuantizeFrame(frameAt(i+j), nil, nil, luts[i+j], true)
			})
		}
		selected[i].hold = sequence[i].hold
		cuts[i] = cuts[i] || sequence[i].cut
		// Track details into the next picture for cache priority only.
		// Moving a quantized shade would also move the dither pattern.
		packet := (i + n - 1) % n
		if i+1 < n && !cuts[i+1] && !sequence[i+1].cut && boundary(packet+1)-boundary(packet) >= 4 {
			current, next := frameAt(i), frameAt(i+1)
			for k, hold := range selected[i].hold {
				if hold == 0 && localMotion(current, next, k%20*8, k/20*8) != (image.Point{}) {
					selected[i].hold[k] = 1
				}
			}
		}
		for _, p := range selected[i].tiles {
			counts[p]++
		}
		if progress != nil {
			progress(i+1, 2*n)
		}
	}
	// Only the 128 most frequent tiles survive. Keep their order
	// deterministic on ties without sorting the entire dictionary.
	shared := make([]probeTile, 0, 128)
	for p, count := range counts {
		before := func(i int) bool {
			q := shared[i]
			return count > counts[q] || count == counts[q] && bytes.Compare(p[:], q[:]) < 0
		}
		if len(shared) == 128 && !before(127) {
			continue
		}
		i := sort.Search(len(shared), before)
		if len(shared) < 128 {
			shared = append(shared, probeTile{})
		}
		copy(shared[i+1:], shared[i:])
		shared[i] = p
	}
	plan := dmgCacheBudget(n, total, boundary, limit, len(pcm) > 0)
	if plan.extra > 0 {
		// Leave space for two alternating sets plus a stable core of fills.
		shared = shared[:min(len(shared), max(16, 128-max(72, 2*plan.extra)))]
	}
	common := make(map[probeTile]int16, 128)
	for i, p := range shared {
		common[p] = ^int16(128 + i)
	}
	var budgets []int
	firstBudget := plan.private
	if plan.extra > 0 {
		selected[0].index(common)
	} else {
		var err error
		budgets, err = dmgTileBudget(ctx, selected, shared, boundary, limit, len(pcm) > 0)
		if err != nil {
			return Result{}, err
		}
		firstBudget = budgets[0]
	}
	rom := bytes.Clone(dmgPlayer)
	copy(rom[0x134:], "MB NATIVE DMG")
	planes := make([]dmgPattern, len(shared))
	for i, t := range shared {
		planes[i] = dmgPlanes(t)
		copy(rom[0x2000+16*i:], t[:])
	}
	var wave []byte
	var bootPCM []byte
	if len(pcm) > 0 {
		rom[0x1ff0] = 1
		wave = nativePCM(pcm, total*64)
		bootPCM = make([]byte, 3*64)
	}
	cache := dmgCache{fixed: len(planes), patterns: planes, common: common, limit: 128}
	var pages [2][]dmgPattern
	var prevMaps [2][18 * 20]byte
	first, page0 := dmgFitWithPrev(&selected[0], planes, nil, q, firstBudget)
	prevShown := dmgSeed(&first, &selected[0], page0, planes, min(plan.extra, dmgSharedCapacity(total-boundary(n-1))), rom)
	pages[0] = page0
	prevMaps[0] = first.ids

	prevSrc := frameAt(0)
	// Prepare frame zero once with muted audio. The final packet
	// prepares it again while playing the last frame's samples.
	bootPic := first
	bootPic.uploads = nil
	boot := bootPic.packet(3, bootPCM)
	copy(rom[0x2800:], boot)
	rom[0x2800+len(boot)] = 255
	var tailAudio []byte
	var tailTicks int
	pictures := []dmgImage{first}
	used := 0
	for i := range n {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		start, end := boundary(i), boundary(i+1)
		var audio []byte
		if wave != nil {
			audio = wave[start*64 : end*64]
		}
		next := rom
		if i > 0 {
			curSrc := frameAt(i)
			selected[i].tiles = dmgQuantizeFrame(curSrc, prevSrc, &prevShown, luts[i], cuts[i])
			if i == n-1 && len(first.uploads) > 0 {
				cache.restrict(128 - len(first.uploads))
			}
			selected[i].n = 0
			selected[i].index(common)
			var prevPage []dmgPattern
			var prevMap *[18 * 20]byte
			if i >= 2 {
				prevPage = pages[i%2]
				prevMap = &prevMaps[i%2]
			}
			prev := boundary(i - 1)
			var pic dmgImage
			var nextPage []dmgPattern
			if plan.extra > 0 {
				private, extra := plan.allowance(len(rom), start-prev)
				pic, nextPage = cache.fit(&selected[i], prevPage, &prevMaps[(i-1)%2], q, private, extra)
			} else {
				pic, nextPage = dmgFitWithPrev(&selected[i], planes, prevPage, q, budgets[i])
			}
			pic.joinContours(&selected[i], cache.patterns, nextPage)
			pages[i%2] = nextPage
			prevShown = dmgReconstruct(&pic, cache.patterns, nextPage)
			prevSrc = curSrc
			// Replace the tentative loop image, preserving the previous audio.
			var sound []byte
			if wave != nil {
				sound = wave[prev*64 : start*64]
			}
			next = dmgAppend(rom, pic.packetWithPrev(start-prev, sound, prevMap))
			pictures = append(pictures, pic)
			// prevMap aliases this slot. Publish only after encoding the row delta.
			prevMaps[i%2] = pic.ids
		}
		// Reserve the loop packet, materializing only the accepted tail.
		loopSize := first.packetSize(end-start, len(audio))
		if len(next)+dmgPadding(len(next), loopSize)+loopSize+1 > limit {
			pictures = pictures[:i]
			break
		}
		tailAudio, tailTicks = audio, end-start
		rom, used = next, usedAt(i)
		if progress != nil {
			progress(n+i+1, 2*n)
		}
	}
	if tailTicks == 0 {
		return Result{}, fmt.Errorf("no DMG frames fit")
	}
	rom = append(dmgAppend(rom, first.packet(tailTicks, tailAudio)), 0)
	rom, err = repairDMG(ctx, rom, limit, len(planes), pictures, selected, frameAt, boundary, cuts, wave)
	if err != nil {
		return Result{}, err
	}
	size := len(rom)
	rom = fixCartHeader(rom, 0)
	return Result{ROM: rom, Used: size, FramesUsed: used, FramesTotal: totalFrames, Banks: len(rom) / 16384, Quality: q}, nil
}

package video

import (
	"bytes"
	"image"
	"sort"
)

// Each write is a tag and four RGB555 colors. Bits 3..6 encode the
// boundary minus 16, bits 0..2 the palette, and bit 7 chains writes.
type rasterWrite [9]byte
type colorChoice struct {
	write rasterWrite
	gain  int64
}
type colorPacket struct {
	fit                                *rasterFit
	start, end, command, cursor, fxLen int
	odd, lcd                           bool
	fx                                 nativeFX
	writes                             []rasterWrite
	updates                            []probeTile
	choices                            []colorChoice
}

// Minimize the same squared error used to rank raster writes. A static
// pixel's previous reconstruction has half the weight of the current input.
func rasterMean(sum, previous int64, n, still int) int {
	weight := int64(2*n + still)
	return int((2*sum + previous + weight/2) / weight)
}

// Fit the actual tile indices visible below each possible split. Keep
// the upper colors (and therefore the delta palette stream) unchanged.
func extraColors(src image.Image, cur *probeMap, v []probeVariant, fx []byte, pal [32][3]int) []colorChoice {
	var splitAt [8]int
	for g := range splitAt {
		splitAt[g] = 144
	}
	splitAt[int(fx[2])/8] = 64
	return extraColorsAt(src, nil, nil, cur, v, fx, pal, splitAt, false)
}

func extraColorsWrites(src, prevSrc image.Image, prevShown *[144][160][3]int, cur *probeMap, v []probeVariant, fx *nativeFX, pal [32][3]int, existing []rasterWrite, lcd, ch3 bool) []colorChoice {
	if len(existing) >= 12 {
		return nil
	}
	var covered [144][160]bool
	for i := range fx.objCount {
		b := fx.objs[i]
		if b[0] == 0 {
			continue
		}
		p := pattern(v, [2]byte{b[2], b[3]})
		for k, x := range p.pixels {
			u, y := int(b[1])-8+k%8, int(b[0])-16+k/8
			if x != 0 && u >= 0 && u < 160 && y >= 0 && y < 144 {
				covered[y][u] = true
			}
		}
	}
	var sums [32]mean3
	var sCnt [32]int
	var sPrev [32][3]int64
	var opts []colorChoice
	rowPal := buildRowPalettesWrites(pal, existing, image.Point{}, lcd)
	var usedLine [145]bool
	var groupLines [8][]int
	for _, w := range existing {
		y := 16 + int(w[0]&120)
		g := int(w[0] & 7)
		if y < 144 {
			usedLine[y] = true
			groupLines[g] = append(groupLines[g], y)
		}
	}
	for y := 143; y >= 16; y-- {
		sy := y + int(fx.sy)
		for x := range 160 {
			if covered[y][x] {
				continue
			}
			sx := x + int(fx.sx&7)
			var p [2]byte
			switch {
			case sy >= 144:
				p = fx.edges[18+sx/8]
			case sx >= 160:
				p = fx.edges[sy/8]
			default:
				p = cur[sy/8*32+sx/8]
			}
			id := 4*int(p[1]&7) + int(pattern(v, p).pixels[sy%8*8+sx%8])
			c := rgbAt(src, x, y)
			sums[id].add(c)
			if prevSrc != nil && prevShown != nil {
				old := rgbAt(prevSrc, x, y)
				if abs8(c[0]-old[0])+abs8(c[1]-old[1])+abs8(c[2]-old[2]) <= 6 {
					sh := prevShown[y][x]
					sCnt[id]++
					for ch := range 3 {
						sPrev[id][ch] += int64(sh[ch])
					}
				}
			}
		}
		if y%8 != 0 || usedLine[y] || (ch3 && (y == 80 || y == 120)) {
			continue
		}
		for g := range 8 {
			if len(groupLines[g]) >= 2 {
				continue
			}
			tooClose := false
			for _, gy := range groupLines[g] {
				if abs8(y-gy) < 24 || gy > y {
					tooClose = true
					break
				}
			}
			if tooClose {
				continue
			}
			var c colorChoice
			c.write[0] = byte(y - 16 + g)
			for j := range 4 {
				id := 4*g + j
				s, old := sums[id], rowPal[y][id]
				next := pal[id]
				if s.n > 0 {
					var rgb [3]int
					for ch := range rgb {
						rgb[ch] = rasterMean(int64(s.sum[ch]), sPrev[id][ch], s.n, sCnt[id])
					}
					next = snapChannelColor(rgb[0], rgb[1], rgb[2], lcd)
				}
				dNext := next
				if lcd {
					dNext = cgbDisplayColor(next)
				}
				for k, b := range dNext {
					a := old[k]
					c.gain += int64((a - b) * ((a+b)*s.n - 2*s.sum[k]))
					if sn := sCnt[id]; sn > 0 {
						a64, b64 := int64(a), int64(b)
						tDiff := int64(sn)*(b64*b64-a64*a64) - 2*(b64-a64)*sPrev[id][k]
						c.gain -= tDiff / 2
					}
				}
				putColor(c.write[1+2*j:], next)
			}
			minGain := int64(0)
			if prevShown != nil {
				minGain = 9 * 512
			}
			if c.gain > minGain {
				opts = append(opts, c)
			}
		}
	}
	sort.SliceStable(opts, func(i, j int) bool { return opts[i].gain > opts[j].gain })
	limit := 12 - len(existing)
	out := make([]colorChoice, 0, limit)
	var addedGroup [8]bool
	for _, c := range opts {
		if len(out) >= limit {
			break
		}
		y := 16 + int(c.write[0]&120)
		g := int(c.write[0] & 7)
		if usedLine[y] || addedGroup[g] || len(groupLines[g]) >= 2 {
			continue
		}
		tooClose := false
		for _, gy := range groupLines[g] {
			if abs8(y-gy) < 24 {
				tooClose = true
				break
			}
		}
		if tooClose {
			continue
		}
		usedLine[y] = true
		addedGroup[g] = true
		groupLines[g] = append(groupLines[g], y)
		out = append(out, c)
	}
	return out
}

func extraColorsAt(src, prevSrc image.Image, prevShown *[144][160][3]int, cur *probeMap, v []probeVariant, fx []byte, pal [32][3]int, splitAt [8]int, lcd bool) []colorChoice {
	var covered [144][160]bool
	for _, j := range []int{11, 15} {
		if fx[j] == 0 {
			continue
		}
		p := pattern(v, [2]byte{fx[j+2], fx[j+3]})
		for i, x := range p.pixels {
			u, y := int(fx[j+1])-8+i%8, int(fx[j])-16+i/8
			if x != 0 && u >= 0 && u < 160 && y >= 0 && y < 144 {
				covered[y][u] = true
			}
		}
	}
	var sums [32]mean3
	var sCnt [32]int
	var sPrev [32][3]int64
	var opts []colorChoice
	eval0 := evalPalette(pal, lcd)
	var usedLine [145]bool
	for _, y := range splitAt {
		if y < 144 {
			usedLine[y] = true
		}
	}
	for y := 143; y >= 16; y-- {
		sy := y + int(fx[1])
		for x := range 160 {
			if covered[y][x] {
				continue
			}
			sx := x + int(fx[0]&7)
			var p [2]byte
			switch {
			case sy >= 144:
				at := 31 + 2*(18+sx/8)
				p = [2]byte(fx[at : at+2])
			case sx >= 160:
				at := 31 + 2*(sy/8)
				p = [2]byte(fx[at : at+2])
			default:
				p = cur[sy/8*32+sx/8]
			}
			id := 4*int(p[1]&7) + int(pattern(v, p).pixels[sy%8*8+sx%8])
			c := rgbAt(src, x, y)
			sums[id].add(c)
			if prevSrc != nil && prevShown != nil {
				old := rgbAt(prevSrc, x, y)
				if abs8(c[0]-old[0])+abs8(c[1]-old[1])+abs8(c[2]-old[2]) <= 6 {
					sh := prevShown[y][x]
					sCnt[id]++
					for ch := range 3 {
						sPrev[id][ch] += int64(sh[ch])
					}
				}
			}
		}
		// Leave existing splits and room around the CH3 interrupts.
		if y%8 != 0 || usedLine[y] {
			continue
		}
		for g := range 8 {
			if splitAt[g] < 144 {
				continue
			}
			var c colorChoice
			c.write[0] = byte(y - 16 + g)
			for j := range 4 {
				id := 4*g + j
				s, old := sums[id], eval0[id]
				next := pal[id]
				if s.n > 0 {
					var rgb [3]int
					for ch := range rgb {
						rgb[ch] = rasterMean(int64(s.sum[ch]), sPrev[id][ch], s.n, sCnt[id])
					}
					next = snapChannelColor(rgb[0], rgb[1], rgb[2], lcd)
				}
				dNext := next
				if lcd {
					dNext = cgbDisplayColor(next)
				}
				for k, b := range dNext {
					a := old[k]
					c.gain += int64((a - b) * ((a+b)*s.n - 2*s.sum[k]))
					if sn := sCnt[id]; sn > 0 {
						a64, b64 := int64(a), int64(b)
						tDiff := int64(sn)*(b64*b64-a64*a64) - 2*(b64-a64)*sPrev[id][k]
						c.gain -= tDiff / 2
					}
				}
				putColor(c.write[1+2*j:], next)
			}
			minGain := int64(0)
			if prevShown != nil {
				minGain = 9 * 512
			}
			if c.gain > minGain {
				opts = append(opts, c)
			}
		}
	}
	sort.SliceStable(opts, func(i, j int) bool { return opts[i].gain > opts[j].gain })
	var lines [16]bool
	var groups [8]bool
	out := make([]colorChoice, 0, 7)
	for _, c := range opts {
		l, g := c.write[0]>>3, c.write[0]&7
		if lines[l] || groups[g] {
			continue
		}
		lines[l], groups[g] = true, true
		out = append(out, c)
	}
	return out
}

// Add writes only after the video and audio have fit. Try complete
// packets with real bank padding, preserving all selected frames.
func addColors(rom []byte, packets []colorPacket, wave *waveStream, audio, limit int, frames []image.Image, maps []probeMap, dict []probeTile) ([]byte, int) {
	if len(packets) == 0 {
		return rom, 0
	}
	type rank struct {
		frame int
		gain  int64
	}
	var order []rank
	for i, p := range packets {
		for _, c := range p.choices {
			order = append(order, rank{i, c.gain})
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i].gain > order[j].gain })
	counts := make([]int, len(packets))
	layout := func(n int) int {
		clear(counts)
		for _, r := range order[:n] {
			counts[r.frame]++
		}
		pos := 16384
		for i, p := range packets {
			size := p.end - p.start + 9*counts[i]
			if pos%16384+size+1 > 16384 {
				pos += 16384 - pos%16384
			}
			pos += size
		}
		pos++
		if audio > 0 {
			pos = wave.layout(pos, audio, nil)
		}
		return pos
	}
	n := sort.Search(len(order), func(i int) bool { return layout(i+1) > limit })
	if n == 0 {
		return rom, 0
	}
	end := layout(n)
	out := make([]byte, 16384, end)
	copy(out, rom[:16384])
	static := probeVariants(dict)
	var cache [512]probeTile
	copy(cache[:], dict)
	offsets := packetOffsets(rom, packets[0])
	v3FX := len(rom) > 0x1ff7 && rom[0x1ff7] >= 3
	for i, p := range packets {
		pkt := rom[p.start:p.end]
		if len(out)%16384+len(pkt)+9*counts[i]+1 > 16384 {
			out = append(out, bytes.Repeat([]byte{255}, 16384-len(out)%16384)...)
		}
		copy(cache[p.cursor:], p.updates)
		next := packetOffsets(rom, packets[(i+1)%len(packets)])
		if v3FX {
			allWrites := append([]rasterWrite(nil), p.writes...)
			for _, c := range p.choices[:counts[i]] {
				allWrites = append(allWrites, c.write)
			}
			fxBytes := serializeFXV3(&p.fx, allWrites, p.odd)
			body := append([]byte(nil), pkt[1+p.fxLen:]...)
			if counts[i] > 0 {
				var trace *probeMap
				if maps != nil {
					trace = &maps[i]
				}
				var shift [360]uint16
				for k, off := range offsets {
					if off > 0 {
						shift[k] = off - uint16(1+p.fxLen)
					}
				}
				p.fit.finishV3(frames[i], &p.fx, body, shift, next, allWrites, static, &cache, trace, p.lcd)
			}
			out = append(out, pkt[0])
			out = append(out, fxBytes...)
			out = append(out, body...)
		} else {
			out = append(out, pkt[:3]...)
			writes := []rasterWrite{rasterWrite(pkt[3:12])}
			for _, c := range p.choices[:counts[i]] {
				writes = append(writes, c.write)
			}
			sort.Slice(writes, func(i, j int) bool { return writes[i][0] < writes[j][0] })
			for j, w := range writes {
				if j+1 < len(writes) {
					w[0] |= 128
				}
				out = append(out, w[:]...)
			}
			if counts[i] > 0 {
				var trace *probeMap
				if maps != nil {
					trace = &maps[i]
				}
				matchLocalTiles(frames[i], pkt, offsets, next, writes, static, &cache, trace)
			}
			out = append(out, pkt[12:]...)
		}
		offsets = next
	}
	out = append(out, 0)
	return out, n * 9
}

// Only independent pairs can be replaced without changing the map size.
// Requiring an explicit write in the next frame also protects delta runs.
func packetOffsets(rom []byte, p colorPacket) (at [360]uint16) {
	pkt := rom[p.start:p.end]
	pos := p.command
	if pkt[pos] == 128 {
		pos++
		for j := range 45 {
			bits := pkt[pos]
			pos++
			for b := range 8 {
				if bits&(1<<b) != 0 {
					at[j*8+b] = uint16(pos)
					pos += 2
				}
			}
		}
		return
	}
	for cell := 0; ; {
		cmd := int(pkt[pos])
		pos++
		switch {
		case cmd == 0 || cmd == 64:
			return
		case cmd > 128:
			cell += cmd - 128
		case cmd > 64:
			cell += cmd - 64
			pos += 2
		default:
			for range cmd {
				if cell%32 < 20 {
					at[cell/32*20+cell%32] = uint16(pos)
				}
				pos += 2
				cell++
			}
		}
	}
}

// Search immutable tiles only, so no change can invalidate the next
// HDMA prefix. A tile must lie entirely below its palette boundary.
func matchLocalTiles(src image.Image, pkt []byte, at, next [360]uint16, writes []rasterWrite, static []probeVariant, cache *[512]probeTile, trace *probeMap) {
	var fx [18]byte
	fx[0], fx[1] = pkt[1]&7, pkt[2]
	fx[11], fx[12] = pkt[12], pkt[13]
	fx[15], fx[16] = pkt[16], pkt[17]
	matchLocalTilesV2(src, fx[:], pkt, at, next, writes, static, cache, trace, false)
}

func matchLocalTilesV2(src image.Image, fx, pkt []byte, at, next [360]uint16, writes []rasterWrite, static []probeVariant, cache *[512]probeTile, trace *probeMap, lcd bool) {
	var line [8]int
	var pal [8][4][3]int
	for _, w := range writes {
		g := w[0] & 7
		line[g] = 16 + int(w[0]&120)
		for j := range 4 {
			word := int(w[1+2*j]) | int(w[2+2*j])<<8
			for k := range 3 {
				pal[g][j][k] = round555(byte((word >> (5 * k)) << 3))
			}
			if lcd {
				pal[g][j] = cgbDisplayColor(pal[g][j])
			}
		}
	}
	for k, off := range at {
		if off == 0 || next[k] == 0 {
			continue
		}
		x0, y0 := k%20*8-int(fx[0]&7), k/20*8-int(fx[1])
		id, attr := int(pkt[off]), pkt[off+1]
		g := attr & 7
		if line[g] == 0 || y0 < line[g] || x0 < 0 {
			continue
		}
		if (fx[11] != 0 && abs8(int(fx[11])-(y0+16)) < 8 && abs8(int(fx[12])-(x0+8)) < 8) ||
			(fx[15] != 0 && abs8(int(fx[15])-(y0+16)) < 8 && abs8(int(fx[16])-(x0+8)) < 8) {
			continue
		}
		old := cache[id+32*int(attr&8)]
		flip := [...]int{0, 7, 56, 63}[attr>>5]
		var costs [4][64]int
		best, floor := 0, 0
		for i := range 64 {
			rgb := rgbAt(src, x0+i%8, y0+i/8)
			low := 1 << 30
			for j, c := range pal[g] {
				score := nativeError(rgb[0]-c[0], rgb[1]-c[1], rgb[2]-c[2])
				costs[j][i] = score
				low = min(low, score)
			}
			floor += low
			best += costs[old.pixel(i^flip)][i]
		}
		// Keep the original pattern on small changes to limit flicker.
		best -= 64 * 3 * 9
		winner := -1
		for j := range static {
			if best <= floor {
				break
			}
			score := 0
			for i, c := range static[j].pixels {
				score += costs[c][i]
				if score >= best {
					break
				}
			}
			if score < best {
				winner, best = j, score
			}
		}
		if winner >= 0 {
			pair := static[winner].entry
			pair[1] |= g
			copy(pkt[off:], pair[:])
			if trace != nil {
				trace[k/20*32+k%20] = pair
			}
		}
	}
}

// Re-evaluate only literal map entries. Fill commands and inherited cells
// cannot be patched independently without changing the packet layout.
func (fit *rasterFit) finishV3(src image.Image, fx *nativeFX, pkt []byte, at, next [360]uint16, writes []rasterWrite, static []probeVariant, cache *[512]probeTile, trace *probeMap, lcd bool) {
	var split [8]int
	for i := range split {
		split[i] = 144
	}
	for _, w := range writes {
		g := int(w[0] & 7)
		split[g] = min(split[g], 16+int(w[0]&120))
	}
	phase := image.Pt(int(fx.sx&7), int(fx.sy))
	var writable [360]bool
	for k, off := range at {
		if off == 0 || next[k] == 0 {
			continue
		}
		x, y := k%20*8-phase.X, k/20*8-phase.Y
		if x < 0 || y < 0 || y+7 < split[pkt[off+1]&7] {
			continue
		}
		hitSprite := false
		for i := range fx.objCount {
			b := fx.objs[i]
			if b[0] != 0 && abs8(int(b[0])-(y+16)) < 8 && abs8(int(b[1])-(x+8)) < 8 {
				hitSprite = true
				break
			}
		}
		if hitSprite {
			continue
		}
		writable[k] = true
	}
	pixel := func(p [2]byte, i int) byte {
		flip := [...]int{0, 7, 56, 63}[p[1]>>5]
		return cache[int(p[0])+32*int(p[1]&8)].pixel(i ^ flip)
	}
	fit.optimizeWrites(shifted(src, phase), static, pixel, writes, phase, &writable, lcd)
	for k, ok := range writable {
		if !ok {
			continue
		}
		idx := k/20*32 + k%20
		pair := fit.cells[idx]
		copy(pkt[at[k]:], pair[:])
		if trace != nil {
			trace[idx] = pair
		}
	}
}

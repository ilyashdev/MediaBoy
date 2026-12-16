package video

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"image"
	"math"
	"sort"

	"MediaBoy/internal/core"
)

//go:embed native.bin
var nativePlayer []byte

type nativeFrame struct {
	count     int // pairs of LCD refreshes
	refreshes int // exact LCD refreshes when > 0
	palette   [2][32][3]int
}

func (f nativeFrame) ticks() int {
	if f.refreshes > 0 {
		return f.refreshes
	}
	return 2 * f.count
}

type probeTile [16]byte
type probeMap [18 * 32][2]byte
type probeCosts [32][64]int

func (p probeTile) pixel(i int) byte {
	row, bit := (i/8)*2, 7-i%8
	return (p[row] >> bit & 1) | (p[row+1]>>bit&1)<<1
}

func (p *probeTile) put(i int, v byte) {
	row, bit := (i/8)*2, 7-i%8
	p[row] |= (v & 1) << bit
	p[row+1] |= (v >> 1) << bit
}

// A reflected tile has the same dictionary key. X and Y flip bits in
// the hardware attributes select the original orientation for free.
func (p probeTile) canonical() probeTile { t, _ := p.oriented(); return t }
func (p probeTile) oriented() (probeTile, byte) {
	best, attr := p, byte(0)
	for j, flip := range []int{7, 56, 63} {
		var q probeTile
		for i := range 64 {
			q.put(i, p.pixel(i^flip))
		}
		if bytes.Compare(q[:], best[:]) < 0 {
			best, attr = q, byte(j+1)*32
		}
	}
	return best, attr
}

func (d *probeCosts) fit(src image.Image, k int, pal [32][3]int) (probeTile, int) {
	for i := range 64 {
		rgb := rgbAt(src, k%20*8+i%8, k/20*8+i/8)
		for j, c := range pal {
			x, y, z := rgb[0]-c[0], rgb[1]-c[1], rgb[2]-c[2]
			d[j][i] = nativeError(x, y, z)
		}
	}
	return d.bestMask()
}

func (d *probeCosts) bestGroup() int {
	best, at := 1<<30, 0
	for base := 0; base < 32; base += 4 {
		g := (*[4][64]int)(d[base:])
		sum := 0
		for i := range 64 {
			sum += min(g[0][i], g[1][i], g[2][i], g[3][i])
			if sum >= best {
				break
			}
		}
		if sum < best {
			best, at = sum, base
		}
	}
	return at
}

func (d *probeCosts) bestMask() (probeTile, int) {
	base := d.bestGroup()
	g := (*[4][64]int)(d[base:])
	var mask probeTile
	for i := range 64 {
		v := 0
		for j := 1; j < 4; j++ {
			if g[j][i] < g[v][i] {
				v = j
			}
		}
		mask.put(i, byte(v))
	}
	return mask, base
}

type probeVariant struct {
	pixels [64]byte
	entry  [2]byte
}

func probeDictionary(ctx context.Context, frames []image.Image, ref []nativeFrame, rom []byte, lcd bool) ([]probeTile, *rowCodes) {
	counts := map[probeTile]int{}
	metrics := map[probeTile]vqMetric{}
	var batch [32][360]probeTile
	var groups [32][360]byte
	for start := 0; start < len(frames); start += len(batch) {
		n := min(len(batch), len(frames)-start)
		parallelCells(n, true, func(i int) {
			var d probeCosts
			pal := evalPalette(ref[start+i].palette[0], lcd)
			for k := range 360 {
				p, base := d.fit(frames[start+i], k, pal)
				groups[i][k] = byte(base / 4)
				batch[i][k] = p.canonical()
			}
		})
		if ctx.Err() != nil {
			return nil, nil
		}
		for i := range n {
			pal := evalPalette(ref[start+i].palette[0], lcd)
			var distances [8]vqMetric
			if rom[0x1ff6] == 3 {
				for g := range distances {
					k := 0
					for a := 0; a < 4; a++ {
						for b := a + 1; b < 4; b++ {
							distances[g][k] = int64(1 + dist3(pal[g*4+a], pal[g*4+b]))
							k++
						}
					}
				}
			}
			for j, p := range batch[i] {
				counts[p]++
				if rom[0x1ff6] == 3 {
					m := metrics[p]
					for k, d := range distances[groups[i][j]] {
						m[k] += d
					}
					metrics[p] = m
				}
			}
		}
	}
	for v := range 4 {
		var p probeTile
		for i := range 64 {
			p.put(i, byte(v))
		}
		counts[p] = 1 << 30
	}
	for a := range 4 {
		for b := a + 1; b < 4; b++ {
			var p probeTile
			for i := range 64 {
				if ((i/8)^(i%8))&1 == 0 {
					p.put(i, byte(a))
				} else {
					p.put(i, byte(b))
				}
			}
			counts[p.canonical()] = max(counts[p.canonical()], 1<<29)
		}
	}
	var tiles []probeTile
	for p := range counts {
		tiles = append(tiles, p)
	}
	sort.Slice(tiles, func(i, j int) bool {
		a, b := tiles[i], tiles[j]
		if counts[a] != counts[b] {
			return counts[a] > counts[b]
		}
		return bytes.Compare(a[:], b[:]) < 0
	})
	n := min(272, len(tiles))
	if rom[0x1ff6] == 3 {
		return trainVQ(ctx, tiles, metrics), trainRows(rom, tiles[n:], counts)
	}
	return tiles[:n], trainRows(rom, tiles[n:], counts)
}

func probeVariants(dict []probeTile) []probeVariant {
	var out []probeVariant
	for id, p := range dict {
		for j, flip := range []int{0, 7, 56, 63} {
			v := probeVariant{entry: [2]byte{byte(id), byte((id>>8)*8 + j*32)}}
			for i := range 64 {
				v.pixels[i] = p.pixel(i ^ flip)
			}
			out = append(out, v)
		}
	}
	return out
}

func (d *probeCosts) choose(base int, variants []probeVariant, old [2]byte, keep bool, quality, floor int) ([2]byte, int) {
	best := 1 << 30
	var next [2]byte
	if keep {
		idx := int(old[0]) + int(old[1]&8)*32
		v := &variants[4*idx+int(old[1]>>5)]
		score := 0
		for i, c := range v.pixels {
			score += d[int(old[1]&7)*4+int(c)][i]
		}
		// Allow a small per-channel squared error increase to skip the update.
		best, next = score-64*3*9*quality, old
	}
	return d.improve(base, variants, next, best, floor)
}

// Charge only the excess over the best possible color at each pixel.
// A partial sum can then rule out a tile even on a noisy source.
func (d *probeCosts) improve(base int, variants []probeVariant, next [2]byte, best, floor int) ([2]byte, int) {
	if best <= floor {
		return next, best - floor
	}
	var cost [64][4]int
	g := (*[4][64]int)(d[base:])
	minimum := 0
	for i := range cost {
		m := min(g[0][i], g[1][i], g[2][i], g[3][i])
		minimum += m
		cost[i] = [4]int{g[0][i] - m, g[1][i] - m, g[2][i] - m, g[3][i] - m}
	}
	best -= minimum
	for j := range variants {
		if best <= 0 {
			break
		}
		v := &variants[j]
		score := 0
		for i := 0; i < 64; i += 4 {
			score += cost[i][v.pixels[i]] + cost[i+1][v.pixels[i+1]] +
				cost[i+2][v.pixels[i+2]] + cost[i+3][v.pixels[i+3]]
			if score >= best {
				break
			}
		}
		if score < best {
			best, next = score, v.entry
			next[1] |= byte(base / 4)
		}
	}
	return next, best + minimum - floor
}

func probePacket(ref *nativeFrame, prev, cur *probeMap, first bool) []byte {
	buf := []byte{byte(min(252, ref.ticks()&^1))}
	for _, c := range ref.palette[0] {
		v := c[0]>>3 | (c[1]>>3)<<5 | (c[2]>>3)<<10
		buf = append(buf, byte(v), byte(v>>8))
	}
	changed := func(i int) bool { return i%32 < 20 && (first || prev[i] != cur[i]) }
	last := len(cur)
	for last > 0 && !changed(last-1) {
		last--
	}
	repeat := func(i int) bool {
		return i+2 < last && changed(i+1) && changed(i+2) && cur[i] == cur[i+1] && cur[i] == cur[i+2]
	}
	for i := 0; i < last; {
		write := changed(i)
		fill := write && repeat(i)
		j := i + 1
		for j < last && j-i < 127 && changed(j) == write {
			if write && ((fill && cur[j] != cur[i]) || (!fill && repeat(j))) {
				break
			}
			j++
		}
		if fill {
			buf = append(buf, 64+byte(j-i), cur[i][0], cur[i][1])
		} else if write {
			buf = append(buf, byte(j-i))
			for _, pair := range cur[i:j] {
				buf = append(buf, pair[:]...)
			}
		} else {
			buf = append(buf, 128+byte(j-i))
		}
		i = j
	}
	return append(buf, 0)
}

// Refit RGB555 centroids with one palette per tile, first with free
// pixel indices and finally with the actual dictionary entries.
func probePalette(src image.Image, f *nativeFrame, cur *probeMap, variants []probeVariant) {
	probePaletteLCD(src, f, cur, variants, false)
}

func probePaletteLCD(src image.Image, f *nativeFrame, cur *probeMap, variants []probeVariant, lcd bool) {
	var splitAt [8]int
	for g := range splitAt {
		splitAt[g] = 144
	}
	probePaletteSplit(src, image.Point{}, f, cur, variants, splitAt, lcd)
}

func probePaletteWrites(src image.Image, phase image.Point, f *nativeFrame, cur *probeMap, variants []probeVariant, writes []rasterWrite, lcd bool) {
	if len(writes) == 0 {
		var splitAt [8]int
		for g := range splitAt {
			splitAt[g] = 144
		}
		probePaletteSplit(src, phase, f, cur, variants, splitAt, lcd)
		return
	}
	var active [144][8]int
	for y := range active {
		for g := range 8 {
			active[y][g] = -1
		}
	}
	sortedIdx := make([]int, len(writes))
	for i := range sortedIdx {
		sortedIdx[i] = i
	}
	sort.SliceStable(sortedIdx, func(i, j int) bool {
		return (writes[sortedIdx[i]][0] & 120) < (writes[sortedIdx[j]][0] & 120)
	})
	for _, wi := range sortedIdx {
		g := int(writes[wi][0] & 7)
		splitY := 16 + int(writes[wi][0]&120)
		for y := max(0, splitY); y < 144; y++ {
			active[y][g] = wi
		}
	}
	var topSums [32][3]int
	var topWeight [32]int
	botSums := make([][4][3]int, len(writes))
	botWeight := make([][4]int, len(writes))

	for k := range 360 {
		pair := cur[k/20*32+k%20]
		g := int(pair[1] & 7)
		id := int(pair[0]) + int(pair[1]&8)*32
		indices := variants[4*id+int(pair[1]>>5)].pixels
		for i, v := range indices {
			x, y := k%20*8+i%8, k/20*8+i/8
			c := rgbAt(src, x, y)
			l := lum(c)
			localEdge := 0
			if x > 0 {
				localEdge = max(localEdge, abs8(l-lum(rgbAt(src, x-1, y))))
			}
			if y > 0 {
				localEdge = max(localEdge, abs8(l-lum(rgbAt(src, x, y-1))))
			}
			w := 1 + min(3, localEdge/20)
			sy := min(143, max(0, y-phase.Y))
			wi := active[sy][g]
			if wi < 0 {
				j := 4*g + int(v)
				topSums[j][0] += w * c[0]
				topSums[j][1] += w * c[1]
				topSums[j][2] += w * c[2]
				topWeight[j] += w
			} else {
				botSums[wi][v][0] += w * c[0]
				botSums[wi][v][1] += w * c[1]
				botSums[wi][v][2] += w * c[2]
				botWeight[wi][v] += w
			}
		}
	}
	for j, n := range topWeight {
		if n > 0 {
			f.palette[0][j] = snapChannelColor((topSums[j][0]+n/2)/n, (topSums[j][1]+n/2)/n, (topSums[j][2]+n/2)/n, lcd)
		}
	}
	for wi := range writes {
		for v := range 4 {
			if n := botWeight[wi][v]; n > 0 {
				col := snapChannelColor((botSums[wi][v][0]+n/2)/n, (botSums[wi][v][1]+n/2)/n, (botSums[wi][v][2]+n/2)/n, lcd)
				putColor(writes[wi][1+2*v:], col)
			}
		}
	}
}

func probePaletteSplit(src image.Image, phase image.Point, f *nativeFrame, cur *probeMap, variants []probeVariant, splitAt [8]int, lcd bool) {
	var d probeCosts
	var sums [2][32][3]int
	var weight [2][32]int
	ep := [2][32][3]int{evalPalette(f.palette[0], lcd), evalPalette(f.palette[1], lcd)}
	for k := range 360 {
		var indices [64]byte
		var base int
		if cur == nil {
			p, b := d.fit(src, k, ep[0])
			base = b
			for i := range 64 {
				indices[i] = p.pixel(i)
			}
		} else {
			pair := cur[k/20*32+k%20]
			base = int(pair[1]&7) * 4
			id := int(pair[0]) + int(pair[1]&8)*32
			indices = variants[4*id+int(pair[1]>>5)].pixels
		}
		g := base / 4
		for i, v := range indices {
			j := base + int(v)
			x, y := k%20*8+i%8, k/20*8+i/8
			c := rgbAt(src, x, y)
			l := lum(c)
			localEdge := 0
			if x > 0 {
				localEdge = max(localEdge, abs8(l-lum(rgbAt(src, x-1, y))))
			}
			if y > 0 {
				localEdge = max(localEdge, abs8(l-lum(rgbAt(src, x, y-1))))
			}
			w := 1 + min(3, localEdge/20)
			zone := 0
			if y-phase.Y >= splitAt[g] {
				zone = 1
			}
			sums[zone][j][0] += w * c[0]
			sums[zone][j][1] += w * c[1]
			sums[zone][j][2] += w * c[2]
			weight[zone][j] += w
		}
	}
	for zone := range 2 {
		for j, n := range weight[zone] {
			if n > 0 {
				f.palette[zone][j] = snapChannelColor((sums[zone][j][0]+n/2)/n, (sums[zone][j][1]+n/2)/n, (sums[zone][j][2]+n/2)/n, lcd)
			}
		}
	}
	for g := range 8 {
		if splitAt[g] >= 144 {
			copy(f.palette[1][4*g:4*g+4], f.palette[0][4*g:4*g+4])
		}
	}
}

func nativePCM(pcm []byte, n int) []byte {
	return nativePCMFor(pcm, n, false)
}

func nativePCMFor(pcm []byte, n int, exactSlots bool) []byte {
	src, silent := nativeCondition(pcm)
	if silent || len(src) == 0 {
		return bytes.Repeat([]byte{0x88}, n)
	}
	rs := nativeResampleSlots(src, 2*n, exactSlots)
	out := make([]byte, n)
	var err float64
	for i, v := range rs {
		u := 7.5 + 7.5*v - 0.65*err
		q := max(0, min(15, math.Round(u)))
		err = max(-0.5, min(0.5, q-u))
		x := byte(q)
		// After the latched sample CH3 reads index 1. Index 0 plays last.
		j := (i &^ 31) + (i+1)%32
		out[j/2] |= x << uint(4*(1-j%2))
	}
	return out
}

// NativeOptions enables bounded extra losses only on explicit request.
type NativeOptions struct {
	NearPalette, NearAudio, CH3Audio, V3, DMG, LCD, FitQuality bool
	Raster                                                     core.RasterMode
}

// BuildTVP encodes frames with the Tile Video Player (TVP) engine using cfg.
func BuildTVP(ctx context.Context, frames []image.Image, pcm []byte, fps float64, cfg core.ConvertConfig, fitQuality bool, progress func(int, int)) (Result, error) {
	ch3 := cfg.TVPAudio == core.TVPAudioCH3 || len(pcm) == 0
	opts := NativeOptions{
		V3:          true,
		DMG:         cfg.VideoCodec.IsDMG(),
		CH3Audio:    ch3,
		NearPalette: cfg.TVPNearPalette,
		NearAudio:   cfg.TVPNearAudio && ch3,
		LCD:         cfg.TVPLCD,
		FitQuality:  fitQuality && !cfg.VideoCodec.IsDMG(),
		Raster:      cfg.TVPRaster,
	}
	return opts.Build(ctx, frames, pcm, fps, cfg.Quality, cfg.MaxVideoMB, progress)
}

// BuildNative trains a tile dictionary, then packs complete frames and
// reserves the exact size of the contiguous CH3 stream before each commit.
func BuildNative(ctx context.Context, frames []image.Image, pcm []byte, fps float64, q, maxMB int, progress func(int, int)) (Result, error) {
	return (NativeOptions{}).Build(ctx, frames, pcm, fps, q, maxMB, progress)
}
func (opts NativeOptions) Build(ctx context.Context, frames []image.Image, pcm []byte, fps float64, q, maxMB int, progress func(int, int)) (Result, error) {
	if len(frames) == 0 || !(fps >= 1 && fps <= 60) || maxMB < 1 || maxMB > 8 {
		return Result{}, fmt.Errorf("invalid native video parameters")
	}
	if opts.DMG {
		return buildDMG(ctx, frames, pcm, fps, q, maxMB, progress)
	}
	var selected []image.Image
	var ticks, ends []int
	if opts.V3 && fps > gbFPSConst/2 {
		// Distribute the rounded duration across complete display slots.
		// Start at frame zero and never append a short extra tail.
		total := max(2, int(math.Round(float64(len(frames))*gbFPSConst/fps)))
		n := min(len(frames), total/2)
		for i := range n {
			start := int(int64(i) * int64(total) / int64(n))
			end := int(int64(i+1) * int64(total) / int64(n))
			selected = append(selected, frames[int(int64(start)*int64(len(frames))/int64(total))])
			ticks = append(ticks, end-start)
			ends = append(ends, int(int64(end)*int64(len(frames))/int64(total)))
		}
		return opts.buildTimed(ctx, selected, ticks, ends, len(frames), pcm, q, maxMB, progress)
	}
	units := 0
	for i, src := range frames {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		var next, refreshes int
		if opts.V3 {
			next = int(math.Round(float64(i+1) * gbFPSConst / fps))
			if i == len(frames)-1 {
				next = max(next, units+2)
			}
			if next-units < 2 {
				continue
			}
			refreshes = min(253, next-units)
			units += refreshes
		} else {
			next = int(float64(i+1) * gbFPSConst / 2 / fps)
			if i == len(frames)-1 {
				next = max(next, 1)
			}
			if next <= units {
				continue
			}
			refreshes = 2 * (next - units)
			units = next
		}
		selected = append(selected, src)
		ticks = append(ticks, refreshes)
		ends = append(ends, i+1)
	}
	ends[len(ends)-1] = len(frames)
	return opts.buildTimed(ctx, selected, ticks, ends, len(frames), pcm, q, maxMB, progress)
}

// BuildGIF encodes an animated GIF with variable frame delays using TVP (CGB or DMG).
func (opts NativeOptions) BuildGIF(ctx context.Context, frames []image.Image, delays []int, q, maxMB int, progress func(int, int)) (Result, error) {
	if len(frames) == 0 || maxMB < 1 || maxMB > 8 {
		return Result{}, fmt.Errorf("invalid native GIF parameters")
	}
	if opts.DMG {
		selected, ticks, ends := tvpGIFTimeline(frames, delays, 3, 254)
		return buildDMGTimed(ctx, selected, ticks, ends, len(frames), nil, 0, q, maxMB, progress)
	}
	selected, ticks, ends := tvpGIFTimeline(frames, delays, 2, 253)
	return opts.buildTimed(ctx, selected, ticks, ends, len(frames), nil, q, maxMB, progress)
}

func (opts NativeOptions) buildTimed(ctx context.Context, selected []image.Image, ticks, ends []int, totalFrames int, pcm []byte, q, maxMB int, progress func(int, int)) (Result, error) {
	e := newEncoder(0)
	r, g, b := make([]byte, gbPixels), make([]byte, gbPixels), make([]byte, gbPixels)
	pal := make([]encColor, 32)
	ref := make([]nativeFrame, 0, len(selected))
	var prevPal *[32][3]int
	for i, src := range selected {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		if src == nil || src.Bounds() != image.Rect(0, 0, 160, 144) {
			return Result{}, fmt.Errorf("native frame %d must be 160x144", i)
		}
		refreshes := ticks[i]
		f := nativeFrame{count: refreshes / 2, refreshes: refreshes}
		if opts.V3 {
			f.palette[0] = initTilePalettes(src, prevPal)
			prevPal = &f.palette[0]
		} else {
			loadFrame(src, r, g, b)
			buildSecondField(r, g, b)
			e.optimizePalette(i, r, g, b, pal)
			for j, c := range pal {
				f.palette[0][j] = [3]int{int(c.r), int(c.g), int(c.b)}
			}
			// Experimental seed for frames following a flat palette.
			flat := true
			for _, c := range f.palette[0] {
				if c != f.palette[0][0] {
					flat = false
					break
				}
			}
			if flat {
				c := f.palette[0][0]
				worst := 0
				for k := 0; k < 160*144; k++ {
					d := nativeError(int(r[k])-c[0], int(g[k])-c[1], int(b[k])-c[2])
					if d > worst {
						worst = d
						f.palette[0][1] = [3]int{int(gbvp3Snap[r[k]]), int(gbvp3Snap[g[k]]), int(gbvp3Snap[b[k]])}
					}
				}
			}
		}
		ref = append(ref, f)
		if progress != nil {
			progress(i+1, 3*len(selected))
		}
	}
	// A non-power-of-two CLI limit must still hold the padded cartridge.
	limit := 1 << 20
	for limit*2 <= maxMB<<20 {
		limit *= 2
	}
	player := nativePlayer
	if opts.V3 {
		if opts.CH3Audio {
			player = player3CH3
		} else {
			player = player3
		}
	}
	rom, _, _, n, usedQ, err := opts.packNativeQ(ctx, player, selected, ref, pcm, q, limit, progress, false)
	if err != nil {
		return Result{}, err
	}
	used := len(rom)
	rom = fixGBHeader(rom)
	return Result{ROM: rom, Used: used, FramesUsed: ends[n-1], FramesTotal: totalFrames, Banks: len(rom) / 16384, Quality: usedQ}, nil
}

func (opts NativeOptions) packNative(ctx context.Context, player []byte, frames []image.Image, ref []nativeFrame, pcm []byte, q, limit int, progress func(int, int), trace bool) ([]byte, int, []probeMap, int, error) {
	rom, used, maps, n, _, err := opts.packNativeQ(ctx, player, frames, ref, pcm, q, limit, progress, trace)
	return rom, used, maps, n, err
}

func (opts NativeOptions) packNativeQ(ctx context.Context, player []byte, frames []image.Image, ref []nativeFrame, pcm []byte, q, limit int, progress func(int, int), trace bool) ([]byte, int, []probeMap, int, int, error) {
	var wave *waveStream
	useDPCM := opts.V3 && !opts.CH3Audio
	vblankTiles := nativeVBlankTiles
	if opts.V3 && opts.CH3Audio {
		vblankTiles = nativeVBlankTilesCH3
	}
	maxTiles := vblankTiles + nativeStreamTiles
	cycleBudget := nativeDPCMCycleBudget
	if !opts.V3 || opts.CH3Audio {
		cycleBudget = nativeCH3CycleBudget
	}
	audioBytesPerTick := 64
	if useDPCM {
		audioBytesPerTick = nativeDPCMBytesPerTick
	}
	if len(pcm) > 0 {
		totalTicks := 0
		for _, f := range ref {
			totalTicks += f.ticks()
		}
		if useDPCM {
			wave = encodeNativeDPCM(pcm, totalTicks)
		} else {
			wave = encodeWave(nativePCMFor(pcm, totalTicks*64, opts.V3), opts.NearAudio)
		}
	}
	for i, src := range frames {
		if ctx.Err() != nil {
			return nil, 0, nil, 0, q, ctx.Err()
		}
		if progress != nil {
			progress(len(frames)+i, 3*len(frames))
		}
		// Only the grouping and subsequent fits depend on the previous frame.
		if i%32 == 0 {
			parallelCells(min(32, len(frames)-i), true, func(j int) {
				for range 3 {
					probePaletteLCD(frames[i+j], &ref[i+j], nil, nil, opts.LCD)
				}
			})
		}
		if i > 0 {
			groupQ := q
			if opts.FitQuality {
				groupQ = 0
			}
			ref[i].palette[0] = selectNativeGroups(src, ref[i-1].palette[0], ref[i].palette[0], groupQ, opts.LCD)
		}
		for range 2 {
			probePaletteLCD(src, &ref[i], nil, nil, opts.LCD)
		}
		for j := 0; j < 32; j += 4 {
			p := ref[i].palette[0][j : j+4]
			sort.SliceStable(p, func(a, b int) bool { return 3*p[a][0]+6*p[a][1]+p[a][2] < 3*p[b][0]+6*p[b][1]+p[b][2] })
		}
	}
	rom := bytes.Clone(player)
	rom[0x1ff6] = 2
	if opts.V3 {
		rom[0x1ff6] = 3
	}
	dict, codes := probeDictionary(ctx, frames, ref, rom, opts.LCD)
	if ctx.Err() != nil {
		return nil, 0, nil, 0, q, ctx.Err()
	}
	// Only the first 272 tiles are immutable. Never reference uninitialised
	// cache slots, including on the second pass through a looping ROM.
	dict = append(dict, make([]probeTile, 272-len(dict))...)
	// Use the measured stream position, including bank tails, to decide
	// how much extra detail is affordable. Leave headroom for the last scene.
	budget := limit - 16384
	if wave != nil {
		budget -= wave.layout(16384, len(wave.raw), nil) - 16384
	}
	perFrame := max(0, (budget-budget/32)/len(frames))
	for i, p := range dict {
		copy(rom[0x2000+16*i:], p[:])
	}
	copy(rom[0x134:], "MB NATIVE")
	var sequence []sequenceFrame
	if opts.V3 {
		var err error
		sequence, err = analyzeSequence(ctx, len(frames), func(i int) image.Image { return frames[i] })
		if err != nil {
			return nil, 0, nil, 0, q, err
		}
	}
	var complexity []int64
	var totalComp int64
	if opts.V3 && perFrame < 3072 {
		complexity = make([]int64, len(frames))
		for f := range frames {
			if ctx.Err() != nil {
				return nil, 0, nil, 0, q, ctx.Err()
			}
			if progress != nil {
				progress(2*len(frames)+(f+1)/2, 3*len(frames))
			}
			diff := sequence[f].motion
			complexity[f] = diff
			totalComp += diff
		}
	}
	var audioSize int
	var pictures []cgbPicture
	finish := func(rom []byte, used int, maps []probeMap, count int, err error) ([]byte, int, []probeMap, int, error) {
		if err != nil {
			return nil, 0, nil, 0, err
		}
		if opts.V3 {
			rom, used = repairCGB(ctx, rom, used, limit-audioSize, frames, ref, pictures, dict, codes, maps, sequence, opts.LCD, vblankTiles, cycleBudget)
			if err := ctx.Err(); err != nil {
				return nil, 0, nil, 0, err
			}
		}
		// Budget audio throughout the search, but write it only once,
		// after tile and raster decisions have fixed the video length.
		if audioSize > 0 && wave.dpcm && audioSize < len(wave.raw) {
			// Fade the actual loop boundary after the winning quality
			// pass has determined how much video fits.
			wave = encodeNativeDPCM(pcm, audioSize/nativeDPCMBytesPerTick)
		}
		if opts.V3 && len(pictures) > 0 {
			endAt := func(pos int) int {
				if audioSize == 0 {
					return pos
				}
				return wave.layout(pos, audioSize, nil)
			}
			capacity := min(limit, cartSize(endAt(len(rom))))
			rom, used = optimizeTileStream(ctx, rom, used, frames[:count], ref[:count], pictures, dict, codes, maps, sequence[:count], opts.LCD, vblankTiles, cycleBudget, func(pos int) bool { return endAt(pos) <= capacity })
			if err := ctx.Err(); err != nil {
				return nil, 0, nil, 0, err
			}
		}
		if audioSize > 0 {
			pos := len(rom)
			end := wave.layout(pos, audioSize, nil)
			rom = append(rom, make([]byte, end-pos)...)
			wave.layout(pos, audioSize, rom)
		}
		return rom, used, maps, count, nil
	}
	encode := func(ref []nativeFrame, curQ int, reportProgress bool) ([]byte, int, []probeMap, int, error) {
		pictures = nil
		baseLimit := max(8, min(80, 83-(11*curQ+1)/3))
		detailMax := min(maxTiles, baseLimit+24+nativeStreamTiles)
		rom := bytes.Clone(rom)
		variants := probeVariants(dict)
		n, audio := 0, 0
		used := 8192
		var phase image.Point
		var lastPal []byte
		var prev probeMap
		var prevFX nativeFX
		var prevShown [144][160][3]int
		var hasPrevShown bool
		var maps []probeMap
		var d probeCosts
		var cumComp int64
		for f, src := range frames {
			if ctx.Err() != nil {
				return nil, 0, nil, 0, ctx.Err()
			}
			if reportProgress && progress != nil {
				done := f + 1
				if complexity != nil {
					done = (f + 1 + len(frames)) / 2
				}
				progress(2*len(frames)+done, 3*len(frames))
			}
			if opts.V3 && sequence[f].cut {
				phase = image.Point{}
				hasPrevShown = false
			} else if opts.V3 && f > 0 {
				last := phase
				phase = scroll(frames[f-1], src, phase)
				if last == (image.Point{}) && phase == last && curQ > 0 && hasPrevShown {
					src = steady(src, frames[f-1], &prevShown, &sequence[f].hold)
				}
				src = shifted(src, phase)
			}
			// Compare with the palette actually displayed, after dictionary refit.
			if f > 0 && curQ > 0 && (!opts.V3 || !sequence[f].cut) {
				ref[f].palette[0] = selectNativeGroups(src, ref[f-1].palette[0], ref[f].palette[0], curQ, opts.LCD)
			}
			var cur probeMap
			type candidate struct {
				idx, base, gain, priority int
				tile                      probeTile
				flip                      byte
			}
			planned := f * perFrame
			if complexity != nil && totalComp > 0 {
				planned = int(int64(budget-budget/32) * cumComp / totalComp)
				cumComp += complexity[f]
			}
			credit := planned - (len(rom) - 16384)
			remFrames := max(1, len(frames)-f)
			remPerFrame := (budget - budget/32 - (len(rom) - 16384)) / remFrames
			spare := opts.V3 && (perFrame >= 2400 || remPerFrame >= 1650 || credit >= 8192)
			if complexity != nil && !spare && totalComp > 0 {
				avgComp := totalComp / int64(len(frames))
				if complexity[f] > avgComp*5/4 && credit >= 2048 && remPerFrame >= 1100 {
					spare = true
				}
			}
			evalPal := evalPalette(ref[f].palette[0], opts.LCD)
			maxSplits := 0
			var preWrites []rasterWrite
			ref[f].palette[1] = ref[f].palette[0]
			if opts.V3 {
				switch opts.Raster {
				case core.RasterOff:
					maxSplits = 0
				case core.RasterMax:
					if spare {
						maxSplits = 10
					} else {
						maxSplits = 6
					}
				default:
					switch {
					case spare || credit >= 2048 || perFrame >= 1650:
						maxSplits = 8
					case perFrame >= 1100:
						maxSplits = 3
					default:
						maxSplits = 1
					}
				}
				if maxSplits > 0 {
					preWrites = planFrameSplits(src, phase, &ref[f], maxSplits, opts.LCD, opts.CH3Audio)
				}
			}
			rowPal := buildRowPalettesWrites(ref[f].palette[0], preWrites, phase, opts.LCD)
			var pending [360]candidate
			parallelCells(360, opts.V3, func(k int) {
				var d probeCosts
				var mask probeTile
				var base int
				if opts.V3 {
					mask, base = d.fitRows(src, k, &rowPal, phase, true)
				} else {
					mask, base = d.fit(src, k, evalPal)
				}
				floor := 0
				for j := range 64 {
					floor += d[base+int(mask.pixel(j))][j]
				}
				idx := k/20*32 + k%20
				tolerance := nativeTolerance(src, k, curQ)
				weight, span := 100, 0
				if opts.V3 {
					weight, span = importance(src, k)
					tolerance = tolerance * 100 / weight
					if spare {
						tolerance = min(tolerance, curQ/4)
						if span >= 4 && span <= 32 {
							tolerance = 0
						}
					} else if credit > 0 && remPerFrame >= 1200 {
						tolerance /= 2
					}
				}
				persistent := 0
				if opts.V3 && phase == (image.Point{}) {
					persistent = int(sequence[f].hold[k])
					weight = weight * (100 + 6*persistent) / 100
				}
				pair, gain := d.choose(base, variants, prev[idx], f > 0 && (!opts.V3 || !sequence[f].cut), tolerance, floor)
				// Also try neighbouring references with their own subpalettes.
				// This recovers moving contours when the best free palette has a poor pattern.
				if f > 0 && gain > 0 {
					for _, off := range [...]int{-1, 1, -32, 32} {
						pos := idx + off
						if pos < 0 || pos >= len(prev) || pos%32 >= 20 {
							continue
						}
						p := prev[pos]
						b := int(p[1]&7) * 4
						if b == base {
							continue
						}
						v := &variants[4*(int(p[0])+int(p[1]&8)*32)+int(p[1]>>5)]
						score := -floor
						for j, c := range v.pixels {
							score += d[b+int(c)][j]
							if score >= gain {
								break
							}
						}
						if score < gain {
							pair, gain = p, score
						}
					}
				}
				cur[idx] = pair
				threshold := 50 + tolerance*22
				if spare {
					threshold = 3 + tolerance*3
					threshold = weakContourThreshold(span, threshold)
				} else if opts.V3 && credit > 0 && remPerFrame >= 1200 {
					threshold = weakContourThreshold(span, 20+tolerance*12)
				}
				if spare && gain > 0 && gain <= 64*3*threshold {
					// A single missing line can matter more than the mean error.
					for j, x := range pattern(variants, pair).pixels {
						if d[4*int(pair[1]&7)+int(x)][j]-d[base+int(mask.pixel(j))][j] > 256 {
							threshold = 0
							break
						}
					}
				}
				if gain > 64*3*threshold/(1+persistent) {
					t, flip := mask.oriented()
					// With ample ROM the bottleneck is VRAM uploads. A
					// compressed blank and a detailed tile both use one slot.
					price := 16
					if !opts.V3 || remPerFrame < 3072 {
						_, encoded, _ := codes.best(t)
						price = len(encoded)
						if pair == prev[idx] {
							price += 2
						}
					}
					priority := int(int64(gain) * 64 / int64(2+price))
					if opts.V3 {
						// Prefer a recovered silhouette over another small
						// improvement to a high-contrast textured cell.
						sum, squares, saved, maxPixErr := 0, 0, 0, 0
						for i, x := range pattern(variants, pair).pixels {
							ty := min(143, k/20*8+i/8)
							y := lum(rgbAt(src, k%20*8+i%8, k/20*8+i/8))
							a := y - lum(rowPal[ty][4*int(pair[1]&7)+int(x)])
							b := y - lum(rowPal[ty][base+int(mask.pixel(i))])
							sum += y
							squares += y * y
							diff := a*a - b*b
							saved += diff
							if diff > maxPixErr {
								maxPixErr = diff
							}
						}
						variance := (squares - sum*sum/64) / 64
						priority = int(int64(max(gain/2, gain+2*saved)) * 16384 * 64 / int64((16384+variance)*(2+price)))
						priority = priority * (100 + min(80, maxPixErr/25)) / 100
					}
					pending[k] = candidate{idx, base, gain, priority * weight / 100, t, flip}
				}
			})
			var candidates []candidate
			for _, c := range pending {
				if c.gain > 0 {
					candidates = append(candidates, c)
				}
			}
			sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].priority > candidates[j].priority })
			// A busy frame can spend savings from earlier frames. Rank the
			// additional slots by the error still visible at the normal cutoff.
			tileLimit := baseLimit
			if len(candidates) > baseLimit {
				tileLimit = detailLimit(baseLimit, curQ, credit, candidates[baseLimit].gain)
			}
			if spare {
				tileLimit = detailMax
			}
			if debt := -credit; debt > 0 {
				if complexity != nil && perFrame < 3072 {
					tileLimit = max(4, tileLimit-debt/256)
				} else if debt > 32768 {
					tileLimit = max(0, tileLimit-(debt-32768)/512)
				}
			}
			var free earlySlots
			if opts.V3 {
				if f > 0 {
					free = availableSlots(&prev, &prevFX)
				}
				available := free.capacityWith(len(variants)/4, vblankTiles)
				tileLimit = min(tileLimit, available)
			}
			var updates []probeTile
			var assigned [576]bool
			entries := map[probeTile]int{}
			for _, c := range candidates {
				id, ok := entries[c.tile]
				if !ok {
					if len(updates) >= tileLimit {
						continue
					}
					id = len(updates)
					entries[c.tile] = id
					updates = append(updates, c.tile)
				}
				assigned[c.idx] = true
				cur[c.idx] = [2]byte{} // chosen below, after selecting a cache range
			}
			if opts.V3 && f+1 < len(frames) && len(updates) < tileLimit && credit >= 0 {
				updates = free.preloadWith(frames[f+1], evalPalette(ref[f+1].palette[0], opts.LCD), variants, &cur, updates, min(48, tileLimit-len(updates)), vblankTiles)
			}
			cursor := 272
			if len(updates) > 0 {
				if opts.V3 {
					cursor = free.slotWith(&cur, len(variants)/4, len(updates), vblankTiles)
				} else {
					cursor = detailSlot(&cur, len(variants)/4, len(updates))
				}
				for _, c := range candidates {
					if offset, ok := entries[c.tile]; ok {
						cur[c.idx] = [2]byte{byte(cursor + offset), 8 + byte(c.base/4) + c.flip}
					}
				}
				add := probeVariants(updates)
				for j := range add {
					add[j].entry[0] += byte(cursor)
					add[j].entry[1] |= 8
				}
				if cursor*4 == len(variants) {
					variants = append(variants, add...)
				} else {
					if 4*(cursor+len(updates)) > len(variants) {
						variants = append(variants, make([]probeVariant, 4*(cursor+len(updates))-len(variants))...)
					}
					copy(variants[cursor*4:], add)
					// Any existing references to evicted slots must be reassigned.
					for k := range 360 {
						idx := k/20*32 + k%20
						pair := cur[idx]
						id := 256 + int(pair[0])
						if pair[1]&8 == 0 || id < cursor || id >= cursor+len(updates) {
							continue
						}
						if assigned[idx] {
							continue
						}
						var base int
						if opts.V3 {
							_, base = d.fitRows(src, k, &rowPal, phase, false)
						} else {
							_, base = d.fit(src, k, evalPal)
						}
						cur[idx], _ = d.choose(base, variants, prev[idx], false, curQ, 0)
					}
				}
			}
			if opts.V3 {
				probePaletteWrites(src, phase, &ref[f], &cur, variants, preWrites, opts.LCD)
				refineWrites(src, phase, &ref[f], &cur, variants, preWrites, opts.LCD)
				harmonizePaletteWrites(src, phase, &ref[f], &cur, variants, preWrites, opts.LCD)
				if len(entries) > 0 {
					rowPal = buildRowPalettesWrites(ref[f].palette[0], preWrites, phase, opts.LCD)
					retuneTilesRows(src, &rowPal, &cur, variants, cursor, updates[:len(entries)])
				}
			} else {
				probePaletteLCD(src, &ref[f], &cur, variants, opts.LCD)
			}
			if opts.NearPalette && f > 0 && !opts.V3 {
				holdNearColors(&ref[f], &ref[f-1])
			}
			var fx nativeFX
			var writes []rasterWrite
			var prevSrc image.Image
			var prevShownPtr *[144][160][3]int
			if f > 0 {
				prevSrc = frames[f-1]
			}
			if hasPrevShown {
				prevShownPtr = &prevShown
			}
			if opts.V3 {
				effMax := maxSplits
				if opts.Raster == core.RasterMax {
					effMax = 12
				} else if opts.Raster == core.RasterAuto && (spare || credit >= 2048 || perFrame >= 1650) {
					effMax = 10
				}
				fx, writes = effects(src, prevSrc, prevShownPtr, phase, &ref[f], &cur, variants, preWrites, effMax, opts.LCD, opts.CH3Audio, cursor, updates[:len(entries)])
				if opts.NearPalette && f > 0 && !sequence[f].cut {
					for j, c := range ref[f].palette[0] {
						prev := ref[f-1].palette[0][j]
						if abs8((c[0]>>3)-(prev[0]>>3)) <= 1 && abs8((c[1]>>3)-(prev[1]>>3)) <= 1 && abs8((c[2]>>3)-(prev[2]>>3)) <= 1 {
							ref[f].palette[0][j] = prev
						}
					}
				}
			}
			pkt := probePacket(&ref[f], &prev, &cur, f == 0)
			pal := pkt[1:65]
			pkt, _ = compactNative(pkt, lastPal, &prev, &cur)
			lastPal = pal
			if len(updates) > 0 {
				count, payload := codes.encodeBudget(updates, cycleBudget)
				pkt = append(pkt[:len(pkt)-1], 64, count, byte((cursor-256)>>4), byte(cursor<<4))
				pkt = append(pkt, payload...)
			}
			if opts.V3 {
				odd := ref[f].ticks()&1 != 0
				fxBytes := serializeFXV3(&fx, writes, odd)
				// Finalize extra colours before recording the displayed frame.
				// In tight streams spend only earned credit. Do not cross a
				// bank boundary just to add an optional raster write.
				if opts.Raster != core.RasterOff && len(writes) < 12 && (remPerFrame >= 2400 || credit > 0 || remFrames == 1) {
					choices := extraColorsWrites(frames[f], prevSrc, prevShownPtr, &cur, variants, &fx, ref[f].palette[0], writes, opts.LCD, opts.CH3Audio)
					base := len(pkt) + len(fxBytes) + 1
					pos := len(rom)
					if pos%16384+base > 16384 {
						pos += 16384 - pos%16384
					}
					room := min(16384-pos%16384-base, limit-pos-base)
					if wave != nil {
						room = min(room, limit-pos-base-audio-audioBytesPerTick*ref[f].ticks())
					}
					if remPerFrame < 2400 && remFrames > 1 {
						room = min(room, credit/4)
					}
					if take := min(len(choices), room/9); take > 0 {
						for _, choice := range choices[:take] {
							writes = append(writes, choice.write)
						}
						fxBytes = serializeFXV3(&fx, writes, odd)
					}
				}
				pkt = append(append([]byte{pkt[0]}, fxBytes...), pkt[1:]...)
			}
			pad := 0
			if len(rom)%16384+len(pkt)+1 > 16384 {
				pad = 16384 - len(rom)%16384
			}
			end := len(rom) + pad + len(pkt) + 1
			if len(pcm) > 0 {
				end = wave.layout(end, audio+audioBytesPerTick*ref[f].ticks(), nil)
			}
			if end > limit {
				break
			}
			n++
			if len(pcm) > 0 {
				audio += audioBytesPerTick * ref[f].ticks()
			}
			if pad > 0 {
				rom = append(rom, bytes.Repeat([]byte{255}, 16384-len(rom)%16384)...)
				used++
			}
			if opts.V3 {
				pictures = append(pictures, cgbPicture{cur, fx, writes, cursor, updates})
				prevShown = renderNativeScreen(&cur, variants, &fx, writes, ref[f].palette[0])
				if opts.LCD {
					for y := range prevShown {
						for x, c := range prevShown[y] {
							prevShown[y][x] = cgbDisplayColor(c)
						}
					}
				}
				hasPrevShown = true
			}
			rom = append(rom, pkt...)
			used += len(pkt)
			prev, prevFX = cur, fx
			if trace {
				maps = append(maps, cur)
			}
		}

		if n == 0 {
			return nil, 0, nil, 0, fmt.Errorf("no native frames fit")
		}
		rom = append(rom, 0)
		audioSize = audio
		return rom, used + 1, maps, n, nil
	}
	seed := append([]nativeFrame(nil), ref...)
	startQ := q
	if opts.FitQuality {
		startQ = 0
	}
	bestROM, bestUsed, bestMaps, bestN, err := encode(ref, startQ, true)
	if err != nil {
		return nil, 0, nil, 0, startQ, err
	}
	usedQ := startQ
	if opts.FitQuality && bestN < len(frames) {
		bestAudio := audioSize
		bestPictures := pictures
		tryEncode := func(tryQ int) ([]byte, int, []probeMap, int, []nativeFrame, error) {
			tryRef := append([]nativeFrame(nil), seed...)
			r2, u2, m2, n2, err2 := encode(tryRef, tryQ, false)
			return r2, u2, m2, n2, tryRef, err2
		}
		saveBest := func(tryQ int, r2 []byte, u2 int, m2 []probeMap, n2 int, tryRef []nativeFrame) {
			bestROM, bestUsed, bestMaps, bestN, usedQ = r2, u2, m2, n2, tryQ
			bestAudio = audioSize
			bestPictures = pictures
			copy(ref, tryRef)
		}
		if r31, u31, m31, n31, ref31, err31 := tryEncode(31); err31 != nil {
			return nil, 0, nil, 0, usedQ, err31
		} else {
			if n31 > bestN {
				saveBest(31, r31, u31, m31, n31, ref31)
			}
			if n31 == len(frames) {
				for lo, hi := 1, 30; lo <= hi; {
					if ctx.Err() != nil {
						return nil, 0, nil, 0, usedQ, ctx.Err()
					}
					mid := (lo + hi) / 2
					r2, u2, m2, n2, tryRef, err2 := tryEncode(mid)
					if err2 != nil {
						return nil, 0, nil, 0, usedQ, err2
					}
					if n2 == len(frames) {
						saveBest(mid, r2, u2, m2, n2, tryRef)
						hi = mid - 1
					} else {
						lo = mid + 1
					}
				}
			}
		}
		audioSize = bestAudio
		pictures = bestPictures
	}
	resROM, resUsed, resMaps, resN, resErr := finish(bestROM, bestUsed, bestMaps, bestN, ctx.Err())
	if err := ctx.Err(); err != nil {
		return nil, 0, nil, 0, usedQ, err
	}
	return resROM, resUsed, resMaps, resN, usedQ, resErr
}

// detailSlot finds the least referenced contiguous range in VRAM bank 1.
// Unused slots win ties. Only extend the initialized prefix contiguously,
// so a loop restart never exposes data left over from the previous pass.
func detailSlot(cur *probeMap, loaded, n int) int {
	return (*earlySlots)(nil).slot(cur, loaded, n)
}

func (free *earlySlots) slot(cur *probeMap, loaded, n int) int {
	return free.slotWith(cur, loaded, n, nativeVBlankTiles)
}

func (free *earlySlots) slotWith(cur *probeMap, loaded, n, vblank int) int {
	var refs [512]int
	for _, p := range cur {
		if p[1]&8 != 0 {
			refs[256+int(p[0])]++
		}
	}
	start := min(loaded, 512-n)
	best, cost, score := start, len(cur)+1, 0
	for _, v := range refs[start : start+n] {
		score += v
	}
	for i := start; i >= 272 && cost > 0; i-- {
		if i < start {
			score += refs[i] - refs[i+n]
		}
		if free != nil && n > vblank+free[i] {
			continue
		}
		if score < cost {
			best, cost = i, score
		}
	}
	return best
}

// The extra slots are reserved for high-error misses. A 32 KiB credit
// window smooths changes in the budget around scene cuts.
func detailLimit(base, q, credit, gain int) int {
	extra := min(96-base, max(0, 32-2*q))
	if q == 0 {
		return 96
	}
	demand := min(extra, max(0, (gain/(64*3)-180)/24))
	allowance := max(0, min(extra, extra/4+credit/2048))
	return base + min(demand, allowance)
}

// Compare against the last reconstructed colour, never an unbounded chain
// of small deltas from unquantized inputs.
func holdNearColors(cur, old *nativeFrame) {
	for i, c := range cur.palette[0] {
		prev := old.palette[0][i]
		if abs8((c[0]>>3)-(prev[0]>>3)) <= 1 && abs8((c[1]>>3)-(prev[1]>>3)) <= 1 && abs8((c[2]>>3)-(prev[2]>>3)) <= 1 {
			cur.palette[0][i] = prev
		}
	}
	cur.palette[1] = cur.palette[0]
}

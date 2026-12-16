package video

import (
	"bytes"
	"context"
	"image"
)

type cgbPicture struct {
	cells  probeMap
	fx     nativeFX
	writes []rasterWrite
	cursor int
	tiles  []probeTile
}

// Work backwards from the last read. A cached pattern may be used many
// frames after its upload, including by sprites and the scrolled border.
func cgbDead(pics []cgbPicture) [][512]bool {
	dead := make([][512]bool, len(pics))
	var live [512]bool
	for i := len(pics) - 1; i >= 0; i-- {
		p := &pics[i]
		free := availableSlots(&p.cells, &p.fx)
		for id := 272; id < 512; id++ {
			live[id] = live[id] || free[id] == 0
			dead[i][id] = !live[id]
		}
		clear(live[p.cursor : p.cursor+len(p.tiles)])
	}
	return dead
}

func cgbSpare(pics, revised []cgbPicture, i int, dead *[512]bool, vblankTiles int) []int {
	p := &pics[i]
	last := min(512, p.cursor+vblankTiles)
	if i > 0 {
		prev := &pics[i-1]
		a := availableSlots(&prev.cells, &prev.fx)
		b := availableSlots(&revised[i-1].cells, &prev.fx)
		last = min(512, p.cursor+vblankTiles+min(a[p.cursor], b[p.cursor]))
	}
	var slots []int
	for id := p.cursor; id < last; id++ {
		ok := dead[id]
		if i+1 < len(pics) {
			next := &pics[i+1]
			if id >= next.cursor && id < next.cursor+len(next.tiles)-vblankTiles {
				ok = false
			}
		}
		if ok {
			slots = append(slots, id)
		} else if id >= p.cursor+len(p.tiles) {
			break
		}
	}
	return slots
}

func cgbGrid(grid *repairGrid, src, old image.Image, shown *[144][160][3]int, pic *cgbPicture, top [32][3]int, v []probeVariant, lcd bool) {
	fx := &pic.fx
	sx, sy := int(fx.sx&7), int(fx.sy)
	rows := buildRowPalettesWrites(top, pic.writes, image.Pt(sx, sy), lcd)
	for k := range grid {
		c := &grid[k]
		*c = repairCell{n: 1}
		p := pic.cells[k/20*32+k%20]
		x0, y0 := k%20*8-sx, k/20*8-sy
		locked := x0 < 0 || y0 < 0
		for i := range fx.objCount {
			o := fx.objs[i]
			if abs8(int(o[1])-8-x0) < 8 && abs8(int(o[0])-16-y0) < 8 {
				locked = true
			}
		}
		var d probeCosts
		for j := range 64 {
			x, y := max(0, x0+j%8), max(0, y0+j/8)
			a := rgbAt(src, x, y)
			c.target[j] = byte(lum(a))
			still := false
			if old != nil {
				b := rgbAt(old, x, y)
				still = abs8(a[0]-b[0])+abs8(a[1]-b[1])+abs8(a[2]-b[2]) <= 6
			}
			for idx, b := range rows[k/20*8+j/8] {
				dl := int(c.target[j]) - lum(b)
				d[idx][j] = dist3(a, b) + 2*dl*dl
				if still {
					d[idx][j] += dist3(shown[y][x], b) / 2
				}
			}
		}
		evaluate := func(pair [2]byte, tile *probeTile) repairOption {
			o := repairOption{pair: pair}
			base := 4 * int(pair[1]&7)
			for j := range 64 {
				var px byte
				if tile == nil {
					px = pattern(v, pair).pixels[j]
				} else {
					px = tile.pixel(j)
				}
				id := base + int(px)
				o.cost += d[id][j]
				o.residual[j] = int16(lum(rows[k/20*8+j/8][id]) - int(c.target[j]))
			}
			return o
		}
		c.options[0] = evaluate(p, nil)
		if locked || c.options[0].cost < 512 {
			continue
		}
		mask, base := d.bestMask()
		exact := evaluate([2]byte{0, 8 + byte(base/4)}, &mask)
		if exact.cost+128 >= c.options[0].cost {
			continue
		}
		// Static references cannot collide with next frame's early upload.
		alt, _ := d.choose(base, v[:272*4], p, false, 0, exact.cost)
		if alt != p {
			option := evaluate(alt, nil)
			if option.cost < c.options[0].cost+512 {
				c.options[c.n] = option
				c.n++
			}
		}
		exact.upload, exact.tile = true, mask
		exact.cost += 192
		c.options[c.n] = exact
		c.n++
	}
}

func repairCGB(ctx context.Context, rom []byte, used, limit int, frames []image.Image, ref []nativeFrame, pics []cgbPicture, dict []probeTile, codes *rowCodes, maps []probeMap, seq []sequenceFrame, lcd bool, vblankTiles, cycleBudget int) ([]byte, int) {
	if len(pics) == 0 {
		return rom, used
	}
	dead := cgbDead(pics)
	revised := append([]cgbPicture(nil), pics...)
	gains := make([]int64, len(pics))
	v := make([]probeVariant, 512*4)
	copy(v, probeVariants(dict))
	var grid repairGrid
	var shown [144][160][3]int
	for i := range pics {
		if ctx.Err() != nil {
			return rom, used
		}
		p := &pics[i]
		copy(v[p.cursor*4:], probeVariants(p.tiles))
		var old image.Image
		if i > 0 && !seq[i].cut {
			old = frames[i-1]
		}
		cgbGrid(&grid, frames[i], old, &shown, p, ref[i].palette[0], v, lcd)
		shown = renderNativeScreen(&p.cells, v, &p.fx, p.writes, ref[i].palette[0])
		if lcd {
			for y := range shown {
				for x, a := range shown[y] {
					shown[y][x] = cgbDisplayColor(a)
				}
			}
		}
		slots := cgbSpare(pics, revised, i, &dead[i], vblankTiles)
		gains[i] = grid.solve(len(slots))
		if gains[i] == 0 {
			continue
		}
		q := &revised[i]
		q.tiles = append([]probeTile(nil), p.tiles...)
		uploaded := make(map[probeTile]int)
		for k := range grid {
			c := &grid[k]
			if c.pick == 0 {
				continue
			}
			o := c.options[c.pick]
			if o.upload {
				tile, flip := o.tile.oriented()
				id, ok := uploaded[tile]
				if !ok {
					id = slots[0]
					slots = slots[1:]
					uploaded[tile] = id
					if id-q.cursor == len(q.tiles) {
						q.tiles = append(q.tiles, tile)
					} else {
						q.tiles[id-q.cursor] = tile
					}
				}
				o.pair[0] = byte(id)
				o.pair[1] = 8 + (o.pair[1] & 7) + flip
			}
			q.cells[k/20*32+k%20] = o.pair
		}
	}
	// Keep the exact accepted stream for the look-ahead pass. Trial
	// repairs that did not fit must never become VRAM dependencies.
	accepted := append([]cgbPicture(nil), pics...)
	fitRepairs(gains, func(active []bool) bool {
		out := bytes.Clone(rom[:16384])
		size := 8192
		var prev probeMap
		var pal []byte
		for i := range pics {
			if ctx.Err() != nil {
				return true
			}
			p := &pics[i]
			if active[i] {
				p = &revised[i]
			}
			raw := probePacket(&ref[i], &prev, &p.cells, i == 0)
			pkt, _ := compactNative(raw, pal, &prev, &p.cells)
			pal = raw[1:65]
			if len(p.tiles) > 0 {
				count, data := codes.encodeBudget(p.tiles, cycleBudget)
				pkt = append(pkt[:len(pkt)-1], 64, count, byte((p.cursor-256)>>4), byte(p.cursor<<4))
				pkt = append(pkt, data...)
			}
			fx := serializeFXV3(&p.fx, p.writes, ref[i].ticks()&1 != 0)
			n := len(pkt) + len(fx)
			if len(out)%16384+n+1 > 16384 {
				out = append(out, bytes.Repeat([]byte{255}, 16384-len(out)%16384)...)
				size++
			}
			if len(out)+n+1 > limit {
				return false
			}
			out = append(out, pkt[0])
			out = append(out, fx...)
			out = append(out, pkt[1:]...)
			size += n
			prev = p.cells
		}
		rom, used = append(out, 0), size+1
		for i, ok := range active {
			if ok {
				accepted[i] = revised[i]
			}
		}
		for i := range maps {
			if active[i] {
				maps[i] = revised[i].cells
			}
		}
		return true
	})
	copy(pics, accepted)
	return rom, used
}

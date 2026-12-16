package video

import (
	"bytes"
	"context"
	"image"
)

// Private slots survive until the next upload to the same page. Shared
// slots can be read from either map, including the loop's first picture.
func dmgDead(pics []dmgImage) [][256]bool {
	dead := make([][256]bool, len(pics))
	var pages [2][128]bool
	var common [128]bool
	for _, id := range pics[0].ids {
		if id >= 128 {
			common[id-128] = true
		}
	}
	for i := len(pics) - 1; i >= 0; i-- {
		p := &pics[i]
		page := &pages[i%2]
		for _, id := range p.ids {
			if id < 128 {
				page[id] = true
			} else {
				common[id-128] = true
			}
		}
		for j := range 128 {
			dead[i][j] = !page[j]
			dead[i][128+j] = !common[j]
		}
		clear(page[:len(p.tiles)/16])
		for _, u := range p.uploads {
			common[u.slot] = false
		}
	}
	return dead
}

func dmgSpare(pics, revised []dmgImage, i, ticks, fixed int, dead *[256]bool) []byte {
	p := &pics[i]
	var slots []byte
	for j := range 128 {
		if dead[j] {
			slots = append(slots, byte(j))
		} else if j >= len(p.tiles)/16 {
			break
		}
	}
	remaining := dmgSharedCapacity(ticks) - len(p.uploads)
	if remaining <= 0 {
		return slots
	}
	blocked := [256]bool{}
	for _, id := range pics[i-1].ids {
		blocked[id] = true
	}
	for _, id := range revised[i-1].ids {
		blocked[id] = true
	}
	for _, u := range p.uploads {
		blocked[128+u.slot] = true
	}
	// The next packet uploads these slots while this picture is visible.
	for _, u := range pics[(i+1)%len(pics)].uploads {
		blocked[128+u.slot] = true
	}
	for j := 128 + fixed; j < 256 && remaining > 0; j++ {
		if dead[j] && !blocked[j] {
			slots = append(slots, byte(j))
			remaining--
		}
	}
	return slots
}

func dmgGrid(grid *repairGrid, src, old image.Image, shown *[144][160]byte, frame *dmgFrame, pic *dmgImage, patterns *[256]dmgPattern) {
	var active [256]bool
	for _, id := range pic.ids {
		active[id] = true
	}
	for k, id := range pic.ids {
		c := &grid[k]
		*c = repairCell{n: 1}
		ref := frame.refs[k]
		want := patterns[id]
		if ref >= 0 {
			want = dmgPlanes(frame.tiles[ref])
		}
		var costs [64][4]int
		for j := range 64 {
			x, y := k%20*8+j%8, k/20*8+j/8
			l := lum(rgbAt(src, x, y))
			c.target[j] = byte(l)
			still := old != nil && abs8(l-lum(rgbAt(old, x, y))) <= 6
			for s := range 4 {
				diff := s - want.shade(j)
				err := 255 - 85*s - l
				costs[j][s] = diff*diff*85*85 + err*err/2
				if still {
					delta := s - int(shown[y][x])
					costs[j][s] += delta * delta * 2400
				}
			}
		}
		eval := func(p dmgPattern, idx byte) repairOption {
			o := repairOption{pair: [2]byte{idx, 0}}
			for j := range 64 {
				s := p.shade(j)
				o.residual[j] = int16(255 - 85*s - int(c.target[j]))
				o.cost += costs[j][s]
			}
			return o
		}
		c.options[0] = eval(patterns[id], id)
		if want == patterns[id] {
			continue
		}
		// Limit alternatives to patterns already displayed. This keeps
		// both the original and the repaired cache timelines valid.
		best := c.options[0].cost + 85*85
		distance := patterns[id].distance(want)
		for idx, ok := range active {
			if !ok || idx == int(id) || patterns[idx].distance(want) > distance+2 {
				continue
			}
			o := eval(patterns[idx], byte(idx))
			if o.cost < best {
				best = o.cost
				c.options[1] = o
				c.n = 2
			}
		}
		o := eval(want, 0)
		o.upload, o.tile = true, frame.tiles[ref]
		c.options[c.n] = o
		c.n++
	}
}

func repairDMG(ctx context.Context, rom []byte, limit, fixed int, pics []dmgImage, frames []dmgFrame, frameAt func(int) image.Image, boundary func(int) int, cuts []bool, wave []byte) ([]byte, error) {
	if len(pics) == 0 {
		return rom, ctx.Err()
	}
	dead := dmgDead(pics)
	revised := append([]dmgImage(nil), pics...)
	gains := make([]int64, len(pics))
	var pages [2][128]dmgPattern
	var patterns [256]dmgPattern
	for j := range 128 {
		patterns[128+j] = dmgPlanes(probeTile(rom[0x2000+16*j:][:16]))
	}
	var grid repairGrid
	var shown [144][160]byte
	for i := range pics {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := &pics[i]
		page := &pages[i%2]
		for j := range len(p.tiles) / 16 {
			page[j] = dmgPlanes(probeTile(p.tiles[16*j:][:16]))
		}
		copy(patterns[:128], page[:])
		for _, u := range p.uploads {
			patterns[128+u.slot] = dmgPlanes(u.data)
		}
		if i > 0 {
			var old image.Image
			if !cuts[i] {
				old = frameAt(i - 1)
			}
			dmgGrid(&grid, frameAt(i), old, &shown, &frames[i], p, &patterns)
			slots := dmgSpare(pics, revised, i, boundary(i)-boundary(i-1), fixed, &dead[i])
			gains[i] = grid.solve(len(slots))
			if gains[i] > 0 {
				q := &revised[i]
				q.tiles = bytes.Clone(p.tiles)
				q.uploads = append([]dmgUpload(nil), p.uploads...)
				for k := range grid {
					c := &grid[k]
					if c.pick == 0 {
						continue
					}
					o := c.options[c.pick]
					id := o.pair[0]
					if o.upload {
						id, slots = slots[0], slots[1:]
						if id >= 128 {
							q.uploads = append(q.uploads, dmgUpload{id - 128, o.tile})
						} else if at := int(id) * 16; at == len(q.tiles) {
							q.tiles = append(q.tiles, o.tile[:]...)
						} else {
							copy(q.tiles[at:], o.tile[:])
						}
					}
					q.ids[k] = id
				}
			}
		}
		shown = dmgReconstruct(p, patterns[128:], page[:])
	}
	fitRepairs(gains, func(active []bool) bool {
		out := bytes.Clone(rom[:16384])
		previous := [2][360]byte{pics[0].ids, {}}
		for i := 1; i <= len(pics); i++ {
			if ctx.Err() != nil {
				return true
			}
			index := i % len(pics)
			p := &pics[index]
			if active[index] {
				p = &revised[index]
			}
			var prev *[360]byte
			if i >= 2 && index != 0 {
				prev = &previous[i%2]
			}
			a, b := boundary(i-1), boundary(i)
			var sound []byte
			if wave != nil {
				sound = wave[64*a : 64*b]
			}
			out = dmgAppend(out, p.packetWithPrev(b-a, sound, prev))
			if len(out) >= limit {
				return false
			}
			previous[i%2] = p.ids
		}
		rom = append(out, 0)
		return true
	})
	return rom, ctx.Err()
}

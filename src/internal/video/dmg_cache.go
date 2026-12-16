package video

// The first three refreshes upload a private page and its map. Subsequent
// chunks can write arbitrary slots in $8800-$8fff outside the visible map.
var dmgSharedChunk = [4]int{15, 15, 15, 13}

type dmgUpload struct {
	slot byte
	data probeTile
}

func dmgSharedCapacity(ticks int) int {
	return max(0, ticks-3) * 58
}

type dmgCachePlan struct {
	private, extra int
	overhead, end  int
}

func (p dmgCachePlan) packetSize(ticks int) int {
	return 1 + ticks*p.overhead + 360 + 16*p.private + 17*min(p.extra, dmgSharedCapacity(ticks))
}

// Reserve full maps, PCM and bank markers before enabling extra uploads.
// When ROM space is tight, trade part of the private upload for entries
// reusable by both pages. Otherwise keep the original private-only plan.
func dmgCacheBudget(n, total int, boundary func(int) int, limit int, sound bool) dmgCachePlan {
	maxTicks, usable := 0, 0
	for i := range n {
		ticks := boundary(i+1) - boundary(i)
		maxTicks = max(maxTicks, ticks)
		if ticks >= 4 {
			usable++
		}
	}
	// 15 fps mixes three- and four-refresh packets. Capacity is enforced
	// per packet. Keep the static dictionary if most packets cannot
	// refresh it (e.g. just one spare refresh from rounding at 24 fps).
	if n < 2 || total <= 3*n || usable*2 < n {
		return dmgCachePlan{}
	}
	plan := dmgCachePlan{private: 128, overhead: 4, end: 16384}
	if sound {
		plan.overhead += 64
	}
	fits := func(extra int) bool {
		plan.extra = extra
		pos := plan.end
		for i := range n {
			ticks := boundary(i+1) - boundary(i)
			size := plan.packetSize(ticks)
			pos += dmgPadding(pos, size) + size
			if pos >= limit {
				return false
			}
		}
		return true
	}
	// Reserve at least 16 shared writes. With a tight cap 108 private
	// tiles leave enough room for those writes within 128 tiles' bytes.
	if !fits(16) {
		plan.private = 108
		if !fits(16) {
			return dmgCachePlan{}
		}
	}
	lo, hi := 16, min(112, dmgSharedCapacity(maxTicks))
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if fits(mid) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	plan.extra = lo
	return plan
}

// Reinvest earlier savings only up to the reserved end of this packet.
// If the packet crosses a bank boundary the original reservation still
// fits by construction. Do not spend padding needed for the bank marker.
func (p *dmgCachePlan) allowance(pos, ticks int) (int, int) {
	size := p.packetSize(ticks)
	p.end += dmgPadding(p.end, size) + size
	available := min(p.end-pos, 16383-pos%16384)
	credit := max(0, available-size)
	private := min(128, p.private+credit/16)
	credit -= 16 * (private - p.private)
	return private, min(dmgSharedCapacity(ticks), p.extra+credit/17)
}

// Only the permanent prefix is assumed valid after a loop restart.
// All other slots become addressable in order of their first upload.
type dmgCache struct {
	fixed, limit int
	patterns     []dmgPattern
	raw          [128]probeTile
	common       map[probeTile]int16
}

// Keep the initial picture's uploads at the high end of shared VRAM.
// ROM0 initializes them at boot. Free that range for the loop packet
// by excluding it from the very last picture.
func (c *dmgCache) restrict(limit int) {
	c.limit = limit
	for j := limit; j < len(c.patterns); j++ {
		delete(c.common, c.raw[j])
	}
	if len(c.patterns) > limit {
		c.patterns = c.patterns[:limit]
	}
}

func (c *dmgCache) fit(frame *dmgFrame, prev []dmgPattern, visible *[360]byte, q, private, extra int) (dmgImage, []dmgPattern) {
	var locked [128]bool
	for _, id := range visible {
		if id >= 128 {
			locked[id-128] = true
		}
	}
	for _, ref := range frame.refs {
		if ref < 0 {
			locked[int(^ref)-128] = true
		}
	}
	// Fit private uploads against all non-evictable tiles, including
	// patterns still on screen. Convert compact fit IDs back to VRAM IDs.
	var pool [128]dmgPattern
	var slot [128]byte
	n := 0
	for j, p := range c.patterns {
		if j < c.fixed || locked[j] {
			pool[n], slot[n] = p, byte(128+j)
			n++
		}
	}
	pic, page := dmgFitWithPrev(frame, pool[:n], prev, q, private)
	for k, id := range pic.ids {
		if id >= 128 && frame.refs[k] >= 0 {
			pic.ids[k] = slot[id-128]
		}
	}
	c.improve(&pic, frame, page, locked, extra)
	return pic, page
}

func (c *dmgCache) improve(pic *dmgImage, frame *dmgFrame, page []dmgPattern, locked [128]bool, budget int) {
	var want [360]dmgPattern
	var weight, cost [360]int
	var ids [360]byte
	for k, ref := range frame.refs {
		if ref >= 0 {
			weight[ref] += 8 + int(frame.hold[k])
			ids[ref] = pic.ids[k]
		}
	}
	for i, t := range frame.tiles[:frame.n] {
		p := dmgPlanes(t)
		want[i] = p
		id := ids[i]
		if id >= 128 {
			cost[i] = p.distance(c.patterns[id-128])
		} else {
			cost[i] = p.distance(page[id])
		}
	}
	// Fill uninitialized slots first, then recycle unused patterns. A
	// visible tile is protected throughout all refreshes of its picture.
	slots := make([]int, 0, 128)
	for j := len(c.patterns); j < c.limit && !locked[j]; j++ {
		slots = append(slots, j)
	}
	for j := c.fixed; j < len(c.patterns); j++ {
		if !locked[j] {
			slots = append(slots, j)
		}
	}
	for _, slot := range slots[:min(len(slots), budget)] {
		pick, best := -1, 0
		for i := range frame.n {
			if score := weight[i] * cost[i]; score > best {
				best, pick = score, i
			}
		}
		if pick < 0 {
			break
		}
		p := want[pick]
		if slot == len(c.patterns) {
			c.patterns = append(c.patterns, p)
		} else {
			delete(c.common, c.raw[slot])
			c.patterns[slot] = p
		}
		c.raw[slot] = frame.tiles[pick]
		c.common[c.raw[slot]] = ^int16(128 + slot)
		pic.uploads = append(pic.uploads, dmgUpload{byte(slot), frame.tiles[pick]})
		for i := range frame.n {
			if cost[i] == 0 {
				continue
			}
			if d := p.distance(want[i]); d < cost[i] {
				cost[i], ids[i] = d, byte(128+slot)
			}
		}
	}
	for k, ref := range frame.refs {
		if ref >= 0 {
			pic.ids[k] = ids[ref]
		}
	}
}

// Seed the initial picture without delaying LCD startup. Its private
// packet still takes three refreshes; the last packet restores the seeds.
func dmgSeed(pic *dmgImage, frame *dmgFrame, page, fixed []dmgPattern, room int, rom []byte) [144][160]byte {
	if room == 0 {
		pic.joinContours(frame, fixed, page)
		return dmgReconstruct(pic, fixed, page)
	}
	temp := dmgCache{fixed: len(fixed), patterns: fixed, limit: 128, common: make(map[probeTile]int16)}
	temp.improve(pic, frame, page, [128]bool{}, min(room, (128-len(fixed))/2))
	pic.joinContours(frame, temp.patterns, page)
	shown := dmgReconstruct(pic, temp.patterns, page)
	shift := 128 - len(temp.patterns)
	for i := range pic.uploads {
		u := &pic.uploads[i]
		u.slot += byte(shift)
		copy(rom[0x2000+16*int(u.slot):], u.data[:])
	}
	for k, id := range pic.ids {
		if int(id) >= 128+len(fixed) {
			pic.ids[k] += byte(shift)
		}
	}
	return shown
}

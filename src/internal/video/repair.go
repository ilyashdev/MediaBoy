package video

import "sort"

// Keep every cell eligible. A smooth central bias breaks ties for scarce
// uploads, with full weight at the perimeter and up to 30% more centrally.
func focusWeight(k int) int {
	x, y := 2*(k%20)-19, 2*(k/20)-17
	return 100 + 30*(361-x*x)*(289-y*y)/(360*288)
}

type repairOption struct {
	cost     int
	residual [64]int16
	pair     [2]byte
	tile     probeTile
	upload   bool
}

type repairCell struct {
	target  [64]byte
	options [3]repairOption
	n, pick int
}

// Penalize artificial steps between adjacent tiles, tapering to zero
// across a real edge. The residual is displayed luma minus source luma.
func repairEdge(a, b *repairCell, u, v int, vertical bool) int {
	cost := 0
	for i := range 8 {
		p, q := 8*i+7, 8*i
		if vertical {
			p, q = 56+i, i
		}
		diff := abs8(int(a.target[p]) - int(b.target[q]))
		if diff < 24 {
			d := int(a.options[u].residual[p]) - int(b.options[v].residual[q])
			cost += d * d * (24 - diff) / 12
		}
	}
	return cost
}

type repairGrid [360]repairCell

// Enumerate up to 81 assignments in a 16x16 window. Internal edges
// are charged once; exterior edges use the actual surrounding choices.
func (g *repairGrid) window(k int) int64 {
	ids := [4]int{k, k + 1, k + 20, k + 21}
	var single [4][3]int
	var links [4][3][3]int
	var old [4]int
	active := false
	for i, j := range ids {
		old[i] = g[j].pick
		active = active || g[j].n > 1
	}
	if !active {
		return 0
	}
	for i, j := range ids {
		c := &g[j]
		for u := range c.n {
			v := c.options[u].cost
			if i%2 == 0 && j%20 > 0 {
				v += repairEdge(&g[j-1], c, g[j-1].pick, u, false)
			}
			if i%2 == 1 && j%20 < 19 {
				v += repairEdge(c, &g[j+1], u, g[j+1].pick, false)
			}
			if i < 2 && j >= 20 {
				v += repairEdge(&g[j-20], c, g[j-20].pick, u, true)
			}
			if i >= 2 && j < 340 {
				v += repairEdge(c, &g[j+20], u, g[j+20].pick, true)
			}
			single[i][u] = v
		}
	}
	for i, e := range [4][2]int{{0, 1}, {2, 3}, {0, 2}, {1, 3}} {
		a, b := &g[ids[e[0]]], &g[ids[e[1]]]
		for u := range a.n {
			for v := range b.n {
				links[i][u][v] = repairEdge(a, b, u, v, i >= 2)
			}
		}
	}
	score := func(a, b, c, d int) int {
		return single[0][a] + single[1][b] + single[2][c] + single[3][d] +
			links[0][a][b] + links[1][c][d] + links[2][a][c] + links[3][b][d]
	}
	base := score(old[0], old[1], old[2], old[3])
	best, chosen := base, old
	for a := range g[k].n {
		for b := range g[k+1].n {
			for c := range g[k+20].n {
				for d := range g[k+21].n {
					if s := score(a, b, c, d); s < best {
						best, chosen = s, [4]int{a, b, c, d}
					}
				}
			}
		}
	}
	for i, j := range ids {
		g[j].pick = chosen[i]
	}
	return int64(base-best) * int64(focusWeight(k))
}

// Reserve at most one new upload per cell before searching combinations.
// The shifted pass also covers seams between the initial windows.
func (g *repairGrid) solve(room int) int64 {
	type bid struct {
		k     int
		score int64
	}
	var bids []bid
	for k := range g {
		c := &g[k]
		if c.n < 2 || !c.options[c.n-1].upload {
			continue
		}
		c.n--
		base := c.options[0].cost
		for j := 1; j < c.n; j++ {
			base = min(base, c.options[j].cost)
		}
		if gain := base - c.options[c.n].cost; gain > 0 {
			bids = append(bids, bid{k, int64(gain) * int64(focusWeight(k))})
		}
	}
	sort.SliceStable(bids, func(i, j int) bool { return bids[i].score > bids[j].score })
	for _, b := range bids[:min(room, len(bids))] {
		g[b.k].n++
	}
	var gain int64
	for parity := range 2 {
		for y := parity; y < 17; y += 2 {
			for x := parity; x < 19; x += 2 {
				gain += g.window(y*20 + x)
			}
		}
	}
	return gain
}

// Rank the completed pictures globally. Repack with fewer repairs if a
// larger map delta or bank alignment would otherwise truncate the clip.
func fitRepairs(gains []int64, pack func([]bool) bool) {
	var order []int
	active := make([]bool, len(gains))
	for i, g := range gains {
		if g > 0 {
			order = append(order, i)
			active[i] = true
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return gains[order[i]] > gains[order[j]] })
	for len(order) > 0 {
		if pack(active) {
			return
		}
		for _, i := range order[len(order)/2:] {
			active[i] = false
		}
		order = order[:len(order)/2]
	}
}

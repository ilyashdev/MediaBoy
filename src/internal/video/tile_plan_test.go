package video

import (
	"bytes"
	"image"
	"testing"
)

func TestNativeTileLookahead(t *testing.T) {
	pics := make([]cgbPicture, 5)
	for i := range pics {
		pics[i].cursor = 272
	}
	// All later packets are full. Even the last two slots on the
	// first busy frame are live through a sprite and a scroll edge.
	for i := 1; i < len(pics); i++ {
		p := &pics[i]
		if i%2 == 1 {
			p.cursor = 422
		}
		p.tiles = make([]probeTile, 90)
		for j := range p.tiles {
			if i == 1 && (j == 58 || j == 59) {
				continue
			}
			p.cells[j/20*32+j%20] = [2]byte{byte(p.cursor + j), 8}
		}
	}
	pics[2].fx.objCount = 1
	pics[2].fx.objs[0] = [4]byte{16, 8, 224, 8}
	pics[2].fx.sx = 1
	pics[2].fx.edges[0] = [2]byte{225, 8}
	mask := probeTile{1, 2, 4, 8}.canonical()
	bids := make([][]tileBid, len(pics))
	bids[4] = []tileBid{{mask, 16000}, {mask, 14000}}
	plan := scheduleTiles(t.Context(), pics, make([]probeTile, 272), bids, 35)
	if len(plan[0].tiles) != 1 || plan[0].tiles[0] != mask {
		t.Fatalf("expected one deduplicated preload, got %v", plan[0].tiles)
	}
	for i, p := range plan {
		if i == 0 {
			continue
		}
		for j, tile := range p.tiles {
			if tile == mask {
				t.Fatalf("unnecessary reload at %d", i)
			}
			if p.cursor+j == plan[0].cursor {
				t.Fatalf("preload lost before deadline %d", i)
			}
		}
	}
	dead := cgbDead(pics)
	if dead[1][480] || dead[1][481] {
		t.Fatal("overwriting sprite or scroll border")
	}
}

func TestNativeTileSlots(t *testing.T) {
	var c tileCache
	var prev cgbPicture
	prev.cells[0] = [2]byte{16, 8}
	prev.fx.objCount = 1
	prev.fx.objs[0] = [4]byte{16, 8, 17, 8}
	var dead [512]bool
	var end [512]int
	for j := 272; j < 512; j++ {
		dead[j] = true
		end[j] = 12
	}
	c.keep[274] = 5
	p := cgbPicture{cursor: 272}
	slots := c.placement(&p, &prev, &dead, &end, 1, 35, 90)
	if len(slots) != 90 || slots[0] <= 274 {
		t.Fatalf("bad contiguous placement %v", slots)
	}
	next := cgbPicture{cursor: 300, tiles: make([]probeTile, 38)}
	var ready [512]bool
	for _, id := range []int{299, 300, 301, 302, 303} {
		ready[id] = true
	}
	v := probeVariants(make([]probeTile, 512))
	legal := cacheVariants(v, &ready, &next, 35, nil)
	if len(legal) != 8 || tileID(legal[0].entry) != 299 || tileID(legal[4].entry) != 303 {
		t.Fatal("early upload exposed to previous frame")
	}
}

func TestNativeTemporalPath(t *testing.T) {
	g := make([]repairGrid, 3)
	for i := range g {
		c := &g[i][0]
		c.n = 2
		c.options[1].residual[0] = 30
		c.options[1].cost = 100
	}
	g[1][0].options[0].cost = 120
	stabilizeTiles(g, 0, make([]image.Point, 3))
	if g[1][0].pick != 0 {
		t.Fatal("isolated flicker")
	}
	g[1][0].target[0] = 127
	stabilizeTiles(g, 0, make([]image.Point, 3))
	if g[1][0].pick != 1 {
		t.Fatal("real change suppressed")
	}
}

func TestNativeTilePacketBudget(t *testing.T) {
	header := make([]byte, 16384)
	tiles := []probeTile{{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, {}, {7, 8, 7, 8, 7, 8}, {1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, {2, 2, 2, 2}}
	codes := trainRows(header, tiles, map[probeTile]int{})
	var raw []byte
	for _, tile := range tiles {
		raw = append(raw, tile[:]...)
	}
	for budget := 600; budget <= 1800; budget += 17 {
		best := len(raw)
		for flags := 0; flags < 1<<(2*len(tiles)); flags++ {
			n, cost := 2, 0
			for i, tile := range tiles {
				opt := codes.choices(tile)[flags>>(2*i)&3]
				n += len(opt.data)
				cost += opt.cycles
			}
			if cost <= budget {
				best = min(best, n)
			}
		}
		count, data := codes.optimalPacket(tiles, budget)
		if len(data) != best {
			t.Fatalf("budget %d size %d want %d", budget, len(data), best)
		}
		rom := append(header, 64, count, 1, 0)
		rom = append(rom, data...)
		got := decodeUpdate(rom, 16384)
		if got.end != len(rom) || !bytes.Equal(got.data, raw) {
			t.Fatalf("bad packet at %d", budget)
		}
		if count&128 != 0 {
			at, cost, flags := 0, 0, byte(0)
			for i, tile := range tiles {
				if i%4 == 0 {
					flags = data[at]
					at++
				}
				opt := codes.choices(tile)[flags&3]
				cost += opt.cycles
				at += len(opt.data)
				flags >>= 2
			}
			if cost > budget {
				t.Fatalf("cycle cost %d exceeds %d", cost, budget)
			}
		}
	}
}

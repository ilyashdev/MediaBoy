package video

import (
	"bytes"
	"image"
	"image/color"
	"testing"
)

func TestNative3LocalPaletteFit(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for y := 96; y < 144; y++ {
		for x := range 160 {
			src.SetRGBA(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	var cur probeMap
	var pal [32][3]int
	fx := make([]byte, 31)
	fx[2] = 8
	candidates := extraColors(src, &cur, probeVariants([]probeTile{{}}), fx, pal)
	if len(candidates) != 1 || candidates[0].write[0] != 80 || color555(candidates[0].write[1:]) != [3]int{255, 0, 0} {
		t.Fatalf("unexpected lower band %v", candidates)
	}
	fx[2] = 0
	if len(extraColors(src, &cur, probeVariants([]probeTile{{}}), fx, pal)) != 0 {
		t.Fatal("rewrote fixed group")
	}
}

func TestNative3ColorBudget(t *testing.T) {
	// Reserve exactly one additional event across two packets.
	rom := make([]byte, 16384+2*34+1)
	packets := make([]colorPacket, 2)
	for i := range packets {
		start := 16384 + 34*i
		rom[start] = 2
		rom[start+3] = 48
		packets[i] = colorPacket{start: start, end: start + 34, command: 33, choices: []colorChoice{{write: rasterWrite{9}, gain: int64(i + 1)}}}
	}
	original := bytes.Clone(rom)
	frames := []image.Image{nil, nil}
	got, n := addColors(rom, packets, nil, 0, len(rom)+8, frames, nil, nil)
	if !bytes.Equal(got, original) || n != 0 {
		t.Fatal("overspent the budget")
	}
	got, n = addColors(rom, packets, nil, 0, len(rom)+9, frames, nil, nil)
	if n != 9 || len(got) != len(rom)+9 || got[16387] != 48 || got[16387+34] != 137 || got[16387+34+9] != 48 {
		t.Fatal("incorrect allocation or order")
	}
}

func TestNative3LocalTileMatch(t *testing.T) {
	src := solid(color.RGBA{255, 255, 255, 255})
	pkt := make([]byte, 40)
	var at, next [360]uint16
	at[40], at[41], at[42], at[43], at[20] = 24, 26, 28, 30, 32
	next = at
	next[41] = 0
	pkt[12], pkt[13] = 32, 24 // sprite over column 2
	pkt[31] = 1               // unchanged palette
	var cache [512]probeTile
	for i := range 64 {
		cache[1].put(i, 1)
	}
	var w rasterWrite
	putColor(w[3:], [3]int{255, 255, 255})
	var trace probeMap
	matchLocalTiles(src, pkt, at, next, []rasterWrite{w}, probeVariants(cache[:2]), &cache, &trace)
	if pkt[24] != 1 || trace[64][0] != 1 || pkt[26] != 0 || pkt[28] != 0 || pkt[30] != 0 || pkt[32] != 0 {
		t.Fatal("changed a protected cell or missed a better static pattern")
	}
}

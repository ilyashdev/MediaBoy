package video

import "sort"

// Codes are one-based so zero denotes a literal. The two tables occupy
// ROM0 pages $12 and $13. Train on patterns outside the immutable VRAM set.
type rowCodes [65536]uint16

func trainRows(rom []byte, tiles []probeTile, counts map[probeTile]int) *rowCodes {
	var freq [65536]int
	for _, t := range tiles {
		for i := 0; i < 16; i += 2 {
			freq[int(t[i])|int(t[i+1])<<8] += counts[t]
		}
	}
	var ids []int
	for i, n := range freq {
		if n > 0 {
			ids = append(ids, i)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := ids[i], ids[j]
		if freq[a] != freq[b] {
			return freq[a] > freq[b]
		}
		return a < b
	})
	c := new(rowCodes)
	for i, k := range ids[:min(256, len(ids))] {
		c[k] = uint16(i + 1)
		rom[0x1200+i] = byte(k)
		rom[0x1300+i] = byte(k >> 8)
	}
	return c
}

// Each plane starts with a literal mask. The second can predict from the first.
func planeTile(t probeTile, xor bool) []byte {
	out := make([]byte, 0, 18)
	for p := 0; p < 2; p++ {
		at := len(out)
		out = append(out, 0)
		prev := byte(0)
		for y := range 8 {
			v := t[2*y+p]
			if p == 1 && xor {
				v ^= t[2*y]
			}
			if v != prev {
				out[at] |= 1 << y
				out = append(out, v)
				prev = v
			}
		}
	}
	return out
}

type tileEncoding struct {
	data   []byte
	cycles int
}

func (c *rowCodes) choices(t probeTile) [4]tileEncoding {
	rows := make([]byte, 1, 17)
	hits := 0
	for i := range 8 {
		a, b := t[2*i], t[2*i+1]
		if k := c[int(a)|int(b)<<8]; k != 0 {
			rows[0] |= 1 << i
			rows = append(rows, byte(k-1))
			hits++
		} else {
			rows = append(rows, a, b)
		}
	}
	// Conservative M-cycle charges include dispatch and group overhead.
	out := [4]tileEncoding{{t[:], 120}, {rows, 220 + 16*hits}}
	for m := 2; m <= 3; m++ {
		pb := planeTile(t, m == 3)
		out[m] = tileEncoding{pb, 265 + 5*(len(pb)-2)}
	}
	return out
}

func (c *rowCodes) best(t probeTile) (byte, []byte, int) {
	options := c.choices(t)
	mode := 0
	for m, x := range options {
		if len(x.data) < len(options[mode].data) {
			mode = m
		}
	}
	return byte(mode), options[mode].data, options[mode].cycles
}

const (
	nativeDPCMCycleBudget = 11000
	nativeCH3CycleBudget  = 22000
)

func (c *rowCodes) encode(tiles []probeTile) (byte, []byte) {
	return c.encodeBudget(tiles, nativeDPCMCycleBudget)
}

func (c *rowCodes) encodeBudget(tiles []probeTile, budget int) (byte, []byte) {
	raw := make([]byte, 0, 16*len(tiles))
	packed := make([]byte, 0, cap(raw))
	at, cost := 0, 0
	for i, t := range tiles {
		raw = append(raw, t[:]...)
		if i%4 == 0 {
			at = len(packed)
			packed = append(packed, 0)
		}
		mode, data, cycles := c.best(t)
		// Reserve time for audio, Sync, and raster interrupts.
		if cost+cycles+120*(len(tiles)-i-1) > budget {
			mode, data, cycles = 0, t[:], 120
		}
		cost += cycles
		packed[at] |= mode << (2 * (i % 4))
		packed = append(packed, data...)
	}
	if len(packed) >= len(raw) {
		return byte(len(tiles)), raw
	}
	return byte(len(tiles)) | 128, packed
}

// Interleave each mask with its payload so the CPU needs only one source pointer.
func compactNative(pkt, old []byte, prev, cur *probeMap) ([]byte, int) {
	pal := pkt[1:65]
	if old != nil {
		var delta []byte
		for i := range 4 {
			at := len(delta)
			delta = append(delta, 0)
			for j := range 8 {
				k := 16*i + 2*j
				if pal[k] != old[k] || pal[k+1] != old[k+1] {
					delta[at] |= 1 << j
					delta = append(delta, pal[k:k+2]...)
				}
			}
		}
		if len(delta) < 64 {
			pal = delta
			pkt[0] |= 1
		}
	}
	commands := pkt[65 : len(pkt)-1]
	if len(commands) > 46 {
		mask := []byte{128}
		for i := range 45 {
			at := len(mask)
			mask = append(mask, 0)
			for j := range 8 {
				k := 8*i + j
				idx := k/20*32 + k%20
				if old == nil || prev[idx] != cur[idx] {
					mask[at] |= 1 << j
					mask = append(mask, cur[idx][:]...)
				}
			}
		}
		if len(mask) < len(commands) {
			commands = mask
		}
	}
	out := append([]byte{pkt[0]}, pal...)
	return append(append(out, commands...), 0), 1 + len(pal)
}

package video

import (
	"bytes"
	"context"
)

// Minimize cycles for every reachable number of saved bytes. This keeps
// the search independent of the much larger M-cycle budget. Raw tiles
// are the zero-saving choice, including when there is no packing gain.
func (c *rowCodes) optimalPacket(tiles []probeTile, budget int) (byte, []byte) {
	raw := make([]byte, 0, len(tiles)*16)
	opts := make([][4]tileEncoding, len(tiles))
	maxSave, total := 0, 0
	modes := make([]byte, len(tiles))
	for i, t := range tiles {
		raw = append(raw, t[:]...)
		opts[i] = c.choices(t)
		for m, x := range opts[i] {
			best := opts[i][modes[i]]
			if len(x.data) < len(best.data) || len(x.data) == len(best.data) && x.cycles < best.cycles {
				modes[i] = byte(m)
			}
		}
		best := opts[i][modes[i]]
		maxSave += 16 - len(best.data)
		total += best.cycles
	}
	flags := (len(tiles) + 3) / 4
	if maxSave <= flags {
		return byte(len(tiles)), raw
	}
	if total > budget {
		spare := budget - 120*len(tiles)
		if spare <= 0 {
			return byte(len(tiles)), raw
		}
		stride := maxSave + 1
		path := make([]byte, stride*len(tiles))
		dp := make([]int, stride)
		for i := 1; i < stride; i++ {
			dp[i] = spare + 1
		}
		top := 0
		for i, row := range opts {
			// Descending order prevents using two encodings for one tile.
			top += 16 - len(row[modes[i]].data)
			for b := top; b > 0; b-- {
				for m := 1; m < 4; m++ {
					save := 16 - len(row[m].data)
					if save <= 0 || save > b {
						continue
					}
					cost := dp[b-save] + row[m].cycles - 120
					if cost < dp[b] {
						dp[b] = cost
						path[i*stride+b] = byte(m)
					}
				}
			}
		}
		for top > flags && dp[top] > spare {
			top--
		}
		if top <= flags {
			return byte(len(tiles)), raw
		}
		for i := len(tiles) - 1; i >= 0; i-- {
			modes[i] = path[i*stride+top]
			top -= 16 - len(opts[i][modes[i]].data)
		}
	}
	packed := make([]byte, 0, len(raw))
	at := 0
	for i, m := range modes {
		if i%4 == 0 {
			at = len(packed)
			packed = append(packed, 0)
		}
		packed[at] |= m << (2 * (i % 4))
		packed = append(packed, opts[i][m].data...)
	}
	return byte(len(tiles)) | 128, packed
}

// Rebuild real map deltas, palette writes and bank padding. The audio
// stream follows the video and its alignment depends on the final offset.
func packTilePlan(ctx context.Context, header []byte, ref []nativeFrame, pics []cgbPicture, codes *rowCodes, budget int) ([]byte, int) {
	out := bytes.Clone(header[:16384])
	size := 8192
	var prev probeMap
	var pal []byte
	for i := range pics {
		if ctx.Err() != nil {
			return nil, 0
		}
		p := &pics[i]
		raw := probePacket(&ref[i], &prev, &p.cells, i == 0)
		pkt, _ := compactNative(raw, pal, &prev, &p.cells)
		pal = raw[1:65]
		if len(p.tiles) > 0 {
			n, data := codes.optimalPacket(p.tiles, budget)
			pkt = append(pkt[:len(pkt)-1], 64, n, byte((p.cursor-256)>>4), byte(p.cursor<<4))
			pkt = append(pkt, data...)
		}
		fx := serializeFXV3(&p.fx, p.writes, ref[i].ticks()&1 != 0)
		n := len(pkt) + len(fx)
		if len(out)%16384+n+1 > 16384 {
			out = append(out, bytes.Repeat([]byte{255}, 16384-len(out)%16384)...)
			size++
		}
		out = append(out, pkt[0])
		out = append(out, fx...)
		out = append(out, pkt[1:]...)
		size += n
		prev = p.cells
	}
	return append(out, 0), size + 1
}

func trainPacketRows(header []byte, pics []cgbPicture) *rowCodes {
	counts := make(map[probeTile]int)
	var tiles []probeTile
	for i := range pics {
		for _, t := range pics[i].tiles {
			if counts[t] == 0 {
				tiles = append(tiles, t)
			}
			counts[t]++
		}
	}
	return trainRows(header, tiles, counts)
}

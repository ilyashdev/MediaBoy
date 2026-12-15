package video

import "sort"

// One block is 32 CH3 samples. A set mask bit replaces two bytes by
// one index into two parallel 256-byte tables in otherwise unused ROM0.
type waveStream struct {
	raw, packed []byte
	ends        []int
	table       [512]byte
}

func makeWaveStream(raw []byte) *waveStream {
	return encodeWave(raw, false)
}
func encodeWave(raw []byte, near bool) *waveStream {
	w := &waveStream{raw: raw, ends: []int{0}}
	if len(raw) == 0 {
		return w
	}
	var freq [65536]int
	var keys []int
	for i := 0; i < len(raw); i += 2 {
		k := int(raw[i])<<8 | int(raw[i+1])
		if freq[k] == 0 {
			keys = append(keys, k)
		}
		freq[k]++
	}
	sort.SliceStable(keys, func(i, j int) bool { return freq[keys[i]] > freq[keys[j]] })
	var codes [65536]uint16
	for j, k := range keys[:min(256, len(keys))] {
		codes[k] = uint16(j + 1)
		w.table[j], w.table[j+256] = byte(k>>8), byte(k)
	}
	if near {
		// Extend each dictionary entry by one level in exactly one nibble.
		// Exact entries win, then the most frequent source quartet wins ties.
		for j, k := range keys[:min(256, len(keys))] {
			for shift := 0; shift < 16; shift += 4 {
				v := k >> shift & 15
				for _, d := range []int{-1, 1} {
					if v+d < 0 || v+d > 15 {
						continue
					}
					x := k + (d << shift)
					if codes[x] == 0 {
						codes[x] = uint16(j + 1)
					}
				}
			}
		}
	}
	for i := 0; i < len(raw); i += 16 {
		mask := len(w.packed)
		w.packed = append(w.packed, 0)
		for j := range 8 {
			a, b := raw[i+j*2], raw[i+j*2+1]
			if code := codes[int(a)<<8|int(b)]; code != 0 {
				w.packed[mask] |= 1 << j
				w.packed = append(w.packed, byte(code-1))
			} else {
				w.packed = append(w.packed, a, b)
			}
		}
		w.ends = append(w.ends, len(w.packed))
	}
	return w
}

// Blocks occupy 9..17 bytes. Advance the bank before starting one in
// its final 16 bytes, just as Wave does on the CGB. Use the same layout
// for the trim decision and the final write. Never expand a raw stream.
func (w *waveStream) layout(videoEnd, rawBytes int, dst []byte) int {
	rawStart := (videoEnd + 15) &^ 15
	rawEnd := rawStart + rawBytes
	count := rawBytes / 16
	start := rawStart
	if start%16384 >= 0x3ff0 {
		start += 16
	}
	end := start
	// A binary search per bank avoids rescanning the entire audio prefix.
	for i := 0; i < count && end < rawEnd; {
		room := 16384 - end%16384
		n := sort.Search(count-i, func(j int) bool { return w.ends[i+j]-w.ends[i] >= room-16 })
		if dst != nil {
			copy(dst[end:], w.packed[w.ends[i]:w.ends[i+n]])
		}
		i += n
		if i == count {
			end += w.ends[i] - w.ends[i-n]
		} else {
			end += room
		}
	}
	if end >= rawEnd {
		start, end = rawStart, rawEnd
		if dst != nil {
			copy(dst[start:], w.raw[:rawBytes])
		}
	} else if dst != nil {
		dst[0x1ff5] = 1
		copy(dst[0x1000:], w.table[:])
	}
	if dst != nil {
		bank, addr := start/16384, start%16384+0x4000
		copy(dst[0x1ff0:], []byte{1, byte(bank), byte(bank >> 8), byte(addr), byte(addr >> 8)})
	}
	return end
}

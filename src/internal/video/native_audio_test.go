package video

import (
	"bytes"
	"testing"
)

func TestWaveLayout(t *testing.T) {
	// All unique pairs force raw mode. A repeated half alternating with
	// literals exercises both decoding paths and irregular bank endings.
	raw := make([]byte, 65536)
	for i := range len(raw) / 2 {
		raw[2*i], raw[2*i+1] = byte(i), byte(i>>8)
	}
	for _, packed := range []bool{false, true} {
		if packed {
			for i := 0; i < len(raw); i += 32 {
				clear(raw[i : i+16])
			}
		}
		w := makeWaveStream(raw)
		for _, start := range []int{16384, 32736, 32752, 32767, 255*16384 + 8191} {
			end := w.layout(start, len(raw), nil)
			rom := make([]byte, end)
			if w.layout(start, len(raw), rom) != end || end > ((start+15)&^15)+len(raw) {
				t.Fatal("wrong size")
			}
			if (rom[0x1ff5] != 0) != packed {
				t.Fatal("wrong mode")
			}
			pos := (int(rom[0x1ff1])+256*int(rom[0x1ff2])-1)*16384 + int(rom[0x1ff3]) + 256*int(rom[0x1ff4])
			if pos < start {
				t.Fatal("overlap")
			}
			var got [16]byte
			for i := 0; i < len(raw); i += 16 {
				pos = unpackWave(rom, pos, got[:])
				if !bytes.Equal(got[:], raw[i:i+16]) {
					t.Fatalf("offset %d block %d", start, i/16)
				}
			}
		}
	}
}

package video

import (
	"bytes"
	"testing"
)

// Exercise the actual assembled decoders, including the 9th bank bit,
// palette deltas, bitmap maps and a maximum-length update on loop restart.
func TestHybridBanks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version byte
		ch3     bool
	}{
		{"v2", 2, false},
		{"v3_dpcm", 3, false},
		{"v3_ch3", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testHybridBanks(t, tc.version, tc.ch3)
		})
	}
}
func testHybridBanks(t *testing.T, version byte, ch3 bool) {
	rom := bytes.Clone(nativePlayer)
	vblank := 96
	limit := 96
	if version == 3 {
		if ch3 {
			rom = bytes.Clone(player3CH3)
			vblank = nativeVBlankTilesCH3
		} else {
			rom = bytes.Clone(player3)
			vblank = nativeVBlankTiles
		}
		limit = vblank
	}
	maxTiles := vblank + nativeStreamTiles
	rom[0x1ff6] = version
	var patterns [4]probeTile
	var codes rowCodes
	for j := range 8 {
		a, b := byte(17*j+1), byte(23*j+5)
		patterns[0][j*2], patterns[0][j*2+1] = a+1, b+1
		patterns[1][j*2], patterns[1][j*2+1] = a, b
		patterns[2][j*2], patterns[2][j*2+1] = 0x55, 0xaa
		patterns[3][j*2], patterns[3][j*2+1] = a, a
		codes[int(a)+256*int(b)] = uint16(j + 1)
		rom[0x1200+j], rom[0x1300+j] = a, b
	}
	for i, p := range patterns {
		m, _, _ := codes.best(p)
		if int(m) != i {
			t.Fatalf("mode %d got %d", i, m)
		}
	}
	var prev probeMap
	var maps []probeMap
	var old []byte
	for i := range 256 {
		if i > 0 {
			rom = append(rom, bytes.Repeat([]byte{255}, 16384-len(rom)%16384)...)
		}
		first := 16
		if version == 3 && i >= 2 {
			// Keep the next HDMA prefix clear even when the GDMA tails overlap.
			// Exercise all prefix lengths and all four coding modes.
			limit = maxTiles
			if i < 2+nativeStreamTiles {
				limit = vblank + 1 + i - 2
			}
			if i%2 == 0 {
				first = 256 - maxTiles
			}
		}
		var cur probeMap
		for k := range 360 {
			if i%2 == 0 || k%2 == 0 {
				cur[k/20*32+k%20] = [2]byte{byte(first + k%limit), byte(8 + k%8)}
			}
		}
		if version == 3 && i%2 == 1 {
			for j, pair := range cur {
				if int(pair[0]) >= 256-maxTiles {
					cur[j] = [2]byte{}
				}
			}
		}
		maps = append(maps, cur)
		f := nativeFrame{count: 1}
		f.palette[0][i%32] = [3]int{248, 16, 8}
		full := probePacket(&f, &prev, &cur, i == 0)
		pkt, _ := compactNative(full, old, &prev, &cur)
		if i == 1 && (pkt[0] != 3 || pkt[9] != 128) {
			t.Fatal("expected palette delta and bitmap")
		}
		prev, old = cur, full[1:65]
		if version == 3 {
			fx := make([]byte, 109)
			fx[0], fx[1] = 7, 7
			for j := range 8 {
				fx[3+j] = byte((i + j) & 127)
			}
			// Stress all eight raster interrupts and 1..10 OBJ sprites (plus 0-sprite frames).
			flags := byte(0x0b)
			if i%11 == 0 {
				flags = 0x09
			}
			data := []byte{pkt[0], flags}
			for j, y := range []byte{16, 32, 48, 64, 72, 96, 112, 136} {
				tag := y - 16 + byte(j)
				if j < 7 {
					tag |= 128
				}
				data = append(data, tag)
				data = append(data, fx[3:11]...)
			}
			if flags&0x02 != 0 {
				objCount := 1 + i%10
				palMask := byte(1<<(i%8)) | 1
				if i%7 == 0 {
					palMask = 0xff
				}
				data = append(data, byte(objCount), palMask)
				for p := range 8 {
					if palMask&(1<<p) != 0 {
						for c := range 6 {
							data = append(data, byte((i+p*7+c)&127))
						}
					}
				}
				for j := range objCount {
					// Keep bit 3 clear (VRAM bank 0) so sprites never collide with HDMA bank-1 tiles.
					data = append(data, byte(16+j*8), byte(8+j*8), byte(j), byte(j%8))
				}
			}
			data = append(data, (fx[1]<<4)|fx[0])
			data = append(data, fx[31:]...)
			pkt = append(data, pkt[1:]...)
		}
		rom = append(rom, pkt[:len(pkt)-1]...)
		tiles := make([]probeTile, limit)
		var raw []byte
		for j := range tiles {
			m := i % 4
			if i%4 == 0 {
				m = j % 4
			}
			tiles[j] = patterns[m]
			raw = append(raw, tiles[j][:]...)
		}
		budget := nativeCH3CycleBudget
		if version == 3 && !ch3 {
			budget = nativeDPCMCycleBudget
		}
		n, payload := codes.encodeBudget(tiles[:], budget)
		pos := len(rom)
		rom = append(rom, 64, n, byte(first>>4), byte(first<<4))
		rom = append(rom, payload...)
		if u := decodeUpdate(rom, pos); u.end != len(rom) || !bytes.Equal(u.data, raw) {
			t.Fatalf("round trip frame %d", i)
		}
	}
	rom = append(rom, 0)
	wave := makeWaveStream(bytes.Repeat([]byte{0x88}, 256*128))
	if version == 3 && !ch3 {
		wave = encodeNativeDPCM(nil, 512)
	}
	end := len(rom)
	rom = append(rom, make([]byte, wave.layout(end, len(wave.raw), nil)-end)...)
	wave.layout(end, len(wave.raw), rom)
	probeDecode(t, fixGBHeader(rom), maps)
}
func TestNativeOptionalLossBounds(t *testing.T) {
	var prev nativeFrame
	for level := 0; level < 32; level++ {
		var cur nativeFrame
		cur.palette[0][5] = [3]int{level * 8, 0, 0}
		holdNearColors(&cur, &prev)
		if cur.palette[0][5][0] != level/2*16 || cur.palette[0] != cur.palette[1] {
			t.Fatalf("palette drift at %d", level)
		}
		prev = cur
	}
	// 256 frequent quartets plus one rare neighbour for each.
	var raw []byte
	for i := range 256 {
		raw = append(raw, byte(i), 0x88, byte(i), 0x88, byte(i), 0x87)
	}
	w := encodeWave(raw, true)
	if len(w.packed) >= len(makeWaveStream(raw).packed) {
		t.Fatal("no gain")
	}
	rom := make([]byte, w.layout(16384, len(raw), nil))
	w.layout(16384, len(raw), rom)
	pos := 16384
	for i := 0; i < len(raw); i += 16 {
		var decoded [16]byte
		pos = unpackWave(rom, pos, decoded[:])
		for k := 0; k < 16; k += 2 {
			dist := 0
			for j := k; j < k+2; j++ {
				a, b := int(decoded[j]), int(raw[i+j])
				dist += abs8((a&15)-(b&15)) + abs8((a>>4)-(b>>4))
			}
			if dist > 1 {
				t.Fatalf("CH3 error %d", dist)
			}
		}
	}
}

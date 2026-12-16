package video

// Comparison fixtures for player/native_probe.asm.
// Seed palettes and hold times from the GBVP3 encode.
import (
	"bytes"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func v3TileLimits(rom []byte) (vblank, stream int) {
	if rom[0x1ff6] != 3 {
		return 96, 0
	}
	if rom[0x1ff7] >= 4 {
		return nativeVBlankTiles, nativeStreamTiles
	}
	if rom[0x1ff7] == 3 {
		return nativeVBlankTilesCH3, nativeStreamTiles
	}
	return 88, 39
}

// Run through the loop point. Observe the actual GDMA register writes,
// charging 16 double-speed M-cycles per block plus a setup allowance.
func checkProbeCPU(t *testing.T, rom []byte, maps []probeMap, ref []simFrame, updates []testUpdate) {
	t.Helper()
	p := &playerCPU{rom: rom, pc: 0x100, sp: 0xfffe, bankLo: 1, lcdOn: true}
	p.io[0x40] = 0x91
	v3 := rom[0x1ff6] == 3
	v4 := v3 && rom[0x1ff7] >= 4
	vblankTiles, streamTiles := v3TileLimits(rom)
	// Legacy v3 ROMs stage at $c800. The streaming player starts
	// Stage with LD HL,buffer / PUSH AF.
	tileBase := 0xc800
	if v3 && bytes.Contains(rom[0x150:0x1000], []byte{0x21, 0x80, 0xc6, 0xf5}) {
		tileBase = 0xc680
	} else if v3 && bytes.Contains(rom[0x150:0x1000], []byte{0x21, 0, 0xd0, 0xf5}) {
		tileBase = 0xd000
	}
	blocksMap := 36
	if v3 {
		blocksMap = 38
	}
	adaptive := v3 && rom[0x1ff7] >= 1
	var raster, objs, event, restore, repeats int
	double := v3 || rom[0x1ff6] == 2 || bytes.Contains(rom[0x150:0x1a0], []byte{0x3e, 0x1c, 0xe0, 0x8b})
	const period = cpuLine * 154
	var expected, maxEnd, maxMapEnd int64
	var frame, bank, col, tiles int
	var colors []byte
	var ime bool
	var blocks int
	var early, sent, peak int
	var nextHBlank int64
	var mapBlocks, tileSent, tileSrc int
	var dpcmSample, dpcmLevel, dpcmTotal int
	dpcmLevel = 21
	for _, f := range ref {
		dpcmTotal += 154 * f.ticks()
	}
	audioStart := (int(rom[0x1ff1])+256*int(rom[0x1ff2]))*16384 + int(rom[0x1ff3]) + 256*int(rom[0x1ff4]) - 16384
	for frame <= len(ref) {
		if p.cyc > expected+10*period {
			t.Fatal("native playback stalled")
		}
		i := frame % len(ref)
		if sent < early && p.cyc >= nextHBlank {
			offset := tileBase - 0xc000 + sent*16
			if p.io[0x4f] != 1 || p.ly() >= 144 || !bytes.Equal(p.wram[offset:offset+16], updates[i].data[sent*16:sent*16+16]) {
				t.Fatal("invalid HBlank tile transfer")
			}
			p.tick(16)
			nextHBlank += cpuLine
			sent++
		}
		if ime && p.ie&2 != 0 && p.io[0x41]&64 != 0 && p.lcdOn && p.ly() == p.io[0x45] {
			ime = false
			p.sp -= 2
			p.wr(p.sp, byte(p.pc))
			p.wr(p.sp+1, byte(p.pc>>8))
			p.pc = 0x48
			p.tick(5)
		} else if ime && p.ie&4 != 0 && p.ifl&4 != 0 {
			ime = false
			p.ifl &^= 4
			p.sp -= 2
			p.wr(p.sp, byte(p.pc))
			p.wr(p.sp+1, byte(p.pc>>8))
			p.pc = 0x50
			p.tick(5)
		}
		op, arg := p.rd(p.pc), p.rd(p.pc+1)
		if op == 0xf3 {
			ime = false
		}
		if op == 0xfb || op == 0xd9 {
			ime = true
		}
		if op == 0x12 && (!v3 || p.de() < 0xfe00) {
			if p.lcdOn || int(p.de()) != 0x8000+tiles%4096 || int(p.io[0x4f]) != tiles/4096 || p.a != rom[0x2000+tiles] {
				t.Fatal("bad tile upload")
			}
			tiles++
		}
		if op == 0xe0 || op == 0xe2 {
			port := arg
			if op == 0xe2 {
				port = p.c
			}
			switch port {
			case 0x25:
				if v4 && p.lcdOn && rom[0x1ff0] != 0 {
					var wantLvl int
					if dpcmSample < 20 {
						wantLvl = dpcmSample + 1
					} else {
						dpcmLevel = decodedNativeLevel(rom[audioStart:], dpcmSample-20, dpcmLevel, rom[0x1ff5] == nativeHybridMode)
						wantLvl = dpcmLevel
					}
					if wantLvl < 0 || wantLvl > nativePCMTop {
						t.Fatalf("dpcm sample %d level %d out of range", dpcmSample, wantLvl)
					}
					want := nativePCMLevels[wantLvl]
					if p.io[0x24] != want.nr50 || p.a != want.nr51 {
						t.Fatalf("dpcm sample %d got (%02x,%02x) want (%02x,%02x)", dpcmSample, p.io[0x24], p.a, want.nr50, want.nr51)
					}
					dpcmSample++
					if dpcmSample == 20+dpcmTotal {
						dpcmLevel = 21
					}
				}
			case 0x1e:
				wantPeriod := p.io[0x1d] == 0xf6
				wantPan := p.io[0x25] == 0x44
				if v3 && rom[0x1ff7] >= 3 {
					wantPeriod = p.io[0x1d] == 0xf4 || p.io[0x1d] == 0xed
					wantPan = p.io[0x25] == 0x44
				}
				if p.a != 0x86 || !wantPeriod || p.io[0x1a] != 128 || !wantPan {
					t.Fatal("CH3 setup")
				}
				var samples [16]byte
				audioStart = unpackWave(rom, audioStart, samples[:])
				for k, v := range p.io[0x30:0x40] {
					if v != samples[k] {
						t.Fatalf("bad wave block %d byte %d", blocks, k)
					}
				}
				blocks++
			case 0x55:
				if bank == 2 {
					u := updates[i]
					src := int(p.io[0x51])*256 + int(p.io[0x52])
					dst := int(p.io[0x53])*256 + int(p.io[0x54])
					n := int(p.a&127) + 1
					if p.a < 128 && v4 && rom[0x1ff0] != 0 && frame > 0 {
						if tileSent == 0 {
							tileSrc = src
						}
						if frame > 0 && (p.cyc < expected || p.cyc >= expected+10*cpuLine) {
							t.Fatalf("frame %d tiles outside presentation VBlank by %d", frame, p.cyc-expected)
						}
						p.tick(16*n + 4)
						tileSent += n
						if early+tileSent == len(u.data)/16 {
							end := (p.bankHi*256+p.bankLo)*16384 + int(p.de()) - 0x4000
							if u.end != end || !bytes.Equal(u.data[early*16:], p.wram[tileSrc-0xc000:tileSrc-0xc000+16*tileSent]) {
								t.Fatalf("frame %d dynamic tiles mismatch", frame)
							}
							early, sent, tileSent = 0, 0, 0
						}
						break
					}
					if p.io[0x4f] != 1 || src != tileBase+16*early || dst != u.addr+16*early || dst+n*16 > 4096 || sent != early {
						t.Fatalf("frame %d invalid DMA %x -> %x, %d tiles", frame, src, dst, n)
					}
					if p.a >= 128 {
						if !v3 || i == 0 || early != 0 || n > streamTiles || n+vblankTiles != len(u.data)/16 || p.rd(0xff41)&3 == 0 || p.ly() >= 144 {
							t.Fatal("invalid HDMA start")
						}
						check := func(pair [2]byte) {
							addr := int(pair[0]) * 16
							if pair[1]&8 != 0 && addr >= dst && addr < dst+n*16 {
								t.Fatalf("frame %d overwrites visible tile %d", frame, addr/16)
							}
						}
						for _, pair := range maps[i-1] {
							check(pair)
						}
						for _, pair := range updates[i-1].edges {
							check(pair)
						}
						if ref[i-1].objV3 {
							for j := range ref[i-1].objCount {
								check([2]byte{ref[i-1].objs[j][2], ref[i-1].objs[j][3]})
							}
						} else {
							for _, j := range []int{13, 17} {
								check([2]byte(ref[i-1].fx[j : j+2]))
							}
						}
						early = n
						peak = max(peak, n)
						nextHBlank = p.cyc - (p.cyc-p.lcdStart)%cpuLine + 155
						break
					}
					if frame > 0 && (p.cyc < expected || p.cyc >= expected+10*cpuLine) {
						t.Fatalf("frame %d tiles outside presentation VBlank by %d", frame, p.cyc-expected)
					}
					end := (p.bankHi*256+p.bankLo)*16384 + int(p.de()) - 0x4000
					if n > 96 || v3 && n > vblankTiles || u.end != end || !bytes.Equal(u.data[early*16:], p.wram[src-0xc000:src-0xc000+16*n]) {
						t.Fatalf("frame %d dynamic tiles mismatch", frame)
					}
					early, sent = 0, 0
					p.tick(16*n + 4)
					break
				}
				dest := byte(0x18)
				mapTime := expected
				if double {
					dest += byte(frame%2) * 4
					mapTime -= period
				}
				n := int(p.a&127) + 1
				if v4 && rom[0x1ff0] != 0 && frame > 0 {
					if int(p.io[0x4f]) != bank {
						t.Fatalf("incorrect GDMA bank %d want %d", p.io[0x4f], bank)
					}
					if mapBlocks == 0 && (tiles != 8192 || bank > 1 || p.io[0x51] != byte(0xc0+4*bank) || p.io[0x52] != 0 || p.io[0x53] != dest || p.io[0x54] != 0) {
						t.Fatal("incorrect GDMA registers")
					}
					if p.cyc < mapTime || p.cyc+int64(16*n)+4 >= mapTime+10*cpuLine {
						t.Fatalf("frame %d late GDMA %d", frame, p.cyc-mapTime)
					}
					p.tick(16*n + 4)
					mapBlocks += n
					if mapBlocks < blocksMap {
						break
					}
					mapBlocks = 0
				} else {
					if tiles != 8192 || bank > 1 || int(p.io[0x4f]) != bank || p.io[0x51] != byte(0xc0+4*bank) || p.io[0x52] != 0 || p.io[0x53] != dest || p.io[0x54] != 0 || int(p.a) != blocksMap-1 {
						t.Fatal("incorrect GDMA registers")
					}
					if frame > 0 && (p.cyc < mapTime || p.cyc+int64(16*blocksMap)+4 >= mapTime+10*cpuLine) {
						t.Fatalf("frame %d late GDMA %d", frame, p.cyc-mapTime)
					}
					p.tick(16*blocksMap + 4)
				}
				if v3 && ref[i].fx[0]|ref[i].fx[1] != 0 {
					for j, e := range updates[i].edges {
						if rom[0x1ff7] >= 2 {
							if j < 18 && ref[i].fx[0] == 0 {
								continue
							}
							if j >= 18 && j < 38 && ref[i].fx[1] == 0 {
								continue
							}
							if j == 38 && (ref[i].fx[0] == 0 || ref[i].fx[1] == 0) {
								continue
							}
						}
						idx := 32*j + 20
						if j >= 18 {
							idx = 32*18 + j - 18
						}
						if p.wram[bank*1024+idx] != e[bank] {
							t.Fatal("edge mismatch")
						}
					}
				}
				for k, pair := range maps[i] {
					if k%32 < 20 && p.wram[bank*1024+k] != pair[bank] {
						t.Fatalf("frame %d map %d cell %d", frame, bank, k)
					}
				}
				if frame > 0 {
					maxMapEnd = max(maxMapEnd, p.cyc-mapTime)
				}
				bank++
			case 0x6b:
				if v3 && rom[0x1ff7] >= 3 {
					if objs >= 64 || p.a != ref[i].objRaw[objs] {
						t.Fatalf("OBJ palette byte %d got %x want %x", objs, p.a, ref[i].objRaw[objs])
					}
					objs++
					break
				}
				if !v3 || objs >= 12 || p.a != ref[i].fx[19+objs] {
					t.Fatal("OBJ palette")
				}
				objs++
			case 0x68:
				if adaptive && frame > 0 {
					last := &ref[(frame-1)%len(ref)]
					actualLine := (p.cyc - p.lcdStart) / cpuLine % 154
					if actualLine < 144 {
						if event >= len(last.raster) || p.a != 128+8*(last.raster[event][0]&7) || p.ly() != 15+(last.raster[event][0]&120) {
							t.Fatalf("raster address frame %d event %d LY %d", frame, event, p.ly())
						}
						break
					}
					if event != len(last.raster) || raster%8 != 0 || restore != 0 {
						t.Fatalf("incomplete raster frame %d events %d/%d", frame, event, len(last.raster))
					}
					event = 0
					if (bank == 0 || (v4 && bank == 2 && p.cyc < expected)) && p.a == 128 {
						restore = 64
						repeats++
						break
					}
				}
				if v3 && !adaptive && p.lcdOn && p.ly() < 144 {
					if frame == 0 || p.a != ref[(frame-1)%len(ref)].fx[2]|128 {
						t.Fatal("raster address")
					}
					break
				}
				if bank != 2 || p.a != 128 {
					t.Fatal("palette address")
				}
				colors = probePacket(&nativeFrame{palette: ref[i].palette}, &maps[i], &maps[i], false)[1:65]
			case 0x69:
				if adaptive && frame > 0 {
					last := &ref[(frame-1)%len(ref)]
					actualLine := (p.cyc - p.lcdStart) / cpuLine % 154
					if restore > 0 {
						var pair [2]byte
						putColor(pair[:], last.palette[0][(64-restore)/2])
						if actualLine < 144 || p.a != pair[restore%2] {
							t.Fatal("repeat top palette")
						}
						restore--
						break
					}
					if actualLine < 144 {
						w := last.raster[event]
						if p.ly() != 15+(w[0]&120) || (p.cyc-p.lcdStart)%cpuLine < 155 || p.a != w[raster%8+1] {
							t.Fatalf("raster data frame %d event %d LY %d dot %d", frame, event, p.ly(), (p.cyc-p.lcdStart)%cpuLine)
						}
						raster++
						if raster%8 == 0 {
							event++
						}
						break
					}
				}
				if v3 && !adaptive && p.lcdOn && p.ly() < 144 {
					ly := p.ly()
					if (ly != 63 && ly != 143) || (p.cyc-p.lcdStart)%cpuLine < 155 {
						t.Fatalf("raster outside HBlank LY=%d", ly)
					}
					last := &ref[(frame-1)%len(ref)]
					expectedByte := last.fx[3+raster%8]
					if ly == 143 {
						c := last.palette[0][int(last.fx[2])/2+raster%8/2]
						var pair [2]byte
						putColor(pair[:], c)
						expectedByte = pair[raster%2]
					}
					if p.a != expectedByte {
						t.Fatalf("raster color at %d", ly)
					}
					raster++
					break
				}
				if col >= len(colors) || colors[col] != p.a {
					t.Fatalf("palette data frame %d bank %d col %d ly %d cyc %d exp %d restore %d", frame, bank, col, p.ly(), p.cyc, expected, restore)
				}
				col++
			case 0x40:
				if p.a == 0 {
					break
				}
				want := byte(0x91)
				if v3 {
					want |= 2
					fx := ref[i].fx
					if ref[i].objV3 {
						oamOK := objs == 64
						for j := range 10 {
							if j < ref[i].objCount {
								if !bytes.Equal(p.oam[4*j:4*j+4], ref[i].objs[j][:]) {
									oamOK = false
								}
							} else if p.oam[4*j] != 0 {
								oamOK = false
							}
						}
						if !oamOK || p.io[0x43] != fx[0] || p.io[0x42] != fx[1] {
							t.Fatalf("v3 sprite/scroll mismatch frame %d objs=%d scroll=%x fx=%x", frame, objs, p.io[0x42:0x44], fx[:2])
						}
						objs = 0
					} else if objs != 12 || !bytes.Equal(p.oam[:8], fx[11:19]) || p.io[0x43] != fx[0] || p.io[0x42] != fx[1] {
						t.Fatalf("sprite/scroll mismatch frame %d objs=%d oam=%x scroll=%x fx=%x", frame, objs, p.oam[:8], p.io[0x42:0x44], fx)
					} else {
						objs = 0
					}
				}
				if double {
					want += byte(frame%2) * 8
				}
				if p.a != want {
					t.Fatalf("wrong visible map %x want %x", p.a, want)
				}
				if (len(updates[i].data) > 0) != (p.hram[8] != 0) {
					t.Fatal("missing update")
				}
				if col != 64 || bank != 2 {
					t.Fatal("incomplete frame")
				}
				if frame == 0 {
					expected = p.cyc + 144*cpuLine
				} else {
					if p.cyc < expected {
						t.Fatal("early presentation")
					}
					maxEnd = max(maxEnd, p.cyc-expected)
					if maxEnd >= 10*cpuLine {
						t.Fatal("VBlank overrun")
					}
					expected += period
				}
				expected += int64(ref[i].ticks()-1) * period
				frame++
				bank, col = 0, 0
			}
		}
		cycles := p.step()
		if p.err != nil {
			t.Fatal(p.err)
		}
		p.tick(cycles)
	}
	if v3 {
		n := 0
		for _, f := range ref {
			if adaptive {
				n += 8 * len(f.raster) * f.ticks()
				if !v4 && (rom[0x1ff7] < 3 || len(f.raster) > 0) {
					repeats -= f.ticks() - 1
				}
			} else {
				n += 32 * f.count
			}
		}
		if !v4 && repeats != 0 {
			t.Fatal("incorrect repeat count")
		}
		if raster != n {
			t.Fatalf("raster %d want %d", raster, n)
		}
	}
	if rom[0x1ff0] != 0 {
		if v4 {
			if rom[0x1ff5] == nativeHybridMode {
				groups := dpcmTotal / nativeGroupSamples
				mu := 0
				for i := range groups {
					mask := rom[audioStart+i/nativeAudioGroups*nativeDPCMBytesPerTick]
					if mask&(0x80>>(i%nativeAudioGroups)) != 0 {
						mu++
					}
				}
				t.Logf("hybrid audio groups: %d DPCM, %d mu-law", groups-mu, mu)
			}
			want := -10
			for _, f := range ref {
				want += 154 * f.ticks()
			}
			if dpcmSample < want {
				t.Fatalf("dpcm samples %d want >= %d", dpcmSample, want)
			}
			if p.late != 0 {
				t.Fatalf("audio jitter: %d late halts", p.late)
			}
			if p.hram[4] != rom[0x1ff1] || p.hram[5] != rom[0x1ff2] || p.hram[6] != rom[0x1ff3] || p.hram[7] != rom[0x1ff4] {
				t.Fatal("dpcm audio rewind")
			}
		} else {
			want := 0
			for _, f := range ref {
				want += 4 * f.ticks()
			}
			if blocks != want {
				t.Fatalf("audio blocks %d want %d", blocks, want)
			}
			if p.hram[6] != rom[0x1ff3] || p.hram[7] != rom[0x1ff4] {
				t.Fatal("audio rewind")
			}
		}
	}
	t.Logf("peak HDMA %d tiles", peak)
	t.Logf("map transfer by M-cycle %d, presentation by %d / %d", maxMapEnd, maxEnd, 10*cpuLine)
}

func TestNativeWave(t *testing.T) {
	frames := spriteClip()[:6]
	ref := make([]nativeFrame, len(frames))

	for i := range ref {
		ref[i].count = 29
		for j := range 32 {
			ref[i].palette[0][j] = [3]int{j * 8, j * 8, j * 8}
		}
	}
	pcm := testAudio(6, 1)
	rom, _, maps, n, err := (NativeOptions{}).packNative(t.Context(), nativePlayer, frames, ref, pcm, 4, 1<<20, nil, true)
	if err != nil || n != 6 || len(rom) < 32768 {
		t.Fatal(n, err)
	}

	probeDecode(t, fixGBHeader(rom), maps)
}

func probeEncode(t *testing.T, player []byte, frames []image.Image, ref []simFrame) ([]byte, int, []probeMap) {
	fs := make([]nativeFrame, len(ref))
	for i, f := range ref {
		fs[i] = nativeFrame{count: f.count, palette: f.palette}
	}
	rom, used, maps, n, err := (NativeOptions{}).packNative(t.Context(), player, frames, fs, nil, 4, 8<<20, nil, true)
	if err != nil || n != len(ref) {
		t.Fatal(n, err)
	}
	for i, f := range fs {
		ref[i].palette = f.palette
	}
	return fixGBHeader(rom), used, maps
}

// Decode the actual banked stream and 2bpp data. Duplicate pixels at the
// offset expected by measureSim so it measures one unblended native image.
func probeDecode(t *testing.T, rom []byte, maps []probeMap) []simFrame {
	t.Helper()
	return probeDecodeTrace(t, rom, maps, nil)
}

func probeDecodeTrace(t *testing.T, rom []byte, maps []probeMap, trace func(end, tiles int)) []simFrame {
	capture := maps == nil
	t.Helper()
	var cur probeMap
	dict := bytes.Clone(rom[0x2000:0x4000])
	var loaded [512]bool
	var out []simFrame
	var updates []testUpdate
	var palette [64]byte
	var objRaw [64]byte
	pos := 16384
	for {
		if rom[pos] == 255 {
			pos = (pos/16384 + 1) * 16384
		}
		if rom[pos] == 0 {
			break
		}
		start := pos
		f := simFrame{count: int(rom[pos]) / 2, native: rom[0x1ff6] >= 2}
		delta := rom[pos]&1 != 0
		pos++
		var edges [39][2]byte
		if rom[0x1ff6] == 3 {
			if rom[0x1ff7] >= 3 {
				f.objV3 = true
				flags := rom[pos]
				pos++
				f.refreshes = 2 * f.count
				if flags&0x80 != 0 {
					f.refreshes++
				}
				for j := range f.splitAt {
					f.splitAt[j] = 144
				}
				if flags&0x08 != 0 {
					last := 0
					var groupCnt [8]int
					for {
						w := rasterWrite(rom[pos : pos+9])
						pos += 9
						y, g := 16+int(w[0]&120), w[0]&7
						if y <= last || y > 136 || groupCnt[g] >= 2 || len(f.raster) >= 12 {
							t.Fatal("bad raster order")
						}
						last = y
						groupCnt[g]++
						if f.splitAt[g] == 144 {
							f.splitAt[g] = byte(y)
						}
						f.raster = append(f.raster, w)
						if len(f.raster) == 1 {
							f.fx[2] = g * 8
							copy(f.fx[3:11], w[1:])
						}
						if w[0]&128 == 0 {
							break
						}
					}
				}
				if flags&0x02 != 0 {
					f.objCount = int(rom[pos])
					pos++
					palMask := rom[pos]
					pos++
					if f.objCount < 1 || f.objCount > 10 {
						t.Fatal("bad objCount")
					}
					for p := range 8 {
						if palMask&(1<<p) != 0 {
							copy(objRaw[8*p+2:8*p+8], rom[pos:pos+6])
							pos += 6
						}
					}
					for j := range f.objCount {
						copy(f.objs[j][:], rom[pos:pos+4])
						pos += 4
					}
				}
				f.objRaw = objRaw
				for p := range 8 {
					for c := 1; c < 4; c++ {
						f.objPal[p][c] = color555(objRaw[8*p+2*c : 8*p+2*c+2])
					}
				}
				if flags&0x01 != 0 {
					sc := rom[pos]
					pos++
					f.fx[0], f.fx[1] = sc&7, (sc>>4)&7
					if f.fx[0] != 0 {
						for j := range 18 {
							copy(edges[j][:], rom[pos:pos+2])
							pos += 2
						}
					}
					if f.fx[1] != 0 {
						for j := 18; j < 38; j++ {
							copy(edges[j][:], rom[pos:pos+2])
							pos += 2
						}
						if f.fx[0] != 0 {
							copy(edges[38][:], rom[pos:pos+2])
							pos += 2
						}
					}
				}
			} else if rom[0x1ff7] == 2 {
				flags := rom[pos]
				pos++
				f.refreshes = 2 * f.count
				if flags&0x80 != 0 {
					f.refreshes++
				}
				for j := range f.splitAt {
					f.splitAt[j] = 144
				}
				if flags&0x08 != 0 {
					last := 0
					for {
						w := rasterWrite(rom[pos : pos+9])
						pos += 9
						y, g := 16+int(w[0]&120), w[0]&7
						if y <= last || y > 136 || f.splitAt[g] != 144 {
							t.Fatal("bad raster order")
						}
						last = y
						f.splitAt[g] = byte(y)
						f.raster = append(f.raster, w)
						if len(f.raster) == 1 {
							f.fx[2] = g * 8
							copy(f.fx[3:11], w[1:])
						}
						if w[0]&128 == 0 {
							break
						}
					}
				}
				if flags&0x02 != 0 {
					copy(f.fx[11:15], rom[pos:pos+4])
					copy(f.fx[19:25], rom[pos+4:pos+10])
					pos += 10
				}
				if flags&0x04 != 0 {
					copy(f.fx[15:19], rom[pos:pos+4])
					copy(f.fx[25:31], rom[pos+4:pos+10])
					pos += 10
				}
				if flags&0x01 != 0 {
					sc := rom[pos]
					pos++
					f.fx[0], f.fx[1] = sc&7, (sc>>4)&7
					if f.fx[0] != 0 {
						for j := range 18 {
							copy(edges[j][:], rom[pos:pos+2])
							pos += 2
						}
					}
					if f.fx[1] != 0 {
						for j := 18; j < 38; j++ {
							copy(edges[j][:], rom[pos:pos+2])
							pos += 2
						}
						if f.fx[0] != 0 {
							copy(edges[38][:], rom[pos:pos+2])
							pos += 2
						}
					}
				}
			} else {
				if rom[0x1ff7] == 1 {
					odd := rom[pos]&0x80 != 0
					f.fx[0] = rom[pos] & 7
					f.fx[1] = rom[pos+1]
					f.refreshes = 2 * f.count
					if odd {
						f.refreshes++
					}
					pos += 2
					for j := range f.splitAt {
						f.splitAt[j] = 144
					}
					last := 0
					for {
						w := rasterWrite(rom[pos : pos+9])
						pos += 9
						y, g := 16+int(w[0]&120), w[0]&7
						if y <= last || y > 136 || f.splitAt[g] != 144 {
							t.Fatal("bad raster order")
						}
						last = y
						f.splitAt[g] = byte(y)
						f.raster = append(f.raster, w)
						if len(f.raster) == 1 {
							f.fx[2] = g * 8
							copy(f.fx[3:11], w[1:])
						}
						if w[0]&128 == 0 {
							break
						}
					}
					copy(f.fx[11:], rom[pos:pos+20])
					pos += 20
				} else {
					copy(f.fx[:], rom[pos:pos+31])
					pos += 31
				}
				if f.fx[0]|f.fx[1] != 0 {
					for j := range edges {
						copy(edges[j][:], rom[pos:pos+2])
						pos += 2
					}
				}
			}
		}
		updates = append(updates, testUpdate{edges: edges})
		for g := range 4 {
			m := byte(255)
			if delta {
				m = rom[pos]
				pos++
			}
			for j := range 8 {
				if m&(1<<j) != 0 {
					copy(palette[g*16+j*2:], rom[pos:pos+2])
					pos += 2
				}
			}
		}
		for i := range 32 {
			v := int(palette[2*i]) | int(palette[2*i+1])<<8
			for j := range 3 {
				x := v >> (5 * j) & 31
				f.palette[0][i][j] = x<<3 | x>>2
			}
		}
		f.palette[1] = f.palette[0]
		for _, w := range f.raster {
			for j := range 4 {
				f.palette[1][4*int(w[0]&7)+j] = color555(w[1+2*j:])
			}
		}
		i := 0
		for rom[pos] != 0 {
			if rom[pos] == 128 {
				pos++
				for g := range 45 {
					m := rom[pos]
					pos++
					for j := range 8 {
						if m&(1<<j) != 0 {
							k := g*8 + j
							cur[k/20*32+k%20] = [2]byte(rom[pos : pos+2])
							pos += 2
						}
					}
				}
				continue
			}
			if rom[pos] == 64 {
				n := 16 * int(rom[pos+1]&127)
				addr := 4096 + int(rom[pos+2])*256 + int(rom[pos+3])
				vblankTiles, streamTiles := v3TileLimits(rom)
				maxTiles := vblankTiles + streamTiles
				if n == 0 || rom[0x1ff6] == 3 && n > maxTiles*16 || rom[0x1ff6] != 3 && n > 96*16 || addr < 272*16 || addr+n > 8192 {
					t.Fatal("invalid cache update")
				}
				u := decodeUpdate(rom, pos)
				u.edges = edges
				updates[len(out)] = u
				copy(dict[addr:], u.data)
				for id := addr / 16; id < (addr+n)/16; id++ {
					loaded[id] = true
				}
				pos = u.end - 1
				break
			}
			op := rom[pos]
			pos++
			n := int(op & 127)
			if op < 128 {
				n &= 63
			}
			if n == 0 || i+n > len(cur) {
				t.Fatal("invalid delta")
			}
			if op >= 64 && op < 128 {
				for j := range n {
					cur[i+j] = [2]byte(rom[pos : pos+2])
				}
				pos += 2
			} else if op < 64 {
				for j := range n {
					cur[i+j] = [2]byte(rom[pos : pos+2])
					pos += 2
				}
			}
			i += n
		}
		pos++
		if capture {
			maps = append(maps, cur)
		}
		if start/16384 != pos/16384 || cur != maps[len(out)] {
			t.Fatal("map or bank mismatch")
		}
		for k, pair := range cur {
			if k%32 >= 20 {
				continue
			}
			attr := pair[1]
			addr := 0x2000 + int(pair[0])*16 + int(attr&8)*512
			if id := (addr - 0x2000) / 16; id >= 272 && rom[0x1ff6] == 2 && !loaded[id] {
				t.Fatalf("uninitialized tile %d at frame %d", id, len(out))
			}
			tile := probeTile(dict[addr-0x2000 : addr-0x2000+16])
			for j := range 64 {
				x, y := k%32*8+j%8, k/32*8+j/8
				tx, ty := j%8, j/8
				if attr&32 != 0 {
					tx = 7 - tx
				}
				if attr&64 != 0 {
					ty = 7 - ty
				}
				v := (attr&7)*4 + tile.pixel(ty*8+tx)
				f.fields[0][y][x] = v
				if x+gbvp3FieldShift < 160 {
					f.fields[1][y][x+gbvp3FieldShift] = v
				}
			}
		}
		if rom[0x1ff6] == 3 {
			renderFX(&f, &cur, edges, dict)
		}
		if trace != nil {
			trace(pos, len(updates[len(out)].data)/16)
		}
		out = append(out, f)
	}
	if len(out) != len(maps) {
		t.Fatal("wrong number of frames")
	}
	checkProbeCPU(t, rom, maps, out, updates)
	return out
}

func TestNativeExport(t *testing.T) {
	dir := os.Getenv("MEDIABOY_WAVE_TEST")
	if dir == "" {
		t.Skip("set MEDIABOY_WAVE_TEST to the Wave_native and Wave_mute ROM directory")
	}
	var prev []simFrame
	for _, name := range []string{"Wave_native.gbc", "Wave_mute.gbc"} {
		rom, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if (rom[0x1ff0] == 1) != (prev == nil) {
			t.Fatal("sound flag")
		}
		got := probeDecode(t, rom, nil)
		if prev != nil {
			if len(got) != len(prev) {
				t.Fatal("different lengths")
			}
			for i := range got {
				if !reflect.DeepEqual(got[i], prev[i]) {
					t.Fatal("audio changed video")
				}
			}
		}
		prev = got
	}
}

func TestBuildNative(t *testing.T) {
	frames := spriteClip()[:4]
	pcm := testAudio(4, 24)
	res, err := BuildNative(t.Context(), frames, pcm, 24, 4, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := probeDecode(t, res.ROM, nil)
	if len(got) != 4 || res.Truncated() || res.ROM[0x1ff0] != 1 {
		t.Fatal("invalid Native result")
	}
	want := nativePCM(pcm, 512)
	pos := (int(res.ROM[0x1ff1])+256*int(res.ROM[0x1ff2])-1)*16384 + int(res.ROM[0x1ff3]) + 256*int(res.ROM[0x1ff4])
	samples := make([]byte, 512)
	for i := 0; i < len(samples); i += 16 {
		pos = unpackWave(res.ROM, pos, samples[i:i+16])
	}
	if !bytes.Equal(samples, want) || bytes.Equal(want, bytes.Repeat([]byte{0x88}, 512)) {
		t.Fatal("missing PCM")
	}
}

// Each frame has 96 unique binary tiles, placed against a constant
// background. The sequence exceeds both the static set and the ring.
func TestNativeDynamic(t *testing.T) {
	var frames []image.Image
	x := uint32(42)
	for range 24 {
		img := solid(color.RGBA{0, 0, 0, 255})
		for y := range 64 {
			for u := range 96 {
				x ^= x << 13
				x ^= x >> 17
				x ^= x << 5
				if x&1 != 0 {
					img.SetRGBA(u, y, color.RGBA{255, 255, 255, 255})
				}
			}
		}
		frames = append(frames, img)
	}
	// Force dictionary playback at the maximum tile upload size.
	res, err := BuildNative(t.Context(), frames, bytes.Repeat([]byte{128}, 2*audioRate), 24, 0, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ROM[0x1ff5] != 1 {
		t.Fatal("expected dictionary playback")
	}
	got := probeDecode(t, res.ROM, nil)
	if m := measureSim(frames, 24, got); m.ssim < 0.99999 {
		t.Fatalf("lost binary detail after cache wrap: %.6f", m.ssim)
	}
}

func TestNativeProbe(t *testing.T) {
	dir := os.Getenv("MEDIABOY_NATIVE")
	if dir == "" {
		t.Skip("set MEDIABOY_NATIVE to a directory with native.bin")
	}
	bin, err := os.ReadFile(filepath.Join(dir, "native.bin"))
	if err != nil || len(bin) != 16384 {
		t.Fatalf("expected 16 KiB native.bin, got %d bytes (%v)", len(bin), err)
	}
	clips := testClips()[:3]
	var stripes []image.Image
	for i := range 24 {
		img := image.NewRGBA(image.Rect(0, 0, 160, 144))
		for y := range 144 {
			for x := range 160 {
				v := byte(255 * (x / (1 + y/36) % 2))
				if x/8 == i {
					v = 0
				}
				img.SetRGBA(x, y, color.RGBA{v, v, v, 255})
			}
		}
		stripes = append(stripes, img)
	}
	clips = append(clips, testClip{"lines", stripes, 24, 8})
	m := clips[0].frames
	clips = append(clips, testClip{"banks", append(m[:len(m):len(m)], m...), 24, 8})
	clips = append(clips, testClip{"sprite", spriteClip(), 24, 8})
	if os.Getenv("MEDIABOY_CLIP") != "" {
		frames, _, _, _ := clipEnv(t)
		clips = append(clips, testClip{"clip", frames, 24, 8})
	}
	for _, c := range clips {
		t.Run(c.name, func(t *testing.T) {
			res, err := BuildROM(t.Context(), c.frames, nil, c.fps, 4, 8, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			sim, _, st := simulateGBVP3(t, res.ROM)
			timeline := simTimeline(sim)
			var ref []simFrame
			unit := 0
			for i := range c.frames {
				next := int(float64(i+1) * (gbFPSConst / 2 / c.fps))
				if next <= unit || next-unit > 127 {
					t.Fatal("unsupported probe cadence")
				}
				f := sim[timeline[unit]]
				f.count = next - unit
				ref = append(ref, f)
				unit = next
			}
			rom, used, maps := probeEncode(t, bin, c.frames, ref)
			decoded := probeDecode(t, rom, maps)
			if c.name == "banks" && len(rom) <= 32768 {
				t.Fatal("bank transition not exercised")
			}

			for i, f := range decoded {
				if f.count != ref[i].count || f.palette != ref[i].palette {
					t.Fatal("frame header mismatch")
				}
			}
			a, b := measureSim(c.frames, c.fps, sim), measureSim(c.frames, c.fps, decoded)
			if c.name == "lines" && b.ssim < 0.99999 {
				t.Error("one-pixel lines lost")
			}
			t.Logf("bytes %d -> %d, ROM %d -> %d, SSIM %.5f -> %.5f, PSNR %.2f -> %.2f", st.videoBytes, used, len(res.ROM), len(rom), a.ssim, b.ssim, a.psnrAvg, b.psnrAvg)
			for name, data := range map[string][]byte{"GBVP3": res.ROM, "Native": rom} {
				if err := os.WriteFile(filepath.Join(dir, name+"-"+c.name+".gbc"), data, 0644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
func unpackWave(rom []byte, pos int, out []byte) int {
	if rom[0x1ff5] == 0 {
		copy(out, rom[pos:pos+16])
		return pos + 16
	}
	mask := rom[pos]
	pos++
	for j := range 8 {
		a := rom[pos]
		pos++
		if mask&(1<<j) != 0 {
			out[2*j], out[2*j+1] = rom[0x1000+int(a)], rom[0x1100+int(a)]
		} else {
			out[2*j], out[2*j+1] = a, rom[pos]
			pos++
		}
	}
	if pos%16384 >= 0x3ff0 {
		pos = (pos + 16) &^ 16383
	}
	return pos
}

type testUpdate struct {
	edges     [39][2]byte
	addr, end int
	data      []byte
}

func decodeUpdate(rom []byte, pos int) testUpdate {
	count := rom[pos+1]
	u := testUpdate{addr: int(rom[pos+2])*256 + int(rom[pos+3]), end: pos + 4}
	next := func() byte { x := rom[u.end]; u.end++; return x }
	var flags byte
	for i := 0; i < int(count&127); i++ {
		if i%4 == 0 && count >= 128 {
			flags = next()
		}
		var tile probeTile
		switch flags & 3 {
		case 0:
			for j := range tile {
				tile[j] = next()
			}
		case 1:
			mask := next()
			for j := range 8 {
				if mask&(1<<j) == 0 {
					tile[2*j], tile[2*j+1] = next(), next()
				} else {
					k := int(next())
					tile[2*j], tile[2*j+1] = rom[0x1200+k], rom[0x1300+k]
				}
			}
		default:
			for p := range 2 {
				m, v := next(), byte(0)
				for j := range 8 {
					if m&(1<<j) != 0 {
						v = next()
					}
					tile[j*2+p] = v
					if p == 1 && flags&3 == 3 {
						tile[j*2+1] ^= tile[j*2]
					}
				}
			}
		}
		flags >>= 2
		u.data = append(u.data, tile[:]...)
	}
	return u
}

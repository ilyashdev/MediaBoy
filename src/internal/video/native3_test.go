package video

import (
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"os"
	"strings"
	"testing"
)

func color555(b []byte) (c [3]int) {
	x := int(b[0]) + int(b[1])*256
	for j := range c {
		a := x >> (5 * j) & 31
		c[j] = a*8 + a/4
	}
	return
}
func renderFX(f *simFrame, cur *probeMap, edges [39][2]byte, dict []byte) {
	fx := f.fx
	if f.raster == nil {
		for j := range 4 {
			f.palette[1][int(fx[2])/2+j] = color555(fx[3+2*j:])
		}
	}
	pixel := func(pair [2]byte, x, y int) byte {
		attr := pair[1]
		off := int(pair[0])*16 + int(attr&8)*512
		if attr&32 != 0 {
			x ^= 7
		}
		if attr&64 != 0 {
			y ^= 7
		}
		return probeTile(dict[off : off+16]).pixel((y&7)*8 + x%8)
	}
	for y := range 144 {
		for x := range 160 {
			u, v := x+int(fx[0]), y+int(fx[1])
			var p [2]byte
			switch {
			case v >= 144:
				p = edges[18+u/8]
			case u >= 160:
				p = edges[v/8]
			default:
				p = cur[v/8*32+u/8]
			}
			f.fields[0][y][x] = (p[1]&7)*4 + pixel(p, u, v)
		}
	}
	if f.objV3 {
		for j := f.objCount - 1; j >= 0; j-- {
			b := f.objs[j]
			if b[0] == 0 {
				continue
			}
			p := [2]byte{b[2], b[3]}
			pal := b[3] & 7
			for k := range 64 {
				x, y := int(b[1])-8+k%8, int(b[0])-16+k/8
				if x < 0 || y < 0 || x >= 160 || y >= 144 {
					continue
				}
				if v := pixel(p, k%8, k/8); v != 0 {
					f.fields[0][y][x] = 32 + 4*pal + v
				}
			}
		}
		return
	}
	for j := range 2 {
		b := fx[11+4*j:]
		p := [2]byte{b[2], b[3]}
		for k := range 64 {
			x, y := int(b[1])-8+k%8, int(b[0])-16+k/8
			if x < 0 || y < 0 || x >= 160 || y >= 144 {
				continue
			}
			if v := pixel(p, k%8, k/8); v != 0 {
				f.fields[0][y][x] = 31 + 3*byte(j) + v
			}
		}
	}
}
func TestNative3(t *testing.T) {
	var frames []image.Image
	for f := range 7 {
		img := image.NewRGBA(image.Rect(0, 0, 160, 144))
		for y := range 144 {
			for x := range 160 {
				v := byte((x+f*2)*37 + (y+f)*67 + (x+f*2)*(y+f))
				img.SetRGBA(x, y, color.RGBA{v, v * 17, 255 - v, 255})
			}
		}
		frames = append(frames, img)
	}
	for _, tc := range []struct {
		name     string
		ch3      bool
		wantPeak int
		wantFX   byte
	}{
		{"dpcm", false, nativeMaxTiles, 4},
		{"ch3", true, nativeMaxTilesCH3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, pcm := range [][]byte{nil, testAudio(len(frames), 24)} {
				res, err := (NativeOptions{V3: true, CH3Audio: tc.ch3}).Build(t.Context(), frames, pcm, 24, 0, 1, nil)
				if err != nil {
					t.Fatal(err)
				}
				if res.ROM[0x1ff7] != tc.wantFX {
					t.Fatalf("$1ff7 = %d, want %d", res.ROM[0x1ff7], tc.wantFX)
				}
				peak := 0
				seq := probeDecodeTrace(t, res.ROM, nil, func(_ int, n int) {
					peak = max(peak, n)
				})
				if peak != tc.wantPeak {
					t.Fatalf("peak upload %d, want %d", peak, tc.wantPeak)
				}
				if len(seq) != len(frames) || seq[1].fx[0] != 2 || seq[1].fx[1] != 1 {
					t.Fatal("motion compensation")
				}
			}
		})
	}
}

func TestNative3CH3NearAudio(t *testing.T) {
	frames := spriteClip()[:6]
	pcm := testAudio(len(frames), 24)
	res, err := (NativeOptions{V3: true, CH3Audio: true, NearAudio: true}).Build(t.Context(), frames, pcm, 24, 4, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ROM[0x1ff7] != 3 {
		t.Fatalf("$1ff7 = %d, want 3", res.ROM[0x1ff7])
	}
	if res.ROM[0x1ff5] >= 2 {
		t.Fatal("expected CH3 wave audio, got DPCM")
	}
	seq := probeDecode(t, res.ROM, nil)
	if len(seq) != len(frames) {
		t.Fatalf("decoded %d frames, want %d", len(seq), len(frames))
	}
}
func TestNative3Export(t *testing.T) {
	path := os.Getenv("MEDIABOY_V3_ROM")
	if path == "" {
		t.Skip("set MEDIABOY_V3_ROM")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	vblank, _ := v3TileLimits(data)
	var total, streamed, extra, peak, end int
	var histogram [128]int
	seq := probeDecodeTrace(t, data, nil, func(pos int, n int) {
		end = pos
		total += n
		histogram[n]++
		peak = max(peak, n)
		if n > vblank {
			streamed++
			extra += n - vblank
		}
	})
	used := end + 1
	if data[0x1ff0] != 0 {
		used = (int(data[0x1ff1])+256*int(data[0x1ff2]))*16384 + int(data[0x1ff3]) + 256*int(data[0x1ff4]) - 16384
		if data[0x1ff5] >= 2 {
			size := nativeDPCMSamplesPerTick / 2
			if data[0x1ff5] == nativeHybridMode {
				size = nativeDPCMBytesPerTick
			}
			for _, f := range seq {
				used += size * f.ticks()
			}
		} else {
			var samples [16]byte
			for _, f := range seq {
				for range 4 * f.ticks() {
					used = unpackWave(data, used, samples[:])
				}
			}
		}
	}
	t.Logf("video bytes including bank padding %d, ROM end %d of %d", end-16384, used, len(data))
	above120 := 0
	for _, count := range histogram[121:] {
		above120 += count
	}
	t.Logf("average %.3f tiles, %d frames at peak, %d frames above 120", float64(total)/float64(len(seq)), histogram[peak], above120)
	t.Logf("%d tiles, peak %d, HDMA %d tiles in %d frames", total, peak, extra, streamed)
	if log := os.Getenv("MEDIABOY_SAMEBOY"); log != "" {
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		actual := strings.Fields(string(data))
		var expected []string
		var pixels [160 * 144 * 3]byte
		for i := range seq {
			for y := range 144 {
				for x := range 160 {
					c := simPixel(&seq[i], x, y)
					for j := range c {
						pixels[(160*y+x)*3+j] = byte(c[j]) >> 3
					}
				}
			}
			hash := fmt.Sprintf("%08x", crc32.ChecksumIEEE(pixels[:]))
			for range seq[i].ticks() {
				expected = append(expected, hash)
			}
		}
		best, at := 0, 0
		for start := 0; start < 300 && start+len(expected) <= len(actual); start++ {
			same := 0
			for i, v := range actual[start:] {
				if v == expected[i%len(expected)] {
					same++
				}
			}
			if same > 0 && (best == 0 || same*(len(actual)-at) > best*(len(actual)-start)) {
				best, at = same, start
			}
		}
		if best == 0 || len(actual)-at < len(expected)+1 {
			t.Fatal("capture must include loop restart")
		}
		// The initial LCD enable on CGB can leave the preceding white boot
		// screen visible for one refresh. Never allow this on loop restart.
		skip := 0
		if at > 0 && actual[at] == "17e6244b" && actual[at-1] == actual[at] && expected[0] != actual[at] {
			skip = 1
			t.Log("first LCD refresh remains boot white")
		}
		for i := skip; i < len(actual)-at; i++ {
			if v := actual[at+i]; v != expected[i%len(expected)] {
				t.Fatalf("frame %d got %s want %s", i, v, expected[i%len(expected)])
			}
		}
		t.Logf("SameBoy matched %d visible refreshes, start %d, period %d", best, at+skip, len(expected))
	}
	var moved, split, obj int
	var changes [13]int
	for _, f := range seq {
		changes[len(f.raster)]++
		if f.fx[0]|f.fx[1] != 0 {
			moved++
		}
		if f.palette[0] != f.palette[1] {
			split++
		}
		if f.objCount > 0 || f.fx[11] > 0 {
			obj++
		}
	}
	t.Logf("frames by raster writes 0..12: %v", changes)
	t.Logf("frames %d scroll %d split %d sprites %d", len(seq), moved, split, obj)
}
func TestNative3Lookahead(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 160, 144))
	var pal [32][3]int
	pal[1] = [3]int{255, 255, 255}
	for i := range 8 {
		img.SetRGBA(i, i, color.RGBA{255, 255, 255, 255})
	}
	v := probeVariants(make([]probeTile, 272))
	var cur probeMap
	var free earlySlots
	tiles := free.preload(img, pal, v, &cur, nil, 8)
	if len(tiles) != 1 {
		t.Fatalf("expected one diagonal, got %d", len(tiles))
	}
	for i := range 240 {
		cur[i] = [2]byte{byte(i + 16), 8}
	}
	v = probeVariants(make([]probeTile, 512))
	if got := free.preload(img, pal, v, &cur, nil, 8); len(got) != 0 {
		t.Fatal("evicted visible tile during lookahead")
	}
}

// More unique low-contrast contours than the static dictionary holds.
// With spare ROM, the first frame should use the dynamic cache too.
func TestNative3WeakContours(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for k := range 360 {
		for j := range 64 {
			v := byte(107)
			if j%8 < 2+((k>>(2*(j/8)))&3) || j/8 == 7 && j%8 < 7 {
				v = 123
			}
			img.SetRGBA(k%20*8+j%8, k/20*8+j/8, color.RGBA{v, v, v, 255})
		}
	}
	res, err := (NativeOptions{V3: true}).Build(t.Context(), []image.Image{img}, nil, 24, 4, 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	seq := probeDecode(t, res.ROM, nil)
	misses := 0
	for y := range 144 {
		for x := range 160 {
			if abs8(simPixel(&seq[0], x, y)[0]-int(img.RGBAAt(x, y).R)) > 5 {
				misses++
			}
		}
	}
	t.Logf("%d missed pixels", misses)
	if misses > 65 {
		t.Fatal("lost weak contours with free tile slots")
	}
}

func TestNative3Seams(t *testing.T) {
	// Only the touching column of the left tile is light. The right
	// tile has an exact match and a slightly lighter alternative.
	img := image.NewRGBA(image.Rect(0, 0, 160, 144))
	var pal [32][3]int
	pal[1] = [3]int{24, 24, 24}
	var tile probeTile
	tile.put(3*8+7, 1)
	v := probeVariants([]probeTile{tile})
	var cur probeMap
	var d probeCosts
	seamCosts(&d, img, 1, pal, &cur, v)
	if d[0][24] <= d[1][24] || d[0][25] != 0 || d[0][16] != 0 {
		t.Fatal("wrong neighbor or interior penalty")
	}
	img.SetRGBA(7, 3, color.RGBA{128, 128, 128, 255})
	d = probeCosts{}
	seamCosts(&d, img, 1, pal, &cur, v)
	if d[0][24] != 0 || d[1][24] != 0 {
		t.Fatal("penalized a real contour")
	}
}

func TestNative3RecycledUpload(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for i := range 8 {
		img.SetRGBA(8+i, i, color.RGBA{255, 255, 255, 255})
	}
	var pal [32][3]int
	pal[1] = [3]int{255, 255, 255}
	const cursor = 272
	v := probeVariants(make([]probeTile, cursor+2))
	var cur probeMap
	cur[0], cur[2] = [2]byte{16, 8}, [2]byte{16, 8}
	updates := make([]probeTile, 2)
	retuneTiles(img, pal, &cur, v, cursor, updates)
	if updates[0] != (probeTile{}) || cur[1][0] != 17 || cur[1][1]&8 == 0 {
		t.Fatal("expected unused upload, preserved shared tile")
	}
	for i, x := range pattern(v, cur[1]).pixels {
		if (x == 1) != (i%8 == i/8) {
			t.Fatal("wrong orientation", i)
		}
	}
	// With no free slots, release a private upload that has an
	// identical static replacement. Neither cell may depend on stale data.
	cur = probeMap{}
	cur[0] = [2]byte{16, 8}
	v = probeVariants(make([]probeTile, cursor+1))
	retuneTiles(img, pal, &cur, v, cursor, updates[:1])
	if cur[0][1]&8 != 0 || cur[1][0] != 16 || cur[1][1]&8 == 0 || pattern(v, cur[1]).pixels[0] != 1 {
		t.Fatal("failed to move redundant upload to the missing contour")
	}
}

func TestNative3EarlySlots(t *testing.T) {
	var prev probeMap
	prev[0] = [2]byte{16, 8}
	fx := &nativeFX{sx: 1, sy: 0, objCount: 2}
	fx.objs[0][2], fx.objs[0][3] = 17, 8
	fx.objs[1][2], fx.objs[1][3] = 18, 8
	fx.edges[38] = [2]byte{19, 8}
	free := availableSlots(&prev, fx)
	for i := 272; i < 276; i++ {
		if free[i] != 0 {
			t.Fatalf("slot %d visible", i)
		}
	}
	if free.capacity(275) != nativeVBlankTiles || free.capacity(276) != nativeMaxTiles {
		t.Fatal("uninitialized gap")
	}
	for i := range prev {
		prev[i] = [2]byte{byte(i), 8}
	}
	free = availableSlots(&prev, fx)
	if free.capacity(512) != nativeVBlankTiles {
		t.Fatal("full cache must use only GDMA")
	}
}

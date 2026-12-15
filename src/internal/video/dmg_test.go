package video

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"math"
	"os"
	"strings"
	"testing"
)

// Read packets independently of the encoder. Check bank containment,
// initialized tile references, loop closure and refresh counts.
func dmgTimeline(t *testing.T, rom []byte) []string {
	t.Helper()
	stride := 32
	if rom[0x1ff1] >= 1 {
		stride = 20
	}
	shared := bytes.Clone(rom[0x2000:0x2800])
	var pages [2][128 * 16]byte
	var vramMaps [2][18 * 20]byte
	var valid [2]int
	slot := 0
	var pictures, peak, loaded, used, sharedLoaded int
	read := func(at int) (int, int, string) {
		start := at
		ticks := int(rom[at])
		at++
		if ticks < 3 || ticks > 60 {
			t.Fatalf("ticks %d at %x", ticks, start)
		}
		var tiles, ids []byte
		uploads := 0
		var busy [128]bool
		for _, id := range vramMaps[slot^1] {
			if id >= 128 {
				busy[id-128] = true
			}
		}
		if rom[0x1ff1] >= 2 {
			ids = vramMaps[slot][:]
		}
		for i := range ticks * 4 {
			if rom[0x1ff0] != 0 {
				at += 16
			}
			code := rom[at]
			at++
			if rom[0x1ff1] >= 2 && i >= 9 && i < 12 {
				if code&1 == 0 || (code&128 != 0) != (i == 9) {
					t.Fatalf("chunk %d code %x", i, code)
				}
				mask := (code >> 1) & 63
				r0 := (i - 9) * 6
				for r := range 6 {
					if mask&(1<<r) != 0 {
						copy(vramMaps[slot][(r0+r)*20:(r0+r+1)*20], rom[at:at+20])
						at += 20
					}
				}
				continue
			}
			if rom[0x1ff1] == 3 && i >= 12 && code != 0 {
				count := int(code&127) / 2
				if code&129 != 128 || count == 0 || count > 15 || i%4 == 3 && count > 13 {
					t.Fatalf("shared chunk %d code %x", i, code)
				}
				for range count {
					id := int(rom[at])
					if id >= 128 || busy[id] {
						t.Fatalf("shared overwrite at %x slot %d", at, id)
					}
					busy[id] = true
					copy(shared[id*16:], rom[at+1:at+17])
					at += 17
					uploads++
				}
				continue
			}
			size := int(code&127) * 8
			maxBytes := 192
			if stride == 20 && i < 9 {
				maxBytes = 240
				if i%4 == 3 {
					maxBytes = 208
				}
			}
			if size > maxBytes || i < 9 && size%16 != 0 || i >= 9 && i < 12 && size != 6*stride || i >= 12 && size != 0 || (code&128 != 0) != (i == 9) {
				t.Fatalf("chunk %d code %x", i, code)
			}
			if i < 9 {
				tiles = append(tiles, rom[at:at+size]...)
			} else {
				ids = append(ids, rom[at:at+size]...)
			}
			at += size
		}
		if at/16384 != start/16384 || len(ids) != stride*18 || len(tiles) > 128*16 {
			t.Fatal("bad packet")
		}
		copy(pages[slot][:], tiles)
		valid[slot] = max(valid[slot], len(tiles)/16)
		if start >= 16384 {
			pictures++
			peak = max(peak, len(tiles)/16+uploads)
			loaded += len(tiles)/16 + uploads
			sharedLoaded += uploads
			used = at + 1
		}
		var pixels [160 * 144]byte
		for k := range 360 {
			id := int(ids[k/20*stride+k%20])
			var src []byte
			if id >= 128 {
				src = shared
				id -= 128
				if id*16 >= len(src) {
					t.Fatal("uninitialized shared tile")
				}
			} else {
				if id >= valid[slot] {
					t.Fatalf("uninitialized private tile %d (valid %d)", id, valid[slot])
				}
				src = pages[slot][:]
			}
			p := probeTile(src[id*16:])
			for j := range 64 {
				pixels[(k/20*8+j/8)*160+k%20*8+j%8] = 255 - 85*p.pixel(j)
			}
		}
		slot ^= 1
		return at, ticks, fmt.Sprintf("%08x", crc32.ChecksumIEEE(pixels[:]))
	}
	_, _, first := read(0x2800)
	current := first
	var timeline []string
	for pos := 16384; rom[pos] != 0; {
		if rom[pos] == 255 {
			pos = (pos/16384 + 1) * 16384
			continue
		}
		end, ticks, next := read(pos)
		for range ticks {
			timeline = append(timeline, current)
		}
		current, pos = next, end
	}
	if current != first {
		t.Fatal("loop mismatch")
	}
	t.Logf("DMG pictures %d, average %.2f tiles, peak %d, ROM end %d of %d, shared uploads %d", pictures, float64(loaded)/float64(pictures), peak, used, len(rom), sharedLoaded)
	return timeline
}

func TestDMG(t *testing.T) {
	for a := range 4 {
		for b := range 4 {
			var x, y probeTile
			x.put(0, byte(a))
			y.put(0, byte(b))
			if dmgPlanes(x).distance(dmgPlanes(y)) != (a-b)*(a-b) {
				t.Fatal(a, b)
			}
		}
	}
	var frames []image.Image
	for f := range 25 {
		img := image.NewRGBA(image.Rect(0, 0, 160, 144))
		for y := range 144 {
			for x := range 160 {
				v := byte(x*y + f*13)
				img.SetRGBA(x, y, color.RGBA{v, v, v, 255})
			}
		}
		frames = append(frames, img)
	}
	for _, pcm := range [][]byte{nil, bytes.Repeat([]byte{120, 170}, 10000)} {
		res, err := (NativeOptions{DMG: true}).Build(t.Context(), frames, pcm, 25, 4, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Truncated() || res.Banks < 2 || res.ROM[0x143] != 0 || ROMExtension(res.ROM) != ".gb" || (res.ROM[0x1ff0] != 0) != (pcm != nil) {
			t.Fatal("cartridge")
		}
		if n := len(dmgTimeline(t, res.ROM)); n != 60 {
			t.Fatal(n)
		}
	}
}

func TestDMGExport(t *testing.T) {
	path := os.Getenv("MEDIABOY_DMG_ROM")
	if path == "" {
		t.Skip("set MEDIABOY_DMG_ROM and MEDIABOY_DMG_DISPLAY")
	}
	rom, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	expected := dmgTimeline(t, rom)
	log, err := os.ReadFile(os.Getenv("MEDIABOY_DMG_DISPLAY"))
	if err != nil {
		t.Fatal(err)
	}
	actual := strings.Fields(string(log))
	for start := 0; start+len(expected) < len(actual); start++ {
		match := true
		for i, v := range actual[start:] {
			if v != expected[i%len(expected)] {
				match = false
				break
			}
		}
		if match {
			t.Logf("matched %d refreshes, period %d, start %d", len(actual)-start, len(expected), start)
			return
		}
	}
	t.Fatalf("no matching loop, first hash %s, period %d", expected[0], len(expected))
}

func TestDMGTrim(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 160, 144))
	frames := make([]image.Image, 300)
	for i := range frames {
		frames[i] = img
	}
	res, err := (NativeOptions{DMG: true}).Build(t.Context(), frames, []byte{128, 128}, 1, 4, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated() || res.Used > 1<<20 || len(res.ROM) != 1<<20 || res.FramesUsed < 150 {
		t.Fatalf("used %d frames, %d bytes", res.FramesUsed, res.Used)
	}
	if got := len(dmgTimeline(t, res.ROM)); got != res.FramesUsed*int(math.Round(300*gbFPSConst))/300 {
		t.Fatal(got)
	}
}

func TestDMGAutoDetail(t *testing.T) {
	picture := image.Rect(0, 27, 160, 117)
	frame := func(lo, hi byte) image.Image {
		img := image.NewRGBA(image.Rect(0, 0, 160, 144))
		for y := range 144 {
			for x := range 160 {
				v := byte(0)
				if image.Pt(x, y).In(picture) {
					v = lo
					if x >= 80 {
						v = hi
					}
				}
				img.SetRGBA(x, y, color.RGBA{v, v, v, 255})
			}
		}
		return img
	}
	soft := frame(90, 160)
	flat := frame(210, 210)
	seq := []image.Image{soft, frame(91, 161), flat}
	if err := autoDetail(t.Context(), seq, picture, 25, 55); err != nil {
		t.Fatal(err)
	}
	level := func(img image.Image, x, y int) int { return rgbAt(img, x, y)[0] }
	if level(seq[0], 110, 60)-level(seq[0], 20, 60) <= 70 {
		t.Fatal("low contrast frame was not enhanced")
	}
	if level(seq[1], 20, 60)-level(seq[0], 20, 60) > 3 {
		t.Fatal("abrupt contrast change")
	}
	if level(seq[2], 20, 60) != 210 || level(seq[0], 20, 15) != 0 {
		t.Fatal("scene reset or letterbox")
	}
	disabled := []image.Image{soft}
	if err := autoDetail(t.Context(), disabled, picture, 0, 0); err != nil || disabled[0] != soft {
		t.Fatal("disabled sliders")
	}
}

func TestDMGFourShadesAndPlayer(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for y := range 144 {
		for x := range 160 {
			v := byte(x / 40 * 85)
			img.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	preview := DMGPreview(img)
	for i, c := range preview.Pix {
		if c != byte((i%160)/40*85) {
			t.Fatalf("shade at %d: %d", i, c)
		}
	}
	frames := []image.Image{img}
	r, err := (NativeOptions{V3: true, DMG: true}).Build(t.Context(), frames, nil, 24, 4, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.ROM[0x143] != 0 || r.ROM[0x1ff1] != 3 || !bytes.Equal(r.ROM[0x150:0x1ff0], dmgPlayer[0x150:0x1ff0]) {
		t.Fatal("wrong DMG player")
	}
	if dmgTimeline(t, r.ROM)[0] != fmt.Sprintf("%08x", crc32.ChecksumIEEE(preview.Pix)) {
		t.Fatal("wrong displayed shades")
	}
	cgb, err := (NativeOptions{V3: true}).Build(t.Context(), frames, nil, 24, 4, 1, nil)
	if err != nil || cgb.ROM[0x143] != 0xc0 || cgb.ROM[0x1ff6] != 3 {
		t.Fatal("wrong CGB player", err)
	}
}

func TestDMGDurationUnderBudget(t *testing.T) {
	// Dense images need the packet budget to keep the end of the sequence.
	frames := make([]image.Image, 650)
	seed := uint32(42)
	for i := range frames {
		img := image.NewRGBA(image.Rect(0, 0, 160, 144))
		for j := 0; j < len(img.Pix); j += 4 {
			seed = seed*1664525 + 1013904223
			v := byte(seed >> 24)
			img.Pix[j], img.Pix[j+1], img.Pix[j+2], img.Pix[j+3] = v, v, v, 255
		}
		frames[i] = img
	}
	r, err := (NativeOptions{DMG: true}).Build(t.Context(), frames, []byte{120, 160}, 24, 4, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := int(math.Round(float64(len(frames)) * gbFPSConst / 24))
	if r.Truncated() || r.Used > 1<<20 || len(dmgTimeline(t, r.ROM)) != want {
		t.Fatalf("frames %d/%d, used %d", r.FramesUsed, r.FramesTotal, r.Used)
	}
}

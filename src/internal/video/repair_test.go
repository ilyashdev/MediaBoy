package video

import (
	"image"
	"image/color"
	"math"
	"testing"
)

func TestSequenceAnalysis(t *testing.T) {
	if seq, err := analyzeSequence(t.Context(), 0, nil); err != nil || seq != nil {
		t.Fatalf("empty analyzeSequence = (%v, %v)", seq, err)
	}

	// Build 6 frames: 0..2 static, 3..5 scene cut with coherent pan.
	base := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for y := range 144 {
		for x := range 160 {
			v := byte((x*7 + y*11) % 256)
			base.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	cutImg := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for y := range 144 {
		for x := range 160 {
			v := byte(255 - ((x*13 + y*5) % 256))
			if x%16 < 8 {
				v = 240
			} else {
				v = 16
			}
			cutImg.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	panImg := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for y := range 144 {
		for x := range 160 {
			sx := max(0, min(159, x+2))
			sy := max(0, min(143, y+1))
			panImg.SetRGBA(x, y, cutImg.RGBAAt(sx, sy))
		}
	}
	frames := []image.Image{base, base, base, cutImg, panImg, panImg}
	seq, err := analyzeSequence(t.Context(), len(frames), func(i int) image.Image { return frames[i] })
	if err != nil {
		t.Fatal(err)
	}
	if !seq[0].cut || seq[1].cut || seq[2].cut {
		t.Fatalf("unexpected cut flags on static prefix: %+v", []bool{seq[0].cut, seq[1].cut, seq[2].cut})
	}
	if seq[0].hold[0] != 2 || seq[1].hold[0] != 1 {
		t.Fatalf("unexpected hold counts: f0=%d f1=%d", seq[0].hold[0], seq[1].hold[0])
	}
	if !seq[3].cut || seq[2].hold[0] != 0 {
		t.Fatalf("scene cut did not trigger or reset hold: cut=%v prevHold=%d", seq[3].cut, seq[2].hold[0])
	}
	if seq[4].cut {
		t.Fatal("coherent pan misclassified as scene cut")
	}

	// localMotion tracks shifted textured block and ignores flat block.
	cur := solid(color.RGBA{20, 20, 20, 255})
	prev := solid(color.RGBA{20, 20, 20, 255})
	for y := 24; y < 48; y++ {
		for x := 24; x < 48; x++ {
			v := byte(((x * 37) ^ (y * 53)) & 255)
			prev.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	for y := 28; y < 44; y++ {
		for x := 28; x < 44; x++ {
			cur.SetRGBA(x, y, prev.RGBAAt(x+2, y-1))
		}
	}
	if m := localMotion(cur, prev, 0, 0); m != (image.Point{}) {
		t.Fatalf("flat block reported motion %v", m)
	}
	if m := localMotion(cur, prev, 32, 32); m != image.Pt(2, -1) {
		t.Fatalf("localMotion = %v want (2,-1)", m)
	}
}

func TestEffectsSecondSplitAndExtraColors(t *testing.T) {
	// Create a 3-band image where group 0 must split twice (at y=48 and y=96).
	src := image.NewRGBA(image.Rect(0, 0, 160, 144))
	bandColor := func(y int) color.RGBA {
		switch {
		case y < 48:
			return color.RGBA{248, 0, 0, 255}
		case y < 96:
			return color.RGBA{0, 248, 0, 255}
		default:
			return color.RGBA{0, 0, 248, 255}
		}
	}
	for y := range 144 {
		c := bandColor(y)
		for x := range 160 {
			src.SetRGBA(x, y, c)
		}
	}
	var f nativeFrame
	f.count = 1
	f.refreshes = 2
	f.palette[0][0] = [3]int{248, 0, 0}
	var cur probeMap
	v := probeVariants([]probeTile{{}})
	_, writes := effects(src, nil, nil, image.Point{}, &f, &cur, v, nil, 2, false, false, 272, nil)
	if len(writes) != 2 {
		t.Fatalf("got %d writes want 2", len(writes))
	}
	if (writes[0][0]&7) != 0 || (writes[1][0]&7) != 0 {
		t.Fatalf("expected both writes on group 0, got %v", writes)
	}
	rows := buildRowPalettesWrites(f.palette[0], writes, image.Point{}, false)
	for _, y := range []int{10, 64, 120} {
		want := bandColor(y)
		got := rows[y][0]
		if abs8(got[0]-int(want.R)) > 1 || abs8(got[1]-int(want.G)) > 1 || abs8(got[2]-int(want.B)) > 1 {
			t.Fatalf("y=%d palette got %v want %v", y, got, want)
		}
	}

	// extraColorsWrites must emit at most one new write per group.
	choices := extraColorsWrites(src, nil, nil, &cur, v, &nativeFX{}, [32][3]int{}, nil, false, false)
	var seenGroup [8]bool
	for _, ch := range choices {
		g := ch.write[0] & 7
		if seenGroup[g] {
			t.Fatalf("extraColorsWrites emitted multiple writes for group %d", g)
		}
		seenGroup[g] = true
	}
}

func TestRepairCGBAndDMG(t *testing.T) {
	// Multi-frame V3 CGB clip with DPCM audio exercises repairCGB + probeDecode + checkProbeCPU.
	frames := spriteClip()[:6]
	pcm := make([]byte, 2*audioRate)
	for i := range audioRate {
		v := byte(math.Round(128 + 60*math.Sin(2*math.Pi*440*float64(i)/audioRate)))
		pcm[2*i], pcm[2*i+1] = v, v
	}
	res, err := (NativeOptions{V3: true}).Build(t.Context(), frames, pcm, 24, 4, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	decoded := probeDecode(t, res.ROM, nil)
	if len(decoded) != len(frames) {
		t.Fatalf("decoded %d frames want %d", len(decoded), len(frames))
	}

	// Direct repairCGB test: deduplicate identical uploaded tiles and respect tight limit via fitRepairs.
	img := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for k := range 4 {
		for y := range 8 {
			for x := range 8 {
				if x == y {
					img.SetRGBA(k*8+x, y, color.RGBA{255, 255, 255, 255})
				}
			}
		}
	}
	dict := make([]probeTile, 272)
	baseROM := bytesClone(player3)
	baseROM[0x1ff6] = 3
	codes := trainRows(baseROM, dict, map[probeTile]int{})
	var ref [2]nativeFrame
	for i := range ref {
		ref[i] = nativeFrame{count: 1, refreshes: 2}
		ref[i].palette[0][1] = [3]int{255, 255, 255}
	}
	pics := []cgbPicture{
		{cursor: 272},
		{cursor: 272},
	}
	seq := []sequenceFrame{{cut: true}, {}}
	maps := make([]probeMap, 2)
	rom, used := repairCGB(t.Context(), baseROM, 8192, 1<<20, []image.Image{img, img}, ref[:], pics, dict, codes, maps, seq, false, nativeVBlankTiles, nativeDPCMCycleBudget)
	if used <= 8192 || len(rom) <= 16384 {
		t.Fatalf("repairCGB produced empty stream: used=%d len=%d", used, len(rom))
	}
	repaired := probeDecode(t, fixGBHeader(rom), maps)
	if len(repaired) != 2 {
		t.Fatalf("repaired decoded %d frames", len(repaired))
	}
	// Very tight limit forces fitRepairs to drop repairs gracefully without exceeding limit.
	tightROM, _ := repairCGB(t.Context(), baseROM, 8192, 16384+200, []image.Image{img, img}, ref[:], pics, dict, codes, maps, seq, false, nativeVBlankTiles, nativeDPCMCycleBudget)
	if len(tightROM) > 16384+200 {
		t.Fatalf("tight repairCGB exceeded limit: %d > %d", len(tightROM), 16384+200)
	}

	// DMG clips at 24 fps and 15 fps (shared-cache) with audio exercise repairDMG + dmgTimeline.
	for _, fps := range []float64{24, 15} {
		dmgRes, err := (NativeOptions{DMG: true}).Build(t.Context(), frames, pcm, fps, 4, 1, nil)
		if err != nil {
			t.Fatalf("DMG fps=%.0f build failed: %v", fps, err)
		}
		if dmgRes.FramesUsed != len(frames) {
			t.Fatalf("DMG fps=%.0f FramesUsed=%d want %d", fps, dmgRes.FramesUsed, len(frames))
		}
		if got := dmgTimeline(t, dmgRes.ROM); len(got) == 0 {
			t.Fatalf("DMG fps=%.0f produced empty timeline", fps)
		}
	}
}

func TestAutoDetailShotExposure(t *testing.T) {
	makeRamp := func(lo, hi int) image.Image {
		img := image.NewRGBA(image.Rect(0, 0, 160, 144))
		for y := range 144 {
			v := byte(lo + (hi-lo)*y/143)
			for x := range 160 {
				img.SetRGBA(x, y, color.RGBA{v, v, v, 255})
			}
		}
		return img
	}
	dark := makeRamp(15, 65)
	bright := makeRamp(185, 250)
	frames := []image.Image{dark, dark, bright, bright}
	if err := autoDetail(t.Context(), frames, image.Rectangle{}, 0, 50); err != nil {
		t.Fatal(err)
	}
	if lum(rgbAt(frames[0], 0, 72)) != lum(rgbAt(dark, 0, 72)) || lum(rgbAt(frames[2], 0, 72)) != lum(rgbAt(bright, 0, 72)) {
		t.Fatal("autoDetail altered exposure with contrast=0")
	}
	frames = []image.Image{dark, dark, bright, bright}
	beforeDark := lum(rgbAt(dark, 0, 72))
	beforeBright := lum(rgbAt(bright, 0, 72))
	if err := autoDetail(t.Context(), frames, image.Rectangle{}, 40, 0); err != nil {
		t.Fatal(err)
	}
	if l := lum(rgbAt(frames[0], 0, 72)); l <= beforeDark {
		t.Fatalf("dark shot was not lifted: %d <= %d", l, beforeDark)
	}
	if l := lum(rgbAt(frames[2], 0, 72)); l >= beforeBright {
		t.Fatalf("bright shot highlights were not tamed: %d >= %d", l, beforeBright)
	}
}

func bytesClone(b []byte) []byte {
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

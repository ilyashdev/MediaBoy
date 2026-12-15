package video

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"testing"

	"MediaBoy/internal/core"
	"MediaBoy/internal/imaging"
)

// TestComparisonROM produces a short A/B fixture without external media.
func TestComparisonROM(t *testing.T) {
	out := os.Getenv("MEDIABOY_COMPARE_OUT")
	if out == "" {
		t.Skip("set MEDIABOY_COMPARE_OUT")
	}
	const seconds = 8
	const fps = 24
	var frames []image.Image
	motion := testClips()[0].frames
	for i := range seconds * fps {
		if i >= 6*fps {
			frames = append(frames, motion[i%fps])
			continue
		}
		f := solid(color.RGBA{12, 18, 40, 255})
		for y := 12; y < 132; y++ {
			for x := 0; x < 160; x++ {
				var c color.RGBA
				switch i / (fps * 2) {
				case 0:
					colors := [8]color.RGBA{{245, 245, 245, 255}, {235, 196, 42, 255}, {22, 220, 210, 255}, {18, 210, 50, 255}, {220, 22, 191, 255}, {213, 22, 33, 255}, {15, 50, 212, 255}, {12, 18, 40, 255}}
					c = colors[x/20]
					if y > 92 {
						v := uint8(x * 255 / 159)
						c = color.RGBA{v, v, v, 255}
					}
					if x == i*3 {
						c = color.RGBA{0, 0, 0, 255}
					}
				case 1:
					dx, dy := x-12-(i%48)*3, y-72
					if dx*dx+dy*dy > 32*32 {
						continue
					}
					c = color.RGBA{uint8(150 + dx*3), uint8(140 + dy*3), 190, 255}
				case 2:
					v := uint8((x + i*2) % 160 * 255 / 159)
					c = color.RGBA{v, uint8(2 * (y - 12)), 255 - v, 255}
					if y >= 66 && y < 78 && x%8 == 0 {
						c = color.RGBA{255, 255, 255, 255}
					}
				}
				f.SetRGBA(x, y, c)
			}
		}
		frames = append(frames, f)
	}
	pcm := make([]byte, seconds*audioRate*2)
	for i := range len(pcm) / 2 {
		s := float64(i) / audioRate
		u := math.Mod(s, 1)
		freq := [8]float64{220, 440, 880, 1760, 330, 440, 550, 660}[int(s)]
		amp := min(1.0, 80*u, 80*(1-u))
		v := math.Sin(2 * math.Pi * freq * u)
		if s >= 4 {
			v = (v + 0.65*math.Sin(3*math.Pi*freq*u) + 0.4*math.Sin(4*math.Pi*freq*u)) * 0.45 * math.Exp(-2*u)
		}
		sample := byte(math.Round(128 + 96*amp*v))
		pcm[2*i], pcm[2*i+1] = sample, sample
	}
	if detail := os.Getenv("MEDIABOY_DETAIL"); detail != "" {
		cfg := core.DefaultConfig()
		if detail != "default" {
			if _, err := fmt.Sscanf(detail, "%d,%d", &cfg.VideoContrast, &cfg.VideoSharpness); err != nil {
				t.Fatal(err)
			}
		}
		cfg.BilateralEnabled, cfg.SharpenEnabled, cfg.DitheringEnabled = false, false, false
		for i, src := range frames {
			processed, err := imaging.RunGBPipelineFrame(src, cfg)
			if err != nil {
				t.Fatal(err)
			}
			frames[i] = processed
		}
	}
	res, err := BuildROM(t.Context(), frames, pcm, fps, 4, 8, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sim, st := checkROM(t, "comparison", res, 8)
	m := measureSim(frames, fps, sim)
	contrast, edge := displayDetail(sim)
	t.Logf("display luma deviation %.3f, edge RMS %.3f", contrast, edge)
	p, err := runPlayer(res.ROM, 8)
	if err != nil {
		t.Fatal(err)
	}
	var phase []int64
	for _, w := range p.scy[:20] {
		phase = append(phase, (w.cyc-p.lcdStart)%cpuLine)
	}
	t.Logf("video %d used %d cart %d SSIM %.5f PSNR %.3f flicker %.3f max %d SCY %v", st.videoBytes, res.Used, len(res.ROM), m.ssim, m.psnrAvg, m.flicker, st.maxCycles, phase)
	if err := WriteROM(out, "GBVP3-comparison", res.ROM); err != nil {
		t.Fatal(err)
	}
}

// TestDetailExports compares the CLI's actual compressed output. Use the same
// short source twice with identical settings except for the detail controls.
func TestDetailExports(t *testing.T) {
	var baseline []byte
	for _, name := range []string{"MEDIABOY_DETAIL_OFF", "MEDIABOY_DETAIL_ON"} {
		path := os.Getenv(name)
		if path == "" {
			t.Skip("set MEDIABOY_DETAIL_OFF and MEDIABOY_DETAIL_ON to test ROMs")
		}
		rom, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sim, st := checkROM(t, name, Result{ROM: rom}, 8)
		c, e := displayDetail(sim)
		var diff, n float64
		for i := range sim {
			f := &sim[i]
			for y := range 144 {
				for x := 0; x < 160-gbvp3FieldShift; x++ {
					a := f.palette[0][f.fields[0][y][x]]
					b := f.palette[1][f.fields[1][y][x+gbvp3FieldShift]]
					for ch := range a {
						diff += float64(f.count * abs8(a[ch]-b[ch]))
						n += float64(f.count)
					}
				}
			}
		}
		if len(baseline) > 0 && string(baseline) == string(rom) {
			t.Fatal("no change in ROM")
		}
		baseline = rom
		t.Logf("%s contrast %.3f edges %.3f field difference %.3f video %d ROM %d max cycles %d", name, c, e, diff/n, st.videoBytes, len(rom), st.maxCycles)
	}
}

// Average spatial luma deviation and RMS of neighbouring luma differences
// on the decoded fields, weighted by display time.
func displayDetail(sim []simFrame) (float64, float64) {
	var contrast, edge, units float64
	for i := range sim {
		f := &sim[i]
		var prev [160]float64
		var sum, sq, grad float64
		for y := range 144 {
			var left float64
			for x := range 160 {
				c := simPixel(f, x, y)
				v := float64(77*c[0]+150*c[1]+29*c[2]) / 256
				sum += v
				sq += v * v
				if x > 0 {
					grad += (v - left) * (v - left)
				}
				if y > 0 {
					grad += (v - prev[x]) * (v - prev[x])
				}
				left, prev[x] = v, v
			}
		}
		n := float64(f.count)
		contrast += n * math.Sqrt(max(0, sq/gbScreenSize-(sum/gbScreenSize)*(sum/gbScreenSize)))
		edge += n * math.Sqrt(grad/(159*144+160*143))
		units += n
	}
	return contrast / units, edge / units
}

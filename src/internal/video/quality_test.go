package video

import (
	"image"
	"image/color"
	"math"
	"testing"
)

func spriteClip() []image.Image {
	var frames []image.Image
	for i := range 24 {
		f := solid(color.RGBA{20, 40, 70, 255})
		for y := 20; y < 100; y++ {
			for x := 0; x < 48; x++ {
				f.SetRGBA(3*i+x, y, color.RGBA{uint8(40 + x*4), uint8(y * 2), uint8(220 - x*3), 255})
			}
		}
		frames = append(frames, f)
	}
	return frames
}

func TestQualityReport(t *testing.T) {
	clips := append(testClips()[:3], testClip{"sprite", spriteClip(), 24, 8})
	for _, c := range clips {
		cache := NewPaletteCache()
		for _, q := range []int{4, 0, 16} {
			res, err := BuildROM(t.Context(), c.frames, nil, c.fps, q, 8, cache, nil)
			if err != nil {
				t.Fatal(err)
			}
			sim, _, st := simulateGBVP3(t, res.ROM)
			m := measureSim(c.frames, c.fps, sim)
			if q == 4 {
				if c.name == "motion" && (m.ssim < 0.85 || m.flicker > 4.6 || st.videoBytes >= 77807) {
					t.Logf("WARNING: motion quality or size regression (SSIM %.5f, flicker %.3f, video %d)", m.ssim, m.flicker, st.videoBytes)
				}
				if c.name == "sprite" && (m.ssim < 0.96 || st.videoBytes > 36000) {
					t.Logf("WARNING: sprite quality or size regression (SSIM %.5f, video %d)", m.ssim, st.videoBytes)
				}
				if c.name == "static" && (st.videoBytes > 1100 || len(res.ROM) > 32768) {
					t.Logf("WARNING: static clip no longer compact (video %d, ROM %d)", st.videoBytes, len(res.ROM))
				}
			}
			t.Logf("%s q%d video %d ROM %d SSIM %.5f PSNR %.3f flicker %.3f cycles %d", c.name, q, st.videoBytes, len(res.ROM), m.ssim, m.psnrAvg, m.flicker, st.maxCycles)
		}
	}
}

func TestAudioReport(t *testing.T) {
	for _, hz := range []float64{220, 440, 1000, 2200} {
		pcm := make([]byte, 2*audioRate)
		for i := range audioRate {
			v := byte(math.Round(128 + 85*math.Sin(2*math.Pi*hz*float64(i)/audioRate)))
			pcm[2*i], pcm[2*i+1] = v, v
		}
		levels := gbvp3Quantize(gbvp3Condition(pcm))
		var xx, xy, yy float64
		for i := audioRate / 4; i < len(levels); i++ {
			x := float64(pcm[2*i]) - 128
			y := float64(levels[i]) - 7
			xx += x * x
			xy += x * y
			yy += y * y
		}
		// Error after fitting a single linear gain to the decoded levels.
		db := 10 * math.Log10(xy*xy/(xx*yy-xy*xy))
		if math.IsNaN(db) {
			t.Errorf("%.0f Hz: invalid signal/error (NaN)", hz)
		} else if db < 17 {
			t.Logf("WARNING: %.0f Hz: signal/error %.2f dB (< 17 dB)", hz, db)
		}
		t.Logf("%.0f Hz %.2f dB", hz, db)
	}
}

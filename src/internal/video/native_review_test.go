package video

import (
	"MediaBoy/internal/ffmpeg"
	"MediaBoy/internal/imaging"
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestReviewNative compares full Native exports of the same 24 fps clip.
// Each image uses the source's frame index, avoiding nearest-keyframe seeks.
// Run with MEDIABOY_REVIEW_DOUBLE to compare the two revisions in both layouts.
func TestReviewNative(t *testing.T) {
	src, dir := os.Getenv("MEDIABOY_CLIP"), os.Getenv("MEDIABOY_REVIEW_DIR")
	double := os.Getenv("MEDIABOY_REVIEW_DOUBLE") != ""
	audioReview := os.Getenv("MEDIABOY_REVIEW_AUDIO") != ""
	double = double || audioReview
	if src == "" || dir == "" || (!double && os.Getenv("MEDIABOY_REVIEW_BASE") == "") {
		t.Skip("set MEDIABOY_CLIP, MEDIABOY_REVIEW_DIR and MEDIABOY_REVIEW_BASE")
	}
	paths := []string{os.Getenv("MEDIABOY_REVIEW_BASE"), filepath.Join(dir, "Native_crop.gbc"), filepath.Join(dir, "Native_detail.gbc")}
	if double {
		paths = []string{paths[1], filepath.Join(dir, "Native_focus.gbc"), paths[2], filepath.Join(dir, "Native_wide.gbc")}
	}
	if audioReview {
		paths = []string{paths[1], filepath.Join(dir, "Audio_focus.gbc"), paths[3], filepath.Join(dir, "Audio_wide.gbc")}
	}
	var baseline []byte
	checkAudio := func(rom []byte, sim []simFrame) {
		start := (int(rom[0x1ff1])+256*int(rom[0x1ff2])-1)*16384 + int(rom[0x1ff3]) + 256*int(rom[0x1ff4])
		pos := start
		data := make([]byte, len(simTimeline(sim))*128)
		for i := 0; i < len(data); i += 16 {
			pos = unpackWave(rom, pos, data[i:i+16])
		}
		if baseline == nil {
			baseline = data
		}
		if !bytes.Equal(baseline, data) {
			t.Fatal("decoded PCM differs from baseline")
		}
		t.Logf("PCM %d, stored %d, total used %d", len(data), pos-start, pos)
	}
	// One sample per second, before the optional detail filter.
	sizeIn, err := ffmpeg.ProbeFrameSize(src)
	if err != nil {
		t.Fatal(err)
	}
	r := imaging.AutoGBCropRect(image.Rectangle{Max: sizeIn})
	vf := fmt.Sprintf(`fps=24,select=not(mod(n\,24)),crop=%d:%d:%d:%d:exact=1,scale=160:144:flags=area`, r.Dx(), r.Dy(), r.Min.X, r.Min.Y)
	cmd := exec.Command("ffmpeg", "-v", "error", "-i", src, "-vf", vf, "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "rgba", "-")
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var frames []image.Image
	const size = 160 * 144 * 4
	for len(raw) >= size {
		frames = append(frames, &image.RGBA{Pix: raw[:size], Stride: 640, Rect: image.Rect(0, 0, 160, 144)})
		raw = raw[size:]
	}
	if len(frames) == 0 {
		t.Fatal("no source frames")
	}
	rows := min(8, len(frames))
	board := image.NewRGBA(image.Rect(0, 0, 160*(len(paths)+1), 144*rows))
	for col, path := range paths {
		if col == 2 && double {
			// Scale the entire 16:9 image and keep the black bars out of measurements.
			vf := `fps=24,select=not(mod(n\,24)),scale=160:90:flags=area`
			raw, err := exec.Command("ffmpeg", "-v", "error", "-i", src, "-vf", vf, "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "rgba", "-").Output()
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) != len(frames)*160*90*4 {
				t.Fatal("unexpected wide frame count")
			}
			for i := range frames {
				img := image.NewRGBA(image.Rect(0, 0, 160, 144))
				copy(img.Pix[27*640:], raw[i*90*640:(i+1)*90*640])
				frames[i] = img
			}
		}
		rom, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(rom) < 32768 || string(rom[0x134:0x13d]) != "MB NATIVE" {
			t.Fatal("expected Native ROM")
		}
		sim := probeDecode(t, rom, nil)
		if audioReview {
			checkAudio(rom, sim)
		}
		var selected []simFrame
		for i := range frames {
			if i*24 >= len(sim) {
				t.Fatal("short ROM")
			}
			f := sim[i*24]
			f.count = 1
			selected = append(selected, f)
		}
		t.Logf("column %d: %d frames, %d bytes, %.2f seconds", col+2, len(sim), len(rom), float64(len(simTimeline(sim)))*2/gbFPSConst)
		if col >= 2 && double {
			scoreWide(t, frames, selected)
		} else if col < 2 {
			m := measureSim(frames, gbFPSConst/2, selected)
			t.Logf("%d samples SSIM %.4f PSNR %.2f", len(frames), m.ssim, m.psnrAvg)
		}
		for row := range rows {
			i := (row*len(frames) + len(frames)/3) / rows
			for y := range 144 {
				for x := range 160 {
					if col == 0 {
						board.Set(x, y+144*row, frames[i].At(x, y))
					}
					v := simPixel(&selected[i], x, y)
					board.SetRGBA(x+160*(col+1), y+144*row, color.RGBA{byte(v[0]), byte(v[1]), byte(v[2]), 255})
				}
			}
		}
	}
	name := "Native-comparison.png"
	if double {
		name = "Native-focus-comparison.png"
		if audioReview {
			name = "Audio-comparison.png"
		}
		if compact := os.Getenv("MEDIABOY_REVIEW_COMPACT"); compact != "" {
			rom, err := os.ReadFile(compact)
			if err != nil {
				t.Fatal(err)
			}
			sim := probeDecode(t, rom, nil)
			if audioReview {
				baseline = nil
				old, err := os.ReadFile(filepath.Join(dir, "Native_compact.gbc"))
				if err != nil {
					t.Fatal(err)
				}
				before := probeDecode(t, old, nil)
				checkAudio(old, before)
				checkAudio(rom, sim)
				// Resample independently at the compact profile's cadence.
				raw, err := exec.Command("ffmpeg", "-v", "error", "-i", src, "-vf", `fps=15,select=not(mod(n\,15)),scale=160:90:flags=area`, "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "rgba", "-").Output()
				if err != nil {
					t.Fatal(err)
				}
				const stride = 160 * 90 * 4
				var compactFrames []image.Image
				for len(raw) >= stride {
					img := image.NewRGBA(image.Rect(0, 0, 160, 144))
					copy(img.Pix[27*640:], raw[:stride])
					compactFrames = append(compactFrames, img)
					raw = raw[stride:]
				}
				if len(compactFrames) == 0 {
					t.Fatal("no compact frames")
				}
				for _, sequence := range [][]simFrame{before, sim} {
					var sample []simFrame
					for i := range compactFrames {
						if i*15 >= len(sequence) {
							t.Fatal("short compact video")
						}
						sample = append(sample, sequence[i*15])
					}
					scoreWide(t, compactFrames, sample)
				}
			}
			t.Logf("compact: %d frames, %d bytes, %.2f seconds", len(sim), len(rom), float64(len(simTimeline(sim)))*2/gbFPSConst)
		}
	}
	out, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err := png.Encode(out, board); err != nil {
		t.Fatal("encode comparison:", err)
	}
}
func scoreWide(t *testing.T, frames []image.Image, selected []simFrame) {
	var sum, errSum float64
	var windows int
	for i, f := range selected {
		var a, b [144][160]float64
		for y := range 90 {
			for x := range 160 {
				r, g, bl, _ := frames[i].At(x, y+27).RGBA()
				v := simPixel(&f, x, y+27)
				u := [3]int{int(r >> 8), int(g >> 8), int(bl >> 8)}
				for j, w := range []float64{0.299, 0.587, 0.114} {
					a[y][x] += w * float64(u[j])
					b[y][x] += w * float64(v[j])
					d := float64(u[j] - v[j])
					errSum += d * d
				}
			}
		}
		// Score only complete 8x8 windows in the picture.
		ss, n := ssimRows(&a, &b, 90)
		sum += ss
		windows += n
	}
	t.Logf("wide active SSIM %.4f PSNR %.2f", sum/float64(windows), 10*math.Log10(255*255*160*90*3*float64(len(selected))/errSum))
}

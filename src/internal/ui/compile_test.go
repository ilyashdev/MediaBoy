package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"MediaBoy/internal/core"
	"MediaBoy/internal/imaging"
	"MediaBoy/internal/video"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

func TestOneClickCompile(t *testing.T) {
	test.NewTempApp(t)
	for _, loading := range []bool{false, true} {
		w := test.NewTempWindow(t, widget.NewLabel(""))
		content, gs := buildFramesEditorContent(w, core.DefaultConfig(), false)
		w.SetContent(content)
		gs.cfg.OutputDir = t.TempDir()
		gs.cfg.Name = "frame"
		img := image.NewRGBA(image.Rect(0, 0, 160, 144))
		gs.setFrames([]*image.RGBA{img}, image.Point{}, []int{100}, true)
		gs.cancelEstimate()
		gs.loading.Store(loading)
		test.Tap(gs.compileBtn)
		if loading {
			if !gs.compilePending || gs.busy.Load() {
				t.Fatal("click was not queued")
			}
			gs.finishLoading(true)
		}
		deadline := time.Now().Add(10 * time.Second)
		for gs.busy.Load() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		gs.cancelEstimate()
		data, err := os.ReadFile(filepath.Join(gs.cfg.OutputDir, "frame.gbc"))
		if err != nil || len(data) < 32768 || gs.compileBtn.Disabled() {
			t.Fatalf("queued=%v: %v, %d bytes, %s", loading, err, len(data), gs.statusBar.Text)
		}
		if gs.frameControls.Visible() {
			t.Fatal("still has playback controls")
		}
	}
}

func TestImageAndGIFPipeline(t *testing.T) {
	img := image.NewPaletted(image.Rect(0, 0, 360, 300), color.Palette{color.Black, color.White})
	for i := range img.Pix {
		img.Pix[i] = byte((i/11 + i/360) % 2)
	}
	var p, g bytes.Buffer
	if err := png.Encode(&p, img); err != nil {
		t.Fatal(err)
	}
	if err := gif.EncodeAll(&g, &gif.GIF{Image: []*image.Paletted{img, img}, Delay: []int{7, 18}}); err != nil {
		t.Fatal(err)
	}
	cfg := core.DefaultConfig()
	cfg.Scaling = core.ScalingBilinear
	cfg.SharpenEnabled, cfg.DitheringEnabled, cfg.BilateralEnabled = false, false, false
	cfg.Letterbox = true
	cfg.CropEnabled = true
	cfg.CropRect = image.Rect(4, 4, 355, 276)
	var ref []byte
	for _, f := range []struct {
		name string
		data []byte
	}{{"a.png", p.Bytes()}, {"a.gif", g.Bytes()}} {
		file := filepath.Join(t.TempDir(), f.name)
		if err := os.WriteFile(file, f.data, 0600); err != nil {
			t.Fatal(err)
		}
		frames, delays, err := imaging.DecodeFrames(file)
		if err != nil {
			t.Fatal(err)
		}
		if f.name == "a.gif" && (len(frames) != 2 || delays[0] != 7 || delays[1] != 18) {
			t.Fatal("lost GIF timing")
		}
		out, err := video.ProcessFrames(t.Context(), frames, cfg, func(int, int) {})
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range out {
			pixels := imaging.ToRGBA(frame).Pix
			if ref == nil {
				ref = pixels
			}
			if !bytes.Equal(ref, pixels) {
				t.Fatal("different pixels")
			}
		}
	}
}

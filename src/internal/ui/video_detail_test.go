package ui

import (
	"image"
	"image/color"
	"testing"

	"MediaBoy/internal/core"
	"MediaBoy/internal/imaging"
	"fyne.io/fyne/v2/test"
)

func TestVideoDetailPreview(t *testing.T) {
	test.NewTempApp(t)
	w := test.NewTempWindow(t, nil)
	cfg := core.DefaultConfig()
	cfg.Letterbox = true
	cfg.BilateralEnabled, cfg.SharpenEnabled, cfg.DitheringEnabled = false, false, false
	view, gs := buildFramesEditorContent(w, cfg, true)
	w.SetContent(view)
	defer gs.cancelEstimate()
	src := image.NewRGBA(image.Rect(0, 0, 160, 90))
	for y := range 90 {
		for x := range 160 {
			src.Set(x, y, color.Gray{Y: byte(40 + x)})
		}
	}
	expected, err := imaging.RunGBPipelineFrame(src, cfg)
	if err != nil {
		t.Fatal(err)
	}
	base := cfg
	base.VideoSharpness, base.VideoContrast = 0, 0
	raw, err := imaging.RunGBPipelineFrame(src, base)
	if err != nil {
		t.Fatal(err)
	}
	gs.procFrames = []image.Image{raw}
	gs.srcSize = src.Bounds().Size()
	gs.previewEnabled = true
	gs.refreshFrameView()
	frames, err := adjustFrames(t.Context(), gs.procFrames, cfg, gs.srcSize)
	if err != nil {
		t.Fatal(err)
	}
	for y := range 144 {
		for x := range 160 {
			if expected.At(x, y) != gs.processedView.Image.At(x, y) || expected.At(x, y) != frames[0].At(x, y) {
				t.Fatalf("CLI, preview and GUI differ at %d,%d", x, y)
			}
		}
	}
	gs.invalidateFrames()
	if gs.processedView.Visible() || gs.processedView.Image != nil {
		t.Fatal("stale preview")
	}
}

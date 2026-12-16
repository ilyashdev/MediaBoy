package cli

import (
	"bytes"
	"flag"
	"image"
	"image/color"
	"image/gif"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"MediaBoy/internal/core"
)

func TestGIFExportTiming(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "timing.gif")
	palette := color.Palette{color.Black, color.White}
	a := image.NewPaletted(image.Rect(0, 0, 16, 16), palette)
	b := image.NewPaletted(a.Rect, palette)
	for i := range b.Pix {
		b.Pix[i] = 1
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{a, b}, Delay: []int{10, 90}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	fs, run := newFlagSet(find("gif"), io.Discard)
	files, err := parse(fs, []string{path, "-codec", "gbvp3", "-o", dir, "-name", "timing"})
	if err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), files); err != nil {
		t.Fatal(err)
	}
	rom, err := os.ReadFile(romPath(dir, "timing"))
	if err != nil {
		t.Fatal(err)
	}
	// 100 ms is three display pairs. Averaging the delays would give 15.
	if len(rom) <= 0x4000 {
		t.Fatal("missing video bank")
	}
	start := int(rom[0x0a11]) * 0x4000 // FirstVideoBank in ROM0
	if start >= len(rom) || rom[start] != 3 {
		t.Fatal("wrong first GIF frame duration")
	}
}

func TestVideoDetailFlags(t *testing.T) {
	fs, run := newFlagSet(find("video"), io.Discard)
	for _, name := range []string{"contrast", "sharpness"} {
		if fs.Lookup(name) == nil {
			t.Fatal(name)
		}
		if err := fs.Set(name, "101"); err != nil {
			t.Fatal(err)
		}
		if _, ok := run(t.Context(), []string{"test.mp4"}).(errUsage); !ok {
			t.Fatalf("missing range check for %s", name)
		}
		if err := fs.Set(name, "0"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestParseFlagsAroundFiles(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	out := fs.String("o", "out", "")
	files, err := parse(fs, []string{"a.png", "-o", "roms", "b.png", "--", "-c.png"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.png", "b.png", "-c.png"}; !slices.Equal(files, want) {
		t.Errorf("files = %q, want %q", files, want)
	}
	if *out != "roms" {
		t.Errorf("-o = %q, want roms", *out)
	}
}

func TestCropFlag(t *testing.T) {
	var c cropFlag
	if err := c.Set("10, 20,320,288"); err != nil {
		t.Fatal(err)
	}
	if want := image.Rect(10, 20, 330, 308); c.r != want {
		t.Errorf("crop = %v, want %v", c.r, want)
	}
	for _, bad := range []string{"1,2,3", "a,b,c,d", "0,0,0,10", "-1,0,10,10"} {
		if err := c.Set(bad); err == nil {
			t.Errorf("Set(%q) accepted", bad)
		}
	}
}

func TestChoice(t *testing.T) {
	c := newChoice("trim", videoFitWords...)
	if err := c.Set("Split"); err != nil || c.index() != videoFitSplit {
		t.Errorf("Set(Split): err %v, index %d", err, c.index())
	}
	if err := c.Set("cut"); err == nil {
		t.Error("Set(cut) accepted")
	}
}

func TestNearAudioRejected(t *testing.T) {
	fs, run := newFlagSet(find("video"), io.Discard)
	if err := fs.Set("codec", "tvp"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Set("near-audio", "true"); err != nil {
		t.Fatal(err)
	}
	if _, ok := run(t.Context(), []string{"test.mp4"}).(errUsage); !ok {
		t.Fatal("expected errUsage for -near-audio without -audio-codec ch3")
	}
}

func TestAudioCodecFlags(t *testing.T) {
	var tvp codecOpts
	fs := flag.NewFlagSet("video", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tvp.register(fs, true)
	if err := fs.Parse([]string{"-codec", "tvp", "-audio-codec", "ch3", "-near-audio"}); err != nil {
		t.Fatal(err)
	}
	cfg := core.DefaultConfig()
	if _, err := tvp.apply(&cfg, true, false); err != nil {
		t.Fatalf("unexpected apply error: %v", err)
	}
	if cfg.TVPAudio != core.TVPAudioCH3 || !cfg.TVPNearAudio {
		t.Fatalf("got audio=%v near=%v, want CH3 and true", cfg.TVPAudio, cfg.TVPNearAudio)
	}
	if _, err := tvp.apply(&cfg, true, true); err == nil {
		t.Fatal("expected error for -near-audio with -mute")
	} else if _, ok := err.(errUsage); !ok {
		t.Fatalf("expected errUsage, got %T", err)
	}
	for _, c := range []string{"gbvp3", "tvp-dmg"} {
		cfg2 := core.DefaultConfig()
		tvp.codec = c
		tvp.nearAud = false
		if _, err := tvp.apply(&cfg2, true, false); err == nil {
			t.Fatalf("expected error for -codec %s with -audio-codec ch3", c)
		} else if _, ok := err.(errUsage); !ok {
			t.Fatalf("expected errUsage for -codec %s, got %T", c, err)
		}
	}
	if err := fs.Set("audio-codec", "foo"); err == nil {
		t.Fatal("expected invalid -audio-codec to fail")
	}
}

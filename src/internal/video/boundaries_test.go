package video

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math/rand"
	"testing"
)

func TestGIFTiming(t *testing.T) {
	a, b := solid(color.RGBA{A: 255}), solid(color.RGBA{R: 255, G: 255, B: 255, A: 255})
	frames := []image.Image{a, b}
	delays := []int{10, 90}
	res, err := BuildGIF(t.Context(), frames, delays, 4, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	sim, _ := checkROM(t, "gif", res, 1)
	if len(sim) != 2 || sim[0].count != 3 || sim[1].count != 27 {
		t.Fatal("expected 3 and 27 display pairs")
	}
	est, err := EstimateGIF(t.Context(), frames, delays, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	cached, ok := est.ROM(1)
	if !ok || !bytes.Equal(cached.ROM, res.ROM) {
		t.Fatal("GIF estimate differs from compile")
	}
	timeline, n := gifTimeline(frames, []int{1, 1})
	if n != 1 || len(timeline) != 1 {
		t.Fatal("sub-frame delays did not accumulate")
	}
	res, err = BuildGIF(t.Context(), frames, []int{0, 500}, 4, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	sim, _, _ = simulateGBVP3(t, res.ROM)
	if len(simTimeline(sim)) != 152 || sim[0].count != 3 {
		t.Fatal("wrong fallback or long hold")
	}
	// With looped silence a GIF can outlast the former audio bank limit.
	long := []int{60000, 60000}
	est, err = EstimateGIF(t.Context(), frames, long, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := est.TrimFramesFor(1); n != 35837 {
		t.Fatalf("expected 1200 s of GIF, got %d display pairs", n)
	}
}

func TestROM0Audio(t *testing.T) {
	f := []image.Image{solid(color.RGBA{R: 100, A: 255})}
	for _, tc := range []struct{ chunks, bank int }{{0, 1}, {1, 1}, {176, 1}, {177, 1}, {178, 2}, {387, 2}, {388, 3}} {
		pcm := make([]byte, tc.chunks*gbvp3FrameSamples*2)
		rand.New(rand.NewSource(42)).Read(pcm)
		res, err := BuildROM(t.Context(), f, pcm, 24, 4, 1, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := int(res.ROM[videoBankOffset]); got != tc.bank || bankAfterChunks(tc.chunks) != tc.bank {
			t.Fatalf("%d chunks: bank %d, want %d", tc.chunks, got, tc.bank)
		}
		if len(res.ROM) != cartSize((tc.bank+1)*0x4000) {
			t.Fatalf("%d chunks: unexpected cartridge size %d", tc.chunks, len(res.ROM))
		}
		if !bytes.Equal(res.ROM[0x150:videoBankOffset], player[0x150:videoBankOffset]) {
			t.Fatal("overwrote ROM0 player")
		}
		checkROM(t, "ROM0 audio", res, 1)
	}
}

func TestFirstBankFF(t *testing.T) {
	// 251 audio banks plus three holes put the first video pointer at $FF.
	pcm := bytes.Repeat([]byte{128}, (rom0AudioChunks+251*audioChunksPerBank)*gbvp3FrameSamples*2)
	f := []image.Image{solid(color.RGBA{R: 255, A: 255})}
	res, err := BuildROM(t.Context(), f, pcm, 24, 0, 8, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ROM[videoBankOffset] != 0xff || res.ROM[0x100*0x4000] == 0 {
		t.Fatal("expected $FF transition")
	}
	checkROM(t, "startFF", res, 8)
	_, err = BuildROM(t.Context(), f, append(pcm, 128, 128), 24, 0, 8, nil, nil)
	if !errors.Is(err, ErrAudioOverflow) {
		t.Fatalf("expected overflow after $FF: %v", err)
	}
}

func TestShortClip(t *testing.T) {
	f := image.NewRGBA(image.Rect(0, 0, 160, 144))
	frames := []image.Image{f, f, f}
	for _, fps := range []float64{24, 30, 60} {
		for n := 1; n <= 3; n++ {
			r, err := BuildROM(t.Context(), frames[:n], nil, fps, 0, 1, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if r.ROM[int(r.ROM[videoBankOffset])*0x4000] == 0 {
				t.Errorf("%d frames at %g fps: empty video", n, fps)
				continue
			}
			sim, _ := checkROM(t, "short", r, 1)
			want := max(1, int(float64(n)*gbFPSConst/2/fps))
			if len(sim) != 1 || sim[0].count != want {
				t.Errorf("%d frames at %g fps: want %d displays", n, fps, want)
			}
		}
	}
}

func TestVideoStartOverflow(t *testing.T) {
	frames := make([]image.Image, 900)
	f := image.NewRGBA(image.Rect(0, 0, 160, 144))
	for i := range frames {
		frames[i] = f
	}
	silent, err := BuildROM(t.Context(), frames, nil, 1, 0, 1, nil, nil)
	if err != nil || silent.Truncated() || silent.ROM[videoBankOffset] != 1 {
		t.Fatal("silent clip should start video in bank 1", err)
	}
	// Any supplied PCM uses the regular stream, including silence padding.
	audio := []byte{128, 128}
	if _, err := BuildROM(t.Context(), frames, audio, 1, 0, 8, nil, nil); !errors.Is(err, ErrAudioOverflow) {
		t.Fatalf("expected audio overflow, got %v", err)
	}
	if _, err := EstimateROM(t.Context(), frames, audio, 1, 0, nil); !errors.Is(err, ErrAudioOverflow) {
		t.Fatalf("estimate: %v", err)
	}
	parts, err := BuildParts(t.Context(), frames, audio, 1, 0, 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || parts[1].FirstFrame+parts[1].FramesUsed != len(frames) {
		t.Fatal("unexpected split")
	}
	for _, p := range parts {
		b := audioVideoBank(p.FramesUsed, 1)
		if p.FirstFrame > 0 {
			b = 1
		}
		if b != int(p.ROM[videoBankOffset]) || p.ROM[endBank(b*0x4000)*0x4000] == 0 {
			t.Fatalf("bad start at %d", b)
		}
	}
}

func TestPaletteOutput(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	var frames []image.Image
	for range 4 {
		frames = append(frames, noiseFrame(rng))
	}
	e := newGBVP3Enc(64)
	e.workers = 4
	data, _, err := e.Encode(24, 4, nil, frames, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != "7e7f5d4beff14ea5b879f325961b77441b42415df912751f5bceace4e1c6d725" {
		t.Fatalf("stream changed: %s", got)
	}
}

func BenchmarkPaletteStep(b *testing.B) {
	e := newEncoder(64)
	e.workers = 4
	r, g, bl := make([]uint8, gbPixels), make([]uint8, gbPixels), make([]uint8, gbPixels)
	loadFrame(noiseFrame(rand.New(rand.NewSource(42))), r, g, bl)
	buildSecondField(r, g, bl)
	palette, next := make([]encColor, gbPaletteLen), make([]encColor, gbPaletteLen)
	for i := range palette {
		palette[i] = encColor{b: bl[i], r: r[i], g: g[i]}
	}
	b.ReportAllocs()
	for b.Loop() {
		e.paletteStep(r, g, bl, palette, next, gbScyData)
	}
}

package video

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"testing"
)

func TestNative3DetailPlan(t *testing.T) {
	stats := []nativeBudgetFrame{
		{capacity: 88, loss: 1, uploads: 70},
		{capacity: 88, loss: 900, uploads: 88},
		{capacity: 88, loss: 850, uploads: 40, spare: true},
		{capacity: 88, loss: 30, uploads: 70},
		{capacity: 88, loss: 30, uploads: 70},
		{capacity: 88, loss: 0, uploads: 87},
	}
	cost := 64 + 18*(88-70)
	if planNativeDetail(stats, cost-1) {
		t.Fatal("overspent slack")
	}
	if !planNativeDetail(stats, cost) {
		t.Fatal("unused budget")
	}
	for i, v := range stats {
		if v.promote != (i == 3) {
			t.Fatalf("frame %d promoted %v", i, v.promote)
		}
	}
}

func TestNative3PlanUsesFreeSlots(t *testing.T) {
	stats := []nativeBudgetFrame{
		{capacity: 127, uploads: 70, loss: 900},
		{capacity: 94, uploads: 70, loss: 850},
		{capacity: 88, uploads: 88, loss: 950},
	}
	if !planNativeDetail(stats, 64+18*(94-70)) || stats[0].promote || !stats[1].promote || stats[2].promote {
		t.Fatal("expected only the affordable six-tile HDMA prefix")
	}
}

func TestNative3LocalContrast(t *testing.T) {
	for span, want := range map[int]int{0: 6, 3: 6, 4: 1, 8: 1, 16: 2, 24: 4, 32: 6, 33: 6, 255: 6} {
		if got := weakContourThreshold(span, 6); got != want {
			t.Fatalf("span %d threshold %d", span, got)
		}
	}
	var f nativeFrame
	var cur probeMap
	img := solid(color.RGBA{16, 16, 16, 255})
	variants := probeVariants([]probeTile{{}})
	measure := func() int { return nativeStructureLoss(img, image.Point{}, &f, &cur, variants) }
	if measure() != 0 {
		t.Fatal("a constant offset is not a lost contour")
	}
	var pattern probeTile
	for i := range 8 {
		img.SetRGBA(i, i, color.RGBA{24, 24, 24, 255})
		pattern.put(i*9, 1)
	}
	if measure() == 0 {
		t.Fatal("faint diagonal was ignored")
	}
	f.palette[0][1] = [3]int{8, 8, 8}
	variants = probeVariants([]probeTile{{}, pattern})
	cur[0] = [2]byte{1, 0}
	if measure() != 0 {
		t.Fatal("restored diagonal penalized")
	}
}

func TestNative3TwoPass(t *testing.T) {
	// Use a small stream budget so even a short clip needs the planning pass.
	const n = 6
	frames := make([]image.Image, n)
	for k := range frames {
		img := image.NewRGBA(image.Rect(0, 0, 160, 144))
		for y := range 144 {
			for x := range 160 {
				v := byte(107 + 16*((x*y+x*17+y*31+k*23)>>4&1))
				img.SetRGBA(x, y, color.RGBA{v, v, v, 255})
			}
		}
		frames[k] = img
	}
	build := func(ctx context.Context, limit int, progress func(int, int)) ([]byte, int, error) {
		ref := make([]nativeFrame, n)
		for i := range ref {
			ref[i].count = 1
			ref[i].palette[0][0] = [3]int{107, 107, 107}
			ref[i].palette[0][1] = [3]int{123, 123, 123}
		}
		rom, _, maps, count, err := (NativeOptions{V3: true}).packNative(ctx, player3, frames, ref, testAudio(n, 24), 4, limit, progress, true)
		if err == nil {
			if len(rom) > limit {
				t.Fatalf("overflow %d > %d", len(rom), limit)
			}
			probeDecode(t, fixGBHeader(bytes.Clone(rom)), maps)
		}
		return rom, count, err
	}
	const limit = 16384 + 2400*n
	last, calls := 0, 0
	a, count, err := build(t.Context(), limit, func(done, total int) {
		if done < last || done > total {
			t.Fatal("progress", last, done, total)
		}
		last = done
		calls++
	})
	if err != nil || count != n || last != 3*n || calls != 3*n {
		t.Fatalf("count %d, progress %d, calls %d, error %v", count, last, calls, err)
	}
	b, _, err := build(t.Context(), limit, nil)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatal("unstable second pass", err)
	}
	// This fixture fits in 5.5 kB with its trial packets, but the
	// enhanced stream would cross that limit. Keep all six frames.
	small, count, err := build(t.Context(), 16384+5500, nil)
	if err != nil || count != n || len(small) >= len(a) {
		t.Fatal("detail displaced the tail", count, len(small), len(a), err)
	}
	_, count, err = build(t.Context(), 16384+3500, nil)
	if err != nil || count == 0 || count >= n {
		t.Fatal("expected a complete playable prefix", count, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls = 0
	_, _, err = build(ctx, limit, func(int, int) {
		calls++
		if calls == 2*n+1 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("second pass ignored cancellation", err)
	}
}

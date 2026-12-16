package video

import (
	"context"
	"image"
	"math"

	"MediaBoy/internal/core"
)

// GIFDisplayFPS counts pairs of fields, not source GIF frames.
const GIFDisplayFPS = gbFPSConst / 2

// Each hold fits one GBVP3 repeat counter. Long delays need no duplicate
// pixel buffers or per-display-pair entries in the estimate.
type gifHold struct {
	image.Image
	first, count int
}

func gifPairs(timeline []image.Image, n int) int {
	if n == 0 {
		return 0
	}
	last := timeline[n-1].(gifHold)
	return last.first + last.count
}

// gifTimeline rounds cumulative boundaries so rounding errors don't accumulate.
func gifTimeline(frames []image.Image, delays []int) ([]image.Image, int) {
	var timeline []image.Image
	var elapsed int64
	total := 0
	for i, frame := range frames {
		delay := 10
		if i < len(delays) && delays[i] > 0 {
			delay = delays[i]
		}
		elapsed += int64(delay)
		end := int(math.Round(float64(elapsed) * GIFDisplayFPS / 100))
		for total < end {
			count := min(end-total, gbvp3MaxCount)
			timeline = append(timeline, gifHold{frame, total, count})
			total += count
		}
	}
	if total == 0 && len(frames) > 0 {
		return []image.Image{gifHold{frames[0], 0, 1}}, 1
	}
	return timeline, total
}

// BuildGIF and EstimateGIF use the same timeline and report display pairs.
func BuildGIF(ctx context.Context, frames []image.Image, delays []int, quality, maxMB int, progress FitProgress) (Result, error) {
	timeline, total := gifTimeline(frames, delays)
	res, err := BuildTrimmed(ctx, timeline, nil, GIFDisplayFPS, quality, maxMB, progress)
	if err == nil {
		res.FramesUsed = gifPairs(timeline, res.FramesUsed)
		res.FramesTotal = total
	}
	return res, err
}

func EstimateGIF(ctx context.Context, frames []image.Image, delays []int, quality int, cache *PaletteCache) (Estimate, error) {
	timeline, total := gifTimeline(frames, delays)
	est, err := EstimateROM(ctx, timeline, nil, GIFDisplayFPS, quality, cache)
	if err != nil {
		return Estimate{}, err
	}
	for i, idx := range est.frameIdx {
		est.frameIdx[i] = gifPairs(timeline, idx)
	}
	est.Frames, est.Fits8MB = total, gifPairs(timeline, est.Fits8MB)
	est.result.FramesUsed, est.result.FramesTotal = est.Fits8MB, total
	return est, nil
}

// BuildGIFFit encodes an animated GIF with GBVP3, lowering quality so it fits maxMB.
func BuildGIFFit(ctx context.Context, frames []image.Image, delays []int, maxMB int, cache *PaletteCache, progress func(done, total int)) (Result, int, error) {
	timeline, total := gifTimeline(frames, delays)
	res, q, err := BuildROMFit(ctx, timeline, nil, GIFDisplayFPS, maxMB, cache, nil, progress)
	if err == nil {
		res.FramesUsed = gifPairs(timeline, res.FramesUsed)
		res.FramesTotal = total
	}
	return res, q, err
}

// EstimateGIFFit estimates a quality-fitted GBVP3 GIF encode.
func EstimateGIFFit(ctx context.Context, frames []image.Image, delays []int, maxMB int, cache *PaletteCache) (FitEstimate, error) {
	timeline, total := gifTimeline(frames, delays)
	est, err := EstimateFit(ctx, timeline, nil, GIFDisplayFPS, maxMB, cache, nil)
	if err != nil {
		return FitEstimate{}, err
	}
	est.FramesUsed = gifPairs(timeline, est.FramesUsed)
	est.FramesTotal = total
	return est, nil
}

// tvpGIFTimeline converts cumulative GIF delays (10 ms units) into LCD refresh
// counts bounded by [minTicks, maxTicks] without drifting cumulative timing.
func tvpGIFTimeline(frames []image.Image, delays []int, minTicks, maxTicks int) (selected []image.Image, ticks, ends []int) {
	var elapsed int64
	units := 0
	for i, frame := range frames {
		delay := 10
		if i < len(delays) && delays[i] > 0 {
			delay = delays[i]
		}
		elapsed += int64(delay)
		end := int(math.Round(float64(elapsed) * gbFPSConst / 100))
		if i == len(frames)-1 && end-units < minTicks {
			end = units + minTicks
		}
		if end-units < minTicks {
			continue
		}
		for rem := end - units; rem >= minTicks; {
			step := min(rem, maxTicks)
			if rem > maxTicks && rem-maxTicks < minTicks {
				step = rem - minTicks
			}
			selected = append(selected, frame)
			ticks = append(ticks, step)
			// A partial hold is not a completed source frame.
			completed := i
			if step == rem {
				completed++
			}
			ends = append(ends, completed)
			units += step
			rem -= step
		}
	}
	if len(selected) == 0 && len(frames) > 0 {
		return []image.Image{frames[0]}, []int{minTicks}, []int{len(frames)}
	}
	ends[len(ends)-1] = len(frames)
	return selected, ticks, ends
}

// GIFDuration returns the exact duration in seconds of the first n GIF frames.
func GIFDuration(delays []int, n int) float64 {
	if n <= 0 {
		return 0
	}
	n = min(n, len(delays))
	sum := 0
	for _, d := range delays[:n] {
		if d <= 0 {
			d = 10
		}
		sum += d
	}
	return float64(sum) / 100.0
}

// BuildTVPGIF encodes an animated GIF using the TVP (GBC or DMG) engine.
func BuildTVPGIF(ctx context.Context, frames []image.Image, delays []int, cfg core.ConvertConfig, fitQuality bool, progress func(int, int)) (Result, error) {
	opts := NativeOptions{
		V3:          true,
		DMG:         cfg.VideoCodec.IsDMG(),
		CH3Audio:    true,
		NearPalette: cfg.TVPNearPalette,
		LCD:         cfg.TVPLCD,
		FitQuality:  fitQuality && !cfg.VideoCodec.IsDMG(),
		Raster:      cfg.TVPRaster,
	}
	return opts.BuildGIF(ctx, frames, delays, cfg.Quality, cfg.MaxVideoMB, progress)
}

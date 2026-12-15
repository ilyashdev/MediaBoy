package video

import (
	"context"
	"image"
	"runtime"
	"sync/atomic"

	"MediaBoy/internal/core"
	"MediaBoy/internal/imaging"
	"MediaBoy/internal/safe"
	xdraw "golang.org/x/image/draw"
)

// FPSPresets are the frame rates a video is decoded at.
var FPSPresets = []int{12, 15, 20, 24, 30, 60}

// ProcessFrames runs the GB pipeline on every frame in parallel.
func ProcessFrames(ctx context.Context, src []*image.RGBA, cfg core.ConvertConfig, progress func(done, total int)) ([]image.Image, error) {
	n := len(src)
	out := make([]image.Image, n)
	var done int64
	var firstErr atomic.Value
	sem := make(chan struct{}, runtime.NumCPU())
	var wg safe.Group
	edge := cfg.VideoCodec.IsTVP() && cfg.Scaling == core.ScalingBilinear
	for i := range src {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			var in image.Image = src[i]
			frameCfg := cfg
			if edge {
				b := src[i].Bounds()
				crop := b
				switch {
				case cfg.CropEnabled && !cfg.CropRect.Empty():
					crop = cfg.CropRect.Intersect(b)
				case !cfg.Letterbox:
					crop = imaging.AutoGBCropRect(b)
				}
				w, h := core.ScreenW, core.ScreenH
				if cfg.Letterbox && !crop.Empty() {
					r := imaging.LetterboxRect(crop.Dx(), crop.Dy())
					w, h = r.Dx(), r.Dy()
				}
				if !crop.Empty() && crop.Dx() >= 2*w && crop.Dy() >= 2*h {
					scaled2x := image.NewRGBA(image.Rect(0, 0, 2*w, 2*h))
					xdraw.BiLinear.Scale(scaled2x, scaled2x.Bounds(), src[i], crop, xdraw.Src, nil)
					in = edgeReduce(scaled2x, !cfg.VideoCodec.IsDMG())
					frameCfg.CropEnabled, frameCfg.CropRect = false, image.Rectangle{}
				}
			}
			p, err := imaging.RunGBPipelineFrame(in, frameCfg)
			if err != nil {
				firstErr.Store(err)
				return
			}
			out[i] = p
			progress(int(atomic.AddInt64(&done, 1)), n)
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e := firstErr.Load(); e != nil {
		return nil, e.(error)
	}
	return out, nil
}

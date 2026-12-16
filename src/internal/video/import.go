package video

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"path/filepath"
	"runtime"
	"sync"

	"MediaBoy/internal/core"
	"MediaBoy/internal/ffmpeg"
	"MediaBoy/internal/imaging"
	"MediaBoy/internal/safe"
)

const audioRate = 9198

// previewMaxSide bounds the editor preview frames; the crop is still expressed
// in source pixels and applied by ffmpeg at compile time.
const previewMaxSide = 640

// ExtractPreview decodes the clip at fps float64o small preview frames for the
// editor and returns the full source frame size the crop is expressed in.
func ExtractPreview(path string, fps float64, progress func(done, total int)) ([]*image.RGBA, image.Point, error) {
	size, err := ffmpeg.ProbeFrameSize(path)
	if err != nil {
		return nil, image.Point{}, err
	}
	vf := fmt.Sprintf("fps=%g,scale=w='min(iw,%d)':h='min(ih,%d)':force_original_aspect_ratio=decrease:flags=area",
		fps, previewMaxSide, previewMaxSide)
	total := estimateFrames(path, fps)
	var frames []*image.RGBA
	err = ffmpeg.StreamFrames(path, vf, func(img *image.RGBA) error {
		frames = append(frames, img)
		if progress != nil {
			progress(len(frames), max(total, len(frames)))
		}
		return nil
	})
	if err != nil {
		return nil, image.Point{}, err
	}
	if len(frames) == 0 {
		return nil, image.Point{}, fmt.Errorf("no frames extracted from %s", filepath.Base(path))
	}
	return frames, size, nil
}

// ExtractGBFrames decodes the clip at fps with ffmpeg doing the crop (and the
// downscale, where it has an equivalent of cfg.Scaling), then runs the rest of
// the GB pipeline on every frame. srcSize is the source frame size, used for
// the automatic crop when none is drawn. Cancelling ctx stops ffmpeg and
// returns ctx's error.
func ExtractGBFrames(ctx context.Context, path string, fps float64, cfg core.ConvertConfig, srcSize image.Point, progress func(done, total int)) ([]image.Image, error) {
	crop := image.Rectangle{Max: srcSize}
	switch {
	case cfg.CropEnabled && !cfg.CropRect.Empty():
		crop = cfg.CropRect.Intersect(crop)
	case !cfg.Letterbox:
		crop = imaging.AutoGBCropRect(crop)
	}
	if crop.Empty() {
		return nil, fmt.Errorf("empty crop")
	}
	vf := fmt.Sprintf("fps=%g,crop=%d:%d:%d:%d:exact=1", fps, crop.Dx(), crop.Dy(), crop.Min.X, crop.Min.Y)
	edge := cfg.VideoCodec.IsTVP() && cfg.Scaling == core.ScalingBilinear
	factor := 1
	if edge {
		factor = 2
	}
	switch {
	case cfg.Letterbox:
		// ffmpeg scales the picture to its place on screen (median has no
		// ffmpeg equivalent: area); the pipeline adds the bars.
		r := imaging.LetterboxRect(crop.Dx(), crop.Dy())
		flags := "area"
		if edge {
			flags = "lanczos"
		}
		if cfg.Scaling == core.ScalingNearest {
			flags = "neighbor"
		}
		vf += fmt.Sprintf(",scale=%d:%d:flags=%s", r.Dx()*factor, r.Dy()*factor, flags)
	case cfg.Scaling == core.ScalingBilinear:
		flags := "area"
		if edge {
			flags = "lanczos"
		}
		vf += fmt.Sprintf(",scale=%d:%d:flags=%s", core.ScreenW*factor, core.ScreenH*factor, flags)
	case cfg.Scaling == core.ScalingNearest:
		vf += fmt.Sprintf(",scale=%d:%d:flags=neighbor", core.ScreenW, core.ScreenH)
	}
	// The frames are already cropped; the pipeline's auto crop covers them whole.
	cfg.CropEnabled, cfg.CropRect = false, image.Rectangle{}

	contrast, sharpness := cfg.VideoContrast, cfg.VideoSharpness
	if cfg.VideoAutoDetail {
		cfg.VideoContrast, cfg.VideoSharpness = 0, 0
	}
	total := estimateFrames(path, fps)
	var (
		mu       sync.Mutex
		out      []image.Image
		done     int
		firstErr error
		wg       sync.WaitGroup
	)
	type job struct {
		i   int
		img *image.RGBA
	}
	jobs := make(chan job, runtime.NumCPU())
	for range runtime.NumCPU() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				// A panic becomes the job's error: a dead worker would leave
				// the decoder blocked on the jobs channel.
				var p image.Image
				err := safe.Call(func() (err error) {
					img := j.img
					if edge {
						img = edgeReduce(img, !cfg.VideoCodec.IsDMG())
					}
					p, err = imaging.RunGBPipelineFrame(img, cfg)
					return err
				})
				mu.Lock()
				if err != nil && firstErr == nil {
					firstErr = err
				}
				out[j.i] = p
				done++
				d := done
				mu.Unlock()
				if progress != nil {
					progress(d, max(total, d))
				}
			}
		}()
	}
	err := ffmpeg.StreamFrames(path, vf, func(img *image.RGBA) error {
		if err := ctx.Err(); err != nil {
			return err // stops and kills ffmpeg
		}
		mu.Lock()
		i := len(out)
		out = append(out, nil)
		mu.Unlock()
		jobs <- job{i, img}
		return nil
	})
	close(jobs)
	wg.Wait()
	if err != nil {
		return nil, err
	}
	if firstErr != nil {
		return nil, firstErr
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no frames extracted from %s", filepath.Base(path))
	}
	if cfg.VideoAutoDetail {
		var picture image.Rectangle
		if cfg.Letterbox {
			picture = imaging.LetterboxRect(crop.Dx(), crop.Dy())
		}
		// Keep headroom for the four-colour tile fit. Strong sharpening
		// amplifies the small gradients the reducer just suppressed.
		if cfg.VideoCodec == core.CodecTVP {
			sharpness = (sharpness*4 + 2) / 5
			contrast = (contrast*2 + 1) / 3
		}
		if err := autoDetail(ctx, out, picture, contrast, sharpness); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// estimateFrames is the expected frame count for progress reporting (0 if unknown).
func estimateFrames(path string, fps float64) int {
	dur, err := ffmpeg.ProbeDuration(path)
	if err != nil || dur <= 0 {
		return 0
	}
	return int(dur*fps + 0.5)
}

func ExtractAudio(path string) []byte {
	if raw, err := ffmpeg.DecodeMonoS16HQ(path, audioRate); err == nil && len(raw) >= 2 {
		n := len(raw) / 2
		out := make([]byte, n*2)
		for i := range n {
			u := int(int16(binary.LittleEndian.Uint16(raw[2*i:]))) + 32768
			q := min(510, (u+64)>>7)
			a := byte(q >> 1)
			out[2*i] = a
			out[2*i+1] = byte(q - int(a))
		}
		return out
	}
	audio, err := ffmpeg.DecodePCMU8(path, audioRate)
	if err != nil || len(audio) < 2 {
		return nil
	}
	return audio
}

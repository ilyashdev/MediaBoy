package ui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"path/filepath"
	"time"

	"MediaBoy/internal/core"
	"MediaBoy/internal/ffmpeg"
	"MediaBoy/internal/imaging"
	"MediaBoy/internal/video"

	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
)

// Threading: gifEditorState fields and widgets are only touched on the UI
// thread. Loaders, playback and the encoder work on copies and report back
// through fyne.Do.

// loadGIF runs on a background goroutine (file dialog callback).
func (gs *gifEditorState) loadGIF(path string) {
	if !gs.loading.CompareAndSwap(false, true) {
		return
	}

	frames, delays, err := imaging.DecodeFrames(path)
	if err != nil {
		uiDo(func() { gs.finishLoading(false) })
		gs.setStatus("Cannot open: " + err.Error())
		return
	}
	uiDo(func() {
		gs.videoMode = false
		gs.videoSrcPath = ""
		gs.audioPCM = nil
		gs.cfg.VideoAutoDetail = false
		if gs.autoDetailCheck != nil {
			gs.autoDetailCheck.SetChecked(false)
		}
		if gs.syncSourceUI != nil {
			gs.syncSourceUI()
		}
		gs.setName(path)
		gs.setFrames(frames, image.Point{}, delays, true)
		gs.setStatus("Loaded: " + filepath.Base(path))
		gs.finishLoading(true)
	})
}

func (gs *gifEditorState) invalidateFrames() {
	gs.procFrames = nil
	gs.procGen++
	gs.palCache = video.NewPaletteCache()
	gs.refreshFrameView()
}

// scheduleAutoConvert invalidates the preprocessed frames after a setting change.
func (gs *gifEditorState) scheduleAutoConvert() {
	gs.invalidateFrames() // Compile can run before the debounce timer fires.
	gs.scheduleEstimate() // at once: the estimate's ROM is no longer the one to compile
}

func (gs *gifEditorState) frameDelay(i int) time.Duration {
	if gs.videoMode && gs.targetFPS > 0 {
		return max(16*time.Millisecond, time.Duration(math.Round(1000/gs.targetFPS))*time.Millisecond)
	}
	delay := 10
	if i < len(gs.delays) && gs.delays[i] > 0 {
		delay = gs.delays[i]
	}
	return time.Duration(max(delay, 2)) * 10 * time.Millisecond
}

func (gs *gifEditorState) startPlay() {
	if len(gs.srcFrames) <= 1 || gs.playing {
		return
	}
	gs.playing = true
	stop := make(chan struct{})
	gs.playStop = stop
	gs.playBtn.SetIcon(theme.MediaPauseIcon())

	// setFrames stops playback before replacing frames, so the snapshot stays valid.
	n := len(gs.srcFrames)
	delays := make([]time.Duration, n)
	for i := range delays {
		delays[i] = gs.frameDelay(i)
	}
	i := gs.currentFrame
	goSafe(gs.setStatus, func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(delays[i]):
			}
			i = (i + 1) % n
			next := i
			uiDo(func() {
				if gs.playStop != stop {
					return
				}
				gs.showFrame(next)
				gs.frameSlider.Value = float64(next)
				gs.frameSlider.Refresh()
			})
		}
	})
}

// Publish the loaded source before consuming the pending click. A failed
// reload must never silently export the old clip.
func (gs *gifEditorState) finishLoading(ok bool) {
	gs.loading.Store(false)
	if !ok && gs.videoMode && gs.fpsSelect != nil {
		gs.fpsSelect.SetText(fmt.Sprintf("%g fps", gs.targetFPS))
		gs.scheduleEstimate()
	}
	if !gs.compilePending {
		return
	}
	gs.compilePending = false
	if ok {
		gs.doCompile()
	} else if len(gs.srcFrames) > 0 {
		gs.compileBtn.Enable()
	}
}

func (gs *gifEditorState) doCompile() {
	if gs.busy.Load() || gs.compilePending {
		return
	}
	if gs.videoMode && !gs.loading.Load() && gs.videoSrcPath != "" && gs.fpsSelect != nil {
		gs.applyFPS(gs.fpsSelect.Text)
	}
	if gs.loading.Load() {
		gs.compilePending = true
		gs.compileBtn.Disable()
		gs.setStatus("Compilation queued until the frames are ready.")
		return
	}
	if len(gs.srcFrames) == 0 {
		gs.setStatus("Open a " + gs.kind() + " first.")
		return
	}
	src, cfg, cached, gen := gs.srcFrames, gs.cfg, gs.procFrames, gs.procGen
	gs.compileBtn.Disable()
	gs.stopPlay()
	gs.setStatus("Compiling ROM…")
	if gs.estCancel != nil && gs.estimate == nil {
		gs.waitForEstimate()
		return
	}
	enc := gs.encoder()
	fps, delays, mode := enc.fps, enc.delays, enc.mode
	videoMode, videoPath, srcSize := gs.videoMode, gs.videoSrcPath, gs.srcSize
	est := gs.estimate
	gs.cancelEstimate()
	estGen := gs.estGen
	if est == nil {
		gs.estimateLbl.SetText("Compiling…")
	}
	runJob(&gs.busy, gs.setStatus, func() {
		defer uiDo(func() {
			gs.compileBtn.Enable()
			if gs.estGen != estGen || est == nil {
				gs.scheduleEstimate()
				return
			}
			gs.estimate = est
			gs.refreshEstimate()
		})
		if est == nil {
			prog := newCancelableProgressDialog(gs.win, "Compiling "+gs.kind())
			defer prog.close()
			frames := cached
			if frames == nil {
				var err error
				pcb := prog.phase(0, 0.4, "Preprocessing")
				if frames, err = prepareFrames(prog.ctx, videoMode, videoPath, fps, srcSize, src, cfg, pcb); err != nil {
					gs.compileFailed("Frame error: ", err)
					return
				}
				gs.keepFrames(frames, gen)
			}
			frames, err := adjustFrames(prog.ctx, frames, cfg, srcSize)
			if err != nil {
				gs.compileFailed("Frame error: ", err)
				return
			}
			encodeProgress := func(done, total int) {
				if total > 0 {
					prog.set(0.4+0.6*float64(done)/float64(total), progressText("Encoding", done, total, enc.stages()))
				}
			}
			result, err := enc.build(prog.ctx, frames, encodeProgress, prog.fitPhase(0.4, 1, mode == overflowSplit))
			if err != nil {
				gs.compileFailed("Video error: ", err)
				return
			}
			est = result
		}
		if len(est.parts) > 0 {
			gs.writeParts(cfg, est.parts, fps)
			return
		}
		res, quality := est.Result, est.quality
		if err := video.WriteROM(cfg.OutputDir, cfg.Name, res.ROM); err != nil {
			gs.compileFailed("Video error: ", err)
			return
		}
		qualityText := fmt.Sprintf("quality %d %%", video.PercentFromQuality(quality))
		if mode == overflowQuality && !cfg.VideoCodec.IsTVP() {
			qualityText = "average " + qualityText
		}
		unit := "frames"
		if !videoMode && !cfg.VideoCodec.IsTVP() {
			unit = "display pairs"
		}
		msg := fmt.Sprintf("ROM → %s/%s%s  (%s, %d/%d %s, %s)",
			cfg.OutputDir, cfg.Name, video.ROMExtension(res.ROM), formatBytes(len(res.ROM)), res.FramesUsed, res.FramesTotal, unit, qualityText)
		if mode == overflowTrim && res.Truncated() {
			usedSec, totalSec := float64(res.FramesUsed)/fps, float64(res.FramesTotal)/fps
			if !videoMode && cfg.VideoCodec.IsTVP() {
				usedSec = video.GIFDuration(delays, res.FramesUsed)
				totalSec = video.GIFDuration(delays, res.FramesTotal)
			}
			msg += fmt.Sprintf(" — trimmed to %.1f of %.1f s", usedSec, totalSec)
		}
		gs.setStatus(msg)
		if res.Truncated() && mode != overflowTrim {
			uiDo(func() { gs.warnTruncated(res) })
		}
	})
}

// compileFailed reports a failed or cancelled compile.
func (gs *gifEditorState) compileFailed(prefix string, err error) {
	if errors.Is(err, context.Canceled) {
		gs.setStatus("Compilation cancelled.")
		return
	}
	gs.setStatus(prefix + err.Error())
}

// prepareFrames runs the GB pipeline on the clip. Video previews are scaled
// down, so a video is decoded again with ffmpeg doing the crop.
func prepareFrames(ctx context.Context, videoMode bool, videoPath string, videoFPS float64, srcSize image.Point, src []*image.RGBA, cfg core.ConvertConfig, progress func(done, total int)) ([]image.Image, error) {
	if videoMode {
		// Adaptive detail needs the ordered sequence, including the preview.
		if !cfg.VideoAutoDetail {
			cfg.VideoContrast, cfg.VideoSharpness = 0, 0
		}
		return video.ExtractGBFrames(ctx, videoPath, videoFPS, cfg, srcSize, progress)
	}
	cfg.VideoContrast, cfg.VideoSharpness = 0, 0
	return video.ProcessFrames(ctx, src, cfg, progress)
}

func videoDetail(frame image.Image, cfg core.ConvertConfig, srcSize image.Point) image.Image {
	if cfg.VideoAutoDetail || (cfg.VideoContrast == 0 && cfg.VideoSharpness == 0) {
		return frame
	}
	var picture image.Rectangle
	if cfg.Letterbox {
		region := image.Rectangle{Max: srcSize}
		if cfg.CropEnabled && !cfg.CropRect.Empty() {
			region = region.Intersect(cfg.CropRect)
		}
		picture = imaging.LetterboxRect(region.Dx(), region.Dy())
	}
	return imaging.EnhanceFrame(frame, picture, cfg.VideoContrast, cfg.VideoSharpness)
}

func adjustFrames(ctx context.Context, frames []image.Image, cfg core.ConvertConfig, srcSize image.Point) ([]image.Image, error) {
	if cfg.VideoAutoDetail || cfg.VideoContrast == 0 && cfg.VideoSharpness == 0 {
		return frames, nil
	}
	out := make([]image.Image, len(frames))
	for i, frame := range frames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out[i] = videoDetail(frame, cfg, srcSize)
	}
	return out, nil
}

// keepFrames caches prepared frames unless the settings changed meanwhile.
func (gs *gifEditorState) keepFrames(frames []image.Image, gen int) {
	uiDo(func() {
		if gs.procGen == gen {
			gs.procFrames = frames
			gs.refreshFrameView()
		}
	})
}

func (gs *gifEditorState) writeParts(cfg core.ConvertConfig, parts []video.Part, fps float64) {
	names := make([]string, len(parts))
	for i, p := range parts {
		names[i] = cfg.Name
		if len(parts) > 1 {
			names[i] = fmt.Sprintf("%s_part%d", cfg.Name, i+1)
		}
		if err := video.WriteROM(cfg.OutputDir, names[i], p.ROM); err != nil {
			gs.compileFailed("Video error: ", err)
			return
		}
	}
	pct := video.PercentFromQuality(cfg.Quality)
	if len(parts) == 1 {
		gs.setStatus(fmt.Sprintf("ROM → %s/%s.gbc  (%s, %d frames, quality %d %%)",
			cfg.OutputDir, names[0], formatBytes(len(parts[0].ROM)), parts[0].FramesUsed, pct))
		return
	}
	gs.setStatus(fmt.Sprintf("%d ROMs → %s/%s_part1…%d.gbc  (%d frames, quality %d %%)",
		len(parts), cfg.OutputDir, cfg.Name, len(parts), parts[len(parts)-1].FirstFrame+parts[len(parts)-1].FramesUsed, pct))
	msg := fmt.Sprintf("The clip was split into %d ROMs:\n\n", len(parts))
	for i, p := range parts {
		msg += fmt.Sprintf("%s.gbc — %.1f–%.1f s (%d frames, %d banks)\n", names[i],
			float64(p.FirstFrame)/fps, float64(p.FirstFrame+p.FramesUsed)/fps, p.FramesUsed, p.Banks)
	}
	uiDo(func() { dialog.ShowInformation("Split into several ROMs", msg, gs.win) })
}

// longVideoSeconds is the clip length above which the video almost certainly
// won't fit into the ROM and decoding all frames may exhaust memory.
const longVideoSeconds = 3 * 60

// loadVideo runs on a background goroutine (file dialog callback).
func (gs *gifEditorState) loadVideo(path string) {
	var fps float64
	uiDoAndWait(func() {
		if v, ok := parseFPSInput(gs.fpsSelect.Text); ok {
			fps = v
		} else {
			fps = gs.targetFPS
		}
	})
	dur, err := ffmpeg.ProbeDuration(path)
	if err != nil || dur <= longVideoSeconds {
		gs.decodeVideo(path, true, fps)
		return
	}
	msg := fmt.Sprintf(
		"This video is %d:%02d long (more than 3 minutes).\n\n"+
			"It will most likely not fit into the ROM, and decoding all of its frames\n"+
			"may use up the memory and crash the application.\n\n"+
			"Trim the clip first for best results. Continue anyway?",
		int(dur)/60, int(dur)%60)
	uiDo(func() {
		dialog.ShowConfirm("Long video", msg, func(ok bool) {
			if ok {
				goSafe(gs.setStatus, func() { gs.decodeVideo(path, true, fps) })
			} else {
				gs.setStatus("Loading cancelled: video longer than 3 minutes.")
			}
		}, gs.win)
	})
}

// decodeVideo (background goroutine) extracts frames, and for a fresh load
// also audio, at the given frame rate. With fresh=false (frame-rate change)
// the crop, name and audio are kept.
func (gs *gifEditorState) decodeVideo(path string, fresh bool, fps float64) {
	if fresh && !gs.loading.CompareAndSwap(false, true) {
		gs.setStatus("Still loading the previous video…")
		return
	}

	if fresh {
		if sf, err := ffmpeg.ProbeFPS(path); err == nil && sf > 0 && fps > sf {
			fps = max(1, sf)
		}
	}
	// A modal dialog opened by FPS FocusLost would intercept the mouse-up
	// of the very click that moved focus to Compile.
	var prog *progressDialog
	if fresh {
		prog = newProgressDialog(gs.win, "Loading video")
		defer prog.close()
		prog.set(0, fmt.Sprintf("Extracting frames @ %g fps…", fps))
	}
	frames, srcSize, err := video.ExtractPreview(path, fps, func(done, total int) {
		if prog != nil && total > 0 {
			prog.set(0.9*float64(done)/float64(total), fmt.Sprintf("Decoding frames %d / %d…", done, total))
		}
	})
	if err != nil {
		uiDo(func() { gs.finishLoading(false) })
		gs.compileFailed("Video error: ", err)
		return
	}
	var audio []byte
	if fresh {
		prog.set(0.95, "Extracting audio…")
		audio = video.ExtractAudio(path)
	}

	uiDo(func() {
		gs.videoMode = true
		gs.videoSrcPath = path
		gs.targetFPS = fps
		if gs.syncSourceUI != nil {
			gs.syncSourceUI()
		}
		label := fmt.Sprintf("%g fps", fps)
		if fresh {
			options := make([]string, 0, len(video.FPSPresets)+1)
			custom := true
			for _, preset := range video.FPSPresets {
				options = append(options, fmt.Sprintf("%d fps", preset))
				custom = custom && fps != float64(preset)
			}
			if custom {
				options = append(options, label)
			}
			gs.fpsOptions = options
			gs.fpsSelect.SetOptions(options)
		}
		gs.fpsSelect.SetText(label)
		if fresh {
			gs.audioPCM = audio
			gs.setName(path)
		}
		gs.setFrames(frames, srcSize, uniformDelays(len(frames), fps), fresh)
		aud := "no audio"
		if gs.audioPCM != nil {
			aud = fmt.Sprintf("%d KB audio", len(gs.audioPCM)/1024)
		}
		gs.setStatus(fmt.Sprintf("Loaded: %s — %d frames @ %g fps, %s", filepath.Base(path), len(frames), fps, aud))
		gs.finishLoading(true)
	})
}

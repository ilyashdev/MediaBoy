package ui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"os"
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
	f, err := os.Open(path)
	if err != nil {
		gs.setStatus("Cannot open: " + err.Error())
		return
	}
	defer f.Close()

	m, err := gif.DecodeAll(f)
	if err != nil {
		gs.setStatus("GIF decode error: " + err.Error())
		return
	}
	frames := imaging.GIFToFrames(m)
	if len(frames) == 0 {
		gs.setStatus("GIF has no frames.")
		return
	}
	uiDo(func() {
		gs.setName(path)
		gs.setFrames(frames, image.Point{}, append([]int(nil), m.Delay...), true)
		gs.setStatus(fmt.Sprintf("Loaded: %s — %d frames", filepath.Base(path), len(frames)))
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
	gs.autoTimerMu.Lock()
	defer gs.autoTimerMu.Unlock()
	if gs.autoTimer != nil {
		gs.autoTimer.Stop()
	}
	gs.autoTimer = time.AfterFunc(120*time.Millisecond, func() {
		uiDo(func() {
			if len(gs.srcFrames) > 0 {
				gs.showFrame(gs.currentFrame)
				gs.scheduleEstimate()
			}
		})
	})
}

func (gs *gifEditorState) frameDelay(i int) time.Duration {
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

func (gs *gifEditorState) doCompile() {
	if len(gs.srcFrames) == 0 {
		gs.setStatus("Open a " + gs.kind() + " first.")
		return
	}
	src, cfg, cached, gen := gs.srcFrames, gs.cfg, gs.procFrames, gs.procGen
	fps, audio := gs.encodeParams()
	delays := gs.delays
	mode := gs.overflow
	videoMode, videoPath, videoFPS, srcSize := gs.videoMode, gs.videoSrcPath, gs.targetFPS, gs.srcSize
	cache, est, fitEst := gs.palCache, gs.estimate, gs.fitEst
	if cache == nil {
		cache = video.NewPaletteCache()
	}

	gs.cancelEstimate()
	runJob(&gs.busy, gs.setStatus, func() {
		defer uiDo(gs.scheduleEstimate)
		// The encode is deterministic: when the live estimate already made
		// this ROM, the compile only writes it.
		var res video.Result
		quality, ready := cfg.Quality, false
		switch {
		case (cfg.VideoCodec.IsTVP() || mode == overflowQuality) && fitEst != nil && fitEst.MaxMB == cfg.MaxVideoMB:
			res, quality, ready = fitEst.Result, fitEst.Quality, true
		case mode != overflowQuality && est != nil:
			res, ready = est.ROM(cfg.MaxVideoMB)
		}
		if !ready {
			prog := newCancelableProgressDialog(gs.win, "Compiling "+gs.kind())
			defer prog.close()
			frames := cached
			if frames == nil {
				var err error
				pcb := prog.phase(0, 0.4, "Preprocessing")
				if frames, err = prepareFrames(prog.ctx, videoMode, videoPath, videoFPS, srcSize, src, cfg, pcb); err != nil {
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
			if mode == overflowSplit && videoMode && !cfg.VideoCodec.IsTVP() {
				gs.compileParts(cfg, frames, audio, fps, prog)
				return
			}
			if !videoMode {
				if cfg.VideoCodec.IsTVP() {
					label := "Encoding TVP"
					if cfg.VideoCodec.IsDMG() {
						label = "Encoding TVP DMG"
					}
					res, err = video.BuildTVPGIF(prog.ctx, frames, delays, cfg, mode == overflowQuality, prog.phase(0.4, 1, label))
					if err == nil {
						quality = res.Quality
					}
				} else if mode == overflowQuality {
					res, quality, err = video.BuildGIFFit(prog.ctx, frames, delays, cfg.MaxVideoMB, cache, prog.phase(0.4, 1.0, "Fitting"))
				} else {
					res, err = video.BuildGIF(prog.ctx, frames, delays, quality, cfg.MaxVideoMB, prog.fitPhase(0.4, 1.0, false))
				}
			} else if cfg.VideoCodec.IsTVP() {
				label := "Encoding TVP"
				if cfg.VideoCodec.IsDMG() {
					label = "Encoding TVP DMG"
				}
				res, err = video.BuildTVP(prog.ctx, frames, audio, fps, cfg, mode == overflowQuality, prog.phase(0.4, 1, label))
				if err == nil {
					quality = res.Quality
				}
			} else if mode == overflowQuality {
				res, quality, err = video.BuildROMFit(prog.ctx, frames, audio, fps, cfg.MaxVideoMB, cache, nil, prog.phase(0.4, 1.0, "Fitting"))
			} else {
				res, err = video.BuildTrimmed(prog.ctx, frames, audio, fps, quality, cfg.MaxVideoMB, prog.fitPhase(0.4, 1.0, false))
			}
			if err != nil {
				gs.compileFailed("Video error: ", err)
				return
			}
		}
		if err := video.WriteROM(cfg.OutputDir, cfg.Name, res.ROM); err != nil {
			gs.compileFailed("Video error: ", err)
			return
		}
		qualityText := fmt.Sprintf("quality %d %%", video.PercentFromQuality(quality))
		if mode == overflowQuality {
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

// compileParts (background goroutine) splits the clip into ROMs that each fit
// Max ROM: name_part1.gbc, name_part2.gbc…, or name.gbc when one is enough.
func (gs *gifEditorState) compileParts(cfg core.ConvertConfig, frames []image.Image, audio []byte, fps float64, prog *progressDialog) {
	parts, err := video.BuildParts(prog.ctx, frames, audio, fps, cfg.Quality, cfg.MaxVideoMB, prog.fitPhase(0.4, 1.0, true))
	if err != nil {
		gs.compileFailed("Video error: ", err)
		return
	}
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
		len(parts), cfg.OutputDir, cfg.Name, len(parts), len(frames), pct))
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
			gs.targetFPS = v
		}
		fps = gs.targetFPS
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
	if !gs.loading.CompareAndSwap(false, true) {
		gs.setStatus("Still loading the previous video…")
		return
	}
	defer gs.loading.Store(false)

	if fresh {
		if sf, err := ffmpeg.ProbeFPS(path); err == nil && sf > 0 && fps > sf {
			fps = max(1, sf)
		}
	}
	prog := newProgressDialog(gs.win, "Loading video")
	defer prog.close()
	prog.set(0, fmt.Sprintf("Extracting frames @ %g fps…", fps))
	frames, srcSize, err := video.ExtractPreview(path, fps, func(done, total int) {
		if total > 0 {
			prog.set(0.9*float64(done)/float64(total), fmt.Sprintf("Decoding frames %d / %d…", done, total))
		}
	})
	if err != nil {
		gs.compileFailed("Video error: ", err)
		return
	}
	var audio []byte
	if fresh {
		prog.set(0.95, "Extracting audio…")
		audio = video.ExtractAudio(path)
	}

	uiDo(func() {
		gs.videoSrcPath = path
		gs.targetFPS = fps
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
	})
}

package ui

import (
	"context"
	"fmt"
	"image"
	"time"

	"MediaBoy/internal/core"
	"MediaBoy/internal/video"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// Both the live estimate and Compile use the same encoder and ROM limit.
type clipEstimate struct {
	video.Result
	quality int
	parts   []video.Part
}

type clipEncoder struct {
	cfg       core.ConvertConfig
	videoMode bool
	fps       float64
	audio     []byte
	delays    []int
	mode      overflowMode
	cache     *video.PaletteCache
}

func (gs *gifEditorState) encoder() clipEncoder {
	fps, audio := gs.encodeParams()
	return clipEncoder{gs.cfg, gs.videoMode, fps, audio, gs.delays, gs.overflow, gs.palCache}
}

func (e clipEncoder) build(ctx context.Context, frames []image.Image, progress func(int, int), passes video.FitProgress) (*clipEstimate, error) {
	cfg, fit := e.cfg, e.mode == overflowQuality
	q, mb := cfg.Quality, cfg.MaxVideoMB
	var res video.Result
	var err error
	switch {
	case cfg.VideoCodec.IsTVP():
		if e.videoMode {
			res, err = video.BuildTVP(ctx, frames, e.audio, e.fps, cfg, fit, progress)
		} else {
			res, err = video.BuildTVPGIF(ctx, frames, e.delays, cfg, fit, progress)
		}
		q = res.Quality
	case !e.videoMode && fit:
		res, q, err = video.BuildGIFFit(ctx, frames, e.delays, mb, e.cache, progress)
	case !e.videoMode:
		res, err = video.BuildGIF(ctx, frames, e.delays, q, mb, passes)
	case fit:
		res, q, err = video.BuildROMFit(ctx, frames, e.audio, e.fps, mb, e.cache, nil, progress)
	case e.mode == overflowSplit:
		parts, err := video.BuildParts(ctx, frames, e.audio, e.fps, q, mb, passes)
		return &clipEstimate{parts: parts, quality: q}, err
	default:
		res, err = video.BuildTrimmed(ctx, frames, e.audio, e.fps, q, mb, passes)
	}
	return &clipEstimate{Result: res, quality: q}, err
}

const estimateDelay = 700 * time.Millisecond

// estimateSem runs one estimate at a time: preparing the frames (ffmpeg)
// cannot be cancelled, so a newer estimate waits for it instead.
var estimateSem = make(chan struct{}, 1)

func (e clipEncoder) stages() int {
	switch e.cfg.VideoCodec {
	case core.CodecTVP:
		return 3
	case core.CodecTVPDMG:
		return 2
	}
	return 1
}

func progressText(label string, done, total, stages int) string {
	if total <= 0 {
		return label + "…"
	}
	if stages > 1 && total%stages == 0 {
		n := total / stages
		stage := max(0, done-1) / n
		return fmt.Sprintf("%s · stage %d/%d · frame %d/%d", label, stage+1, stages, done-stage*n, n)
	}
	return fmt.Sprintf("%s · frame %d/%d", label, done, total)
}

// The estimate produces the complete ROM. Keep its encoder running when
// Compile is pressed and write its result as soon as it is ready.
func (gs *gifEditorState) waitForEstimate() {
	gs.compilePending = true
	gs.waitLabel = widget.NewLabel(gs.estimateLbl.Text)
	gs.waitBar = widget.NewProgressBar()
	gs.waitBar.SetValue(gs.estFraction)
	cancel := widget.NewButton("Cancel", func() {
		gs.cancelEstimate()
		gs.estimateLbl.SetText("Estimate cancelled. Compile to try again.")
		gs.setStatus("Compilation cancelled.")
	})
	body := container.NewVBox(gs.waitLabel, gs.waitBar, container.NewCenter(cancel))
	gs.waiting = dialog.NewCustomWithoutButtons("Compiling "+gs.kind(), body, gs.win)
	gs.waiting.Resize(fyne.NewSize(380, 140))
	gs.waiting.Show()
}

func (gs *gifEditorState) endWait() {
	gs.waiting.Hide()
	gs.waiting, gs.waitLabel, gs.waitBar = nil, nil, nil
	gs.compilePending = false
	gs.compileBtn.Enable()
}

func (gs *gifEditorState) cancelEstimate() {
	if gs.waiting != nil {
		gs.endWait()
	}
	gs.estFraction = 0
	gs.estGen++
	if gs.estTimer != nil {
		gs.estTimer.Stop()
		gs.estTimer = nil
	}
	if gs.estCancel != nil {
		gs.estCancel()
		gs.estCancel = nil
	}
}

// scheduleEstimate drops the shown estimate and starts a new one after a pause.
func (gs *gifEditorState) scheduleEstimate() {
	gs.cancelEstimate()
	gs.estimate = nil
	if gs.estimateBar != nil {
		gs.estimateBar.Hide()
	}
	if gs.estimateLbl == nil || len(gs.srcFrames) == 0 {
		gs.refreshEstimate()
		return
	}
	gen := gs.estGen
	gs.estimateLbl.SetText("Estimating the ROM size…")
	gs.estTimer = time.AfterFunc(estimateDelay, func() { uiDo(func() { gs.startEstimate(gen) }) })
}

func (gs *gifEditorState) startEstimate(gen int) {
	if gen != gs.estGen || len(gs.srcFrames) == 0 || gs.busy.Load() {
		return // a compile schedules a new estimate when it is done
	}
	ctx, cancel := context.WithCancel(context.Background())
	gs.estCancel = cancel
	enc := gs.encoder()
	src, cfg, cached, procGen := gs.srcFrames, gs.cfg, gs.procFrames, gs.procGen
	videoPath, srcSize := gs.videoSrcPath, gs.srcSize

	goSafe(gs.setStatus, func() {
		defer cancel()
		select {
		case estimateSem <- struct{}{}:
			defer func() { <-estimateSem }()
		case <-ctx.Done():
			return
		}
		uiDo(func() {
			if gen == gs.estGen {
				gs.estimateLbl.SetText("Preparing frames…")
			}
		})
		frames := cached
		var err error
		if frames == nil {
			frames, err = prepareFrames(ctx, enc.videoMode, videoPath, enc.fps, srcSize, src, cfg, func(int, int) {})
			if err == nil {
				gs.keepFrames(frames, procGen)
			}
		}
		var est *clipEstimate
		if err == nil {
			frames, err = adjustFrames(ctx, frames, cfg, srcSize)
		}
		if err == nil {
			var last time.Time
			report := func(label string, done, total int) {
				if time.Since(last) < 200*time.Millisecond || ctx.Err() != nil {
					return
				}
				last = time.Now()
				fraction := float64(done) / float64(max(1, total))
				uiDo(func() {
					if gen == gs.estGen {
						gs.estimateLbl.SetText(label)
						gs.estFraction = fraction
						if gs.waiting != nil {
							gs.waitLabel.SetText(label)
							gs.waitBar.SetValue(fraction)
						}
					}
				})
			}
			report("Encoding…", 0, 0)
			est, err = enc.build(ctx, frames, func(done, total int) {
				report(progressText("Encoding", done, total, enc.stages()), done, total)
			}, func(part, pass, done, total int) {
				report(progressText(fmt.Sprintf("Part %d · pass %d", part, pass), done, total, 1), done, total)
			})
		}
		uiDo(func() {
			if gen != gs.estGen {
				return
			}
			gs.estCancel = nil
			write := gs.waiting != nil
			if write {
				gs.endWait()
			}
			if err != nil {
				gs.estimateLbl.SetText("Could not estimate the ROM size: " + err.Error())
				if write {
					gs.compileFailed("Video error: ", err)
				}
				return
			}
			gs.estimate = est
			gs.refreshEstimate()
			if write {
				gs.doCompile()
			}
		})
	})
}

func (gs *gifEditorState) refreshEstimate() {
	if gs.estimateLbl == nil {
		return
	}
	e := gs.estimate
	if e == nil {
		gs.estimateLbl.SetText("Open a " + gs.emptyKind() + " to see the ROM size.")
		return
	}
	used, size, count := e.Used, len(e.ROM), 1
	frames, total := e.FramesUsed, e.FramesTotal
	if len(e.parts) > 0 {
		count = len(e.parts)
		for _, p := range e.parts {
			used += p.Used
			size += len(p.ROM)
			frames += p.FramesUsed
		}
		total = frames
	}
	fps, _ := gs.encodeParams()
	seconds := func(n int) float64 {
		if !gs.videoMode && gs.cfg.VideoCodec.IsTVP() {
			return video.GIFDuration(gs.delays, n)
		}
		return float64(n) / fps
	}
	summary := fmt.Sprintf("Full clip · %.2f s", seconds(total))
	if !gs.videoMode && len(gs.srcFrames) == 1 {
		summary = "Still image · 160×144"
	}
	if frames < total {
		summary = fmt.Sprintf("Only %.2f of %.2f s fit · %.2f s cut", seconds(frames), seconds(total), seconds(total)-seconds(frames))
	}
	if gs.overflow == overflowQuality {
		summary += fmt.Sprintf(" · %d%% quality", video.PercentFromQuality(e.quality))
	}
	file := "File " + formatBytes(size)
	if count > 1 {
		file = fmt.Sprintf("%d files · %s total", count, formatBytes(size))
	}
	gs.estimateLbl.SetText(summary + "\n" + file)
	limit := count * max(1, gs.cfg.MaxVideoMB) << 20
	gs.estimateBar.TextFormatter = func() string {
		return fmt.Sprintf("%s used / %s limit", formatBytes(used), formatBytes(limit))
	}
	gs.estimateBar.SetValue(min(1.0, float64(used)/float64(limit)))
	gs.estimateBar.Show()
}

// formatBytes shows a size in KB below 1 MB, whole MB for cartridge sizes.
func formatBytes(n int) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MB", n>>20)
	case n >= 1<<20:
		return fmt.Sprintf("%.2f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", (n+1023)>>10)
}

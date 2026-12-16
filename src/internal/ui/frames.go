package ui

import (
	"fmt"
	"image"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"MediaBoy/internal/core"
	"MediaBoy/internal/video"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// gifEditorState drives both the GIF and the Video editors; videoMode switches
// the source (GIF decoder vs ffmpeg) and enables the video-only options.
type gifEditorState struct {
	cfg core.ConvertConfig
	win fyne.Window

	videoMode    bool
	allowVideo   bool
	targetFPS    float64
	audioPCM     []byte
	videoSrcPath string
	overflow     overflowMode

	srcFrames []*image.RGBA // video: scaled-down previews of the source
	srcSize   image.Point   // source frame size; the crop is in these pixels
	delays    []int

	procFrames []image.Image // preprocessed frames cache
	procGen    int           // bumped whenever procFrames is invalidated

	currentFrame int
	playing      bool
	playStop     chan struct{}

	busy           atomic.Bool // compiling
	loading        atomic.Bool // decoding a source
	compilePending bool
	frameControls  fyne.CanvasObject

	cropWidget     *CropWidget
	processedView  *canvas.Image
	previewEnabled bool
	inputLbl       *widget.Label
	frameSlider    *widget.Slider
	frameLabel     *widget.Label
	infoLbl        *lineLabel
	statusBar      *lineLabel
	playBtn        *widget.Button
	compileBtn     *widget.Button
	fpsSelect      *fpsSelectEntry
	fpsOptions     []string
	cropInfoLbl    *widget.Label

	settingsRefresh func()
	syncSourceUI    func()

	autoDetailCheck *widget.Check
	muteCheck       *widget.Check
	qualitySlider   *widget.Slider
	qualityVal      *widget.Label

	// ROM size estimate, see estimate.go
	estimateLbl *widget.Label
	estimateBar *widget.ProgressBar
	estimate    *clipEstimate
	estGen      int
	estTimer    *time.Timer
	estCancel   func()
	waiting     dialog.Dialog
	waitLabel   *widget.Label
	waitBar     *widget.ProgressBar
	estFraction float64
	// palCache holds the palette fits of procFrames, shared by every
	// estimate and compile of them.
	palCache *video.PaletteCache
}

func buildFramesEditorContent(win fyne.Window, mainCfg core.ConvertConfig, videoMode bool) (fyne.CanvasObject, *gifEditorState) {
	gs := &gifEditorState{
		cfg:        mainCfg,
		win:        win,
		videoMode:  videoMode,
		allowVideo: videoMode,
		targetFPS:  24,
	}
	gs.cfg.Mode = core.ModeCGB
	gs.cfg.Scaling = core.ScalingBilinear
	if !videoMode {
		gs.cfg.VideoContrast, gs.cfg.VideoSharpness = 0, 0
		gs.cfg.VideoAutoDetail = false
	}
	gs.cfg.BilateralEnabled = false
	gs.cfg.SharpenEnabled = false
	gs.cfg.PosterizeEnabled = false
	gs.cfg.DitheringEnabled = false
	if gs.cfg.MaxVideoMB <= 0 {
		gs.cfg.MaxVideoMB = 8
	}
	return gs.buildUI(), gs
}

func (gs *gifEditorState) kind() string {
	if gs.videoMode {
		return "video"
	}
	return "GIF"
}

func (gs *gifEditorState) emptyKind() string {
	if gs.allowVideo {
		return "video or GIF"
	}
	return "GIF"
}

func (gs *gifEditorState) sectionScope() string {
	if gs.allowVideo {
		return "video"
	}
	return "gif"
}

func (gs *gifEditorState) buildUI() fyne.CanvasObject {
	gs.cropWidget = NewCropWidget(func(r image.Rectangle) {
		gs.cfg.CropRect = r
		gs.cfg.CropEnabled = true
		gs.refreshCropInfo()
		gs.scheduleAutoConvert()
	})
	gs.inputLbl = secLabel("")
	gs.applyFitMode()
	gs.cropWidget.Placeholder = "Open a " + gs.emptyKind() + " to begin"

	gs.infoLbl = statusLabel("No " + gs.emptyKind() + " loaded")
	gs.frameLabel = widget.NewLabel("")
	gs.frameLabel.Alignment = fyne.TextAlignTrailing

	gs.frameSlider = widget.NewSlider(0, 1)
	gs.frameSlider.Step = 1
	gs.frameSlider.OnChanged = func(v float64) {
		if len(gs.srcFrames) == 0 || gs.playing {
			return
		}
		gs.showFrame(int(v))
	}

	step := func(d int) {
		if len(gs.srcFrames) == 0 {
			return
		}
		gs.stopPlay()
		n := (gs.currentFrame + d + len(gs.srcFrames)) % len(gs.srcFrames)
		gs.frameSlider.SetValue(float64(n))
		gs.showFrame(n)
	}
	prevBtn := widget.NewButtonWithIcon("", theme.MediaSkipPreviousIcon(), func() { step(-1) })
	nextBtn := widget.NewButtonWithIcon("", theme.MediaSkipNextIcon(), func() { step(+1) })
	gs.playBtn = widget.NewButtonWithIcon("", theme.MediaPlayIcon(), func() { gs.togglePlay() })

	frameControls := container.NewBorder(nil, nil,
		container.NewHBox(prevBtn, gs.playBtn, nextBtn),
		fixedWidth(190, gs.frameLabel),
		gs.frameSlider,
	)
	gs.frameControls = frameControls
	frameControls.Hide()
	gs.processedView = canvas.NewImageFromImage(nil)
	gs.processedView.FillMode = canvas.ImageFillContain
	gs.processedView.ScaleMode = canvas.ImageScalePixels
	gs.processedView.Hide()
	view := container.NewStack(gs.cropWidget, gs.processedView)
	toggle := widget.NewCheck("Preview 160×144", func(checked bool) {
		gs.previewEnabled = checked
		gs.refreshFrameView()
	})
	header := container.NewBorder(nil, nil, nil, toggle, gs.inputLbl)
	inputTile := newTile(container.NewBorder(
		header,
		container.NewVBox(frameControls, gs.infoLbl),
		nil, nil,
		view,
	))

	openLabel := "Open GIF…"
	if gs.allowVideo {
		openLabel = "Open video or GIF…"
	}
	openBtn := widget.NewButtonWithIcon(openLabel, theme.FolderOpenIcon(), func() {
		if gs.allowVideo {
			gs.openMedia()
		} else {
			gs.openGIF()
		}
	})
	openBtn.Importance = widget.HighImportance

	gs.statusBar = statusLabel("Open a " + gs.emptyKind() + " to begin.")

	left := container.NewBorder(openBtn, nil, nil, nil, gs.buildSettingsPanel())
	mainSplit := container.NewHSplit(left, inputTile)
	mainSplit.Offset = 0.28

	return container.NewBorder(nil, gs.statusBar, nil, nil, mainSplit)
}

func (gs *gifEditorState) buildSettingsPanel() fyne.CanvasObject {
	imgTab := gs.buildImageTab()
	exTab, exRefresh := gs.buildExportTab()
	gs.settingsRefresh = exRefresh

	tabs := container.NewAppTabs(
		container.NewTabItem("Image", imgTab),
		container.NewTabItem("Export", exTab),
	)
	tabs.SetTabLocation(container.TabLocationTop)
	return tabs
}

func (gs *gifEditorState) buildImageTab() fyne.CanvasObject {
	gs.cropInfoLbl = widget.NewLabel(cropInfoText(gs.cfg.CropRect))
	gs.cropInfoLbl.Wrapping = fyne.TextWrapWord
	resetCrop := func() {
		gs.cfg.CropRect = image.Rectangle{}
		gs.cfg.CropEnabled = false
		gs.cropWidget.CropRect = image.Rectangle{}
		gs.cropWidget.Refresh()
		gs.refreshCropInfo()
		gs.scheduleAutoConvert()
	}
	fitSelect := widget.NewSelect(fitLabels, func(v string) {
		lb := v == fitLabels[1]
		if lb == gs.cfg.Letterbox {
			return
		}
		gs.cfg.Letterbox = lb
		gs.applyFitMode()
		// A crop drawn for one mode has the wrong shape for the other.
		resetCrop()
	})
	if gs.cfg.Letterbox {
		fitSelect.SetSelectedIndex(1)
	} else {
		fitSelect.SetSelectedIndex(0)
	}
	cropSec := newSectionKey(gs.sectionScope(), "Crop", container.NewVBox(
		widget.NewForm(widget.NewFormItem("Fit", fitSelect)),
		gs.cropInfoLbl,
		widget.NewButtonWithIcon("Reset crop", theme.ContentUndoIcon(), resetCrop),
		hintLabel("Letterbox shows the whole frame with black bars, e.g. all of a 16:9 video. "+
			"The bars cost almost nothing, so the ROM holds more of the clip."),
	))

	scalingSelect := widget.NewSelect([]string{"Median", "Bilinear", "Nearest"}, func(v string) {
		if gs.cfg.Scaling == scalingFromString(v) {
			return
		}
		gs.cfg.Scaling = scalingFromString(v)
		gs.scheduleAutoConvert()
	})
	scalingSelect.SetSelectedIndex(int(gs.cfg.Scaling))
	form := widget.NewForm(widget.NewFormItem("Downscale", scalingSelect))

	if gs.allowVideo {
		opts := make([]string, len(video.FPSPresets))
		for i, v := range video.FPSPresets {
			opts[i] = fmt.Sprintf("%d fps", v)
		}
		fpsSelect := newFPSSelectEntry(opts, gs.applyFPS)
		gs.fpsSelect = fpsSelect
		gs.fpsOptions = opts
		fpsSelect.SetText(fmt.Sprintf("%g fps", gs.targetFPS))
		fpsSelect.OnSubmitted = gs.applyFPS
		fpsSelect.OnChanged = func(v string) {
			if slices.Contains(gs.fpsOptions, v) {
				gs.applyFPS(v)
			}
		}
		form.Append("Frame rate", fpsSelect)
		autoDetail := widget.NewCheck("Adaptive detail", nil)
		autoDetail.SetChecked(gs.cfg.VideoAutoDetail)
		autoDetail.OnChanged = func(v bool) {
			if gs.cfg.VideoAutoDetail == v {
				return
			}
			gs.cfg.VideoAutoDetail = v
			gs.scheduleAutoConvert()
		}
		gs.autoDetailCheck = autoDetail
		form.Append("Detail", autoDetail)
	}
	addControl := func(name string, value *int) {
		s := widget.NewSlider(0, 100)
		s.Step = 1
		s.SetValue(float64(*value))
		label := widget.NewLabel(strconv.Itoa(*value))
		s.OnChanged = func(v float64) {
			*value = int(v)
			label.SetText(strconv.Itoa(*value))
			if gs.cfg.VideoAutoDetail {
				gs.scheduleAutoConvert()
				return
			}
			gs.palCache = video.NewPaletteCache()
			gs.refreshFrameView()
			gs.scheduleEstimate()
		}
		form.Append(name, sliderRow(s, label))
	}
	addControl("Contrast", &gs.cfg.VideoContrast)
	addControl("Sharpness", &gs.cfg.VideoSharpness)

	objs := []fyne.CanvasObject{cropSec.tile, newSectionKey(gs.sectionScope(), "Frames", form).tile}
	if gs.allowVideo {
		objs = append(objs, hintLabel("Lower frame rates fit longer clips into the ROM."))
	}
	return panelColumn(objs...)
}

func (gs *gifEditorState) buildExportTab() (fyne.CanvasObject, func()) {
	gs.qualityVal = widget.NewLabel("")
	gs.qualitySlider = widget.NewSlider(video.MinPercent, 100)
	gs.qualitySlider.Step = 1
	gs.qualitySlider.OnChanged = func(v float64) {
		gs.qualityVal.SetText(fmt.Sprintf("%d %%", int(v)))
		if q := video.QualityFromPercent(int(v)); q != gs.cfg.Quality {
			gs.cfg.Quality = q
			gs.scheduleEstimate()
		}
	}
	gs.setQuality(gs.cfg.Quality)

	gbvForm := widget.NewForm()

	trimHintText := func() string {
		if gs.videoMode {
			return overflowHints[overflowTrim]
		}
		return "Trims animations that exceed the ROM limit."
	}
	rasterLabels := []string{
		"Auto (recommended)",
		"Off (smaller ROM)",
		"Max (best color)",
	}
	rasterHints := []string{
		"Adds extra colors mid-frame when ROM space allows. Best balance of colors and size.",
		"Single 32-color palette per frame. Smallest ROM and fastest encode, fewer colors.",
		"Swaps palettes on every frame for richer colors. Uses more ROM space.",
	}

	sizeSelect := widget.NewSelect([]string{"1 MB", "2 MB", "4 MB", "8 MB"}, func(v string) {
		if n, err := strconv.Atoi(strings.TrimSuffix(v, " MB")); err == nil {
			gs.cfg.MaxVideoMB = n
		}
		gs.scheduleEstimate()
	})
	sizeSelect.SetSelected(fmt.Sprintf("%d MB", gs.cfg.MaxVideoMB))

	var syncing bool
	overflowHint := hintLabel("")
	overflowSelect := widget.NewSelect(overflowLabels, nil)
	overflowSelect.SetSelectedIndex(int(gs.overflow))
	overflowSelect.OnChanged = func(v string) {
		for i, l := range overflowLabels {
			if l == v {
				gs.overflow = overflowMode(i)
			}
		}
		if gs.overflow == overflowTrim {
			overflowHint.SetText(trimHintText())
		} else {
			overflowHint.SetText(overflowHints[gs.overflow])
		}
		if gs.overflow == overflowQuality {
			gs.qualitySlider.Disable()
		} else {
			gs.qualitySlider.Enable()
		}
		if syncing {
			return
		}
		gs.scheduleEstimate()
	}

	codec := widget.NewSelect([]string{core.CodecTVP.String(), core.CodecTVPDMG.String(), core.CodecGBVP3.String()}, nil)
	codec.SetSelectedIndex(int(gs.cfg.VideoCodec))
	codecHint := hintLabel("")

	rasterHint := hintLabel("")
	rasterSelect := widget.NewSelect(rasterLabels, nil)
	rasterSelect.SetSelectedIndex(int(gs.cfg.TVPRaster))
	rasterSelect.OnChanged = func(v string) {
		switch v {
		case rasterLabels[core.RasterOff]:
			gs.cfg.TVPRaster = core.RasterOff
		case rasterLabels[core.RasterMax]:
			gs.cfg.TVPRaster = core.RasterMax
		default:
			gs.cfg.TVPRaster = core.RasterAuto
		}
		rasterHint.SetText(rasterHints[gs.cfg.TVPRaster])
		gs.scheduleEstimate()
	}

	lcd := widget.NewCheck("Real screen colors", func(v bool) {
		gs.cfg.TVPLCD = v
		if gs.cfg.VideoCodec.IsDMG() {
			gs.scheduleAutoConvert()
		} else {
			gs.scheduleEstimate()
		}
	})
	lcdHint := hintLabel("")
	ordered := widget.NewCheck("Smooth gradients (dithering)", func(v bool) { gs.cfg.TVPOrdered = v; gs.scheduleAutoConvert() })
	nearPal := widget.NewCheck("Softer color matching", func(v bool) { gs.cfg.TVPNearPalette = v; gs.scheduleEstimate() })
	lcd.SetChecked(gs.cfg.TVPLCD)
	ordered.SetChecked(gs.cfg.TVPOrdered)
	nearPal.SetChecked(gs.cfg.TVPNearPalette)

	cgbItems := []fyne.CanvasObject{
		widget.NewForm(widget.NewFormItem("Extra colors", rasterSelect)),
		rasterHint,
		ordered,
		hintLabel("Reduces color banding on skies and smooth areas; slightly softer detail."),
		nearPal,
		hintLabel("Reuses nearly identical colors between frames to save ROM space with minimal shift."),
	}
	var audioCodecBox *fyne.Container
	var audioCodecSelect *widget.Select
	var audioCodecHint *widget.Label
	var nearAudio *widget.Check
	audioCodecHints := []string{
		"Hybrid DPCM · 9198 Hz, fixed audio size, up to 90 video tiles per frame.",
		"CH3 · ~7645 Hz, compressed audio, up to 127 video tiles per frame.",
	}
	if gs.allowVideo {
		audioCodecLabels := []string{"Hybrid · 9198 Hz", "CH3 · 7645 Hz"}
		audioCodecHint = hintLabel(audioCodecHints[gs.cfg.TVPAudio])
		audioCodecSelect = widget.NewSelect(audioCodecLabels, nil)
		audioCodecSelect.SetSelectedIndex(int(gs.cfg.TVPAudio))
		nearAudio = widget.NewCheck("Compact audio (may add hiss)", func(v bool) {
			gs.cfg.TVPNearAudio = v
			gs.scheduleEstimate()
		})
		nearAudio.SetChecked(gs.cfg.TVPNearAudio)
		audioCodecBox = container.NewVBox(
			widget.NewForm(widget.NewFormItem("Sound", audioCodecSelect)),
			audioCodecHint,
		)
		cgbItems = append(cgbItems, nearAudio)
	}
	cgbOnly := container.NewVBox(cgbItems...)
	tvpSec := newSectionKey(gs.sectionScope(), "TVP Options", container.NewVBox(lcd, lcdHint, cgbOnly))

	syncCodecUI := func() {
		syncing = true
		defer func() { syncing = false }()
		if gs.compileBtn != nil {
			if gs.cfg.VideoCodec.IsDMG() {
				gs.compileBtn.SetText("Compile ROM (.gb)")
			} else {
				gs.compileBtn.SetText("Compile ROM (.gbc)")
			}
		}
		curCodecHints := []string{
			"Default GBC engine. Sharp 160×144 tiles, dynamic colors.",
			"Original Game Boy (4 shades, .gb). Up to 19.9 fps; higher rates are resampled.",
			"Legacy GBC engine for animated GIFs.",
		}
		curTrimHint := "Trims animations that exceed the ROM limit."
		if gs.videoMode {
			curCodecHints[0] = "GBC · 160×144, dynamic colors. Rates above 29.9 fps are resampled."
			curCodecHints[2] = "Legacy GBC engine. Supports up to 60 fps and splitting across multiple ROMs."
			curTrimHint = overflowHints[overflowTrim]
		}
		codecHint.SetText(curCodecHints[gs.cfg.VideoCodec])
		rasterHint.SetText(rasterHints[gs.cfg.TVPRaster])
		if gs.fpsSelect != nil {
			if gs.videoMode {
				gs.fpsSelect.Enable()
			} else {
				gs.fpsSelect.Disable()
			}
		}
		if gs.autoDetailCheck != nil {
			if gs.videoMode {
				gs.autoDetailCheck.Enable()
			} else {
				gs.autoDetailCheck.Disable()
			}
		}
		if gs.muteCheck != nil {
			if gs.videoMode {
				gs.muteCheck.Enable()
			} else {
				gs.muteCheck.Disable()
			}
		}
		switch gs.cfg.VideoCodec {
		case core.CodecTVPDMG:
			overflowSelect.Options = overflowLabels[:1]
			overflowSelect.Refresh()
			if gs.overflow != overflowTrim {
				overflowSelect.SetSelectedIndex(int(overflowTrim))
			}
			overflowSelect.Disable()
		case core.CodecTVP:
			overflowSelect.Options = overflowLabels[:2]
			overflowSelect.Refresh()
			if gs.overflow == overflowSplit {
				overflowSelect.SetSelectedIndex(int(overflowTrim))
			}
			overflowSelect.Enable()
		default:
			if gs.videoMode {
				overflowSelect.Options = overflowLabels
			} else {
				overflowSelect.Options = overflowLabels[:2]
				if gs.overflow == overflowSplit {
					overflowSelect.SetSelectedIndex(int(overflowTrim))
				}
			}
			overflowSelect.Refresh()
			overflowSelect.Enable()
		}
		if gs.cfg.VideoCodec.IsTVP() {
			tvpSec.tile.Show()
			lcd.Enable()
		} else {
			tvpSec.tile.Hide()
			lcd.Disable()
		}
		if gs.cfg.VideoCodec == core.CodecTVP {
			cgbOnly.Show()
			lcdHint.SetText("Adjusts colors for a real Game Boy Color LCD. Leave off for standard emulators.")
			ordered.Enable()
			nearPal.Enable()
			rasterSelect.Enable()
		} else {
			cgbOnly.Hide()
			lcdHint.SetText("Lifts dark midtones for a non-backlit original Game Boy screen.")
			ordered.Disable()
			nearPal.Disable()
			rasterSelect.Disable()
		}
		if audioCodecBox != nil {
			nearAudio.Hide()
			if gs.videoMode && gs.cfg.VideoCodec == core.CodecTVP {
				audioCodecBox.Show()
				if gs.cfg.MuteVideo {
					audioCodecSelect.Disable()
					audioCodecHint.SetText("Muted · uses high-budget silent player (up to 127 video tiles per frame).")
				} else {
					audioCodecSelect.Enable()
					audioCodecHint.SetText(audioCodecHints[gs.cfg.TVPAudio])
				}
				if !gs.cfg.MuteVideo && gs.cfg.TVPAudio == core.TVPAudioCH3 {
					nearAudio.Show()
				}
			} else {
				audioCodecBox.Hide()
			}
		}
		if gs.overflow == overflowQuality {
			gs.qualitySlider.Disable()
		} else {
			gs.qualitySlider.Enable()
		}
		if gs.overflow == overflowTrim {
			overflowHint.SetText(curTrimHint)
		} else {
			overflowHint.SetText(overflowHints[gs.overflow])
		}
	}
	gs.syncSourceUI = syncCodecUI

	if audioCodecSelect != nil {
		audioCodecSelect.OnChanged = func(v string) {
			if audioCodecSelect.SelectedIndex() == int(core.TVPAudioCH3) {
				gs.cfg.TVPAudio = core.TVPAudioCH3
			} else {
				gs.cfg.TVPAudio = core.TVPAudioDPCM
			}
			syncCodecUI()
			gs.scheduleEstimate()
		}
	}

	codec.OnChanged = func(v string) {
		switch v {
		case core.CodecTVPDMG.String():
			gs.cfg.VideoCodec = core.CodecTVPDMG
		case core.CodecGBVP3.String():
			gs.cfg.VideoCodec = core.CodecGBVP3
		default:
			gs.cfg.VideoCodec = core.CodecTVP
		}
		syncCodecUI()
		gs.scheduleAutoConvert()
	}

	gbvForm.Append("Codec", codec)
	gbvForm.Append("Max ROM", sizeSelect)
	gbvForm.Append("Quality", sliderRow(gs.qualitySlider, gs.qualityVal))
	if gs.allowVideo {
		muteCheck := widget.NewCheck("Mute", func(v bool) {
			gs.cfg.MuteVideo = v
			syncCodecUI()
			gs.scheduleEstimate()
		})
		muteCheck.SetChecked(gs.cfg.MuteVideo)
		gs.muteCheck = muteCheck
		gbvForm.Append("Audio", muteCheck)
	}
	gbvForm.Append("If too long", overflowSelect)
	overflowHintBox := container.NewVBox(codecHint, overflowHint)

	gs.estimateLbl = widget.NewLabel("")
	gs.estimateLbl.Wrapping = fyne.TextWrapWord
	gs.estimateLbl.TextStyle = fyne.TextStyle{Bold: true}
	gs.estimateBar = widget.NewProgressBar()
	gs.estimateBar.Hide()
	gs.refreshEstimate()

	hints := []fyne.CanvasObject{gbvForm}
	if audioCodecBox != nil {
		hints = append(hints, audioCodecBox)
	}
	hints = append(hints, overflowHintBox)
	encSec := newSectionKey(gs.sectionScope(), "Encoding", container.NewVBox(hints...))

	nameEntry := widget.NewEntry()
	nameEntry.SetText(gs.cfg.Name)
	nameEntry.SetPlaceHolder(strings.ToLower(gs.sectionScope()))
	nameEntry.OnChanged = func(v string) {
		if strings.TrimSpace(v) == "" {
			gs.cfg.Name = gs.sectionScope()
			return
		}
		gs.cfg.Name = core.SanitizeName(v)
	}

	outDirEntry := widget.NewEntry()
	outDirEntry.SetText(gs.cfg.OutputDir)
	outDirEntry.SetPlaceHolder("out")
	outDirEntry.OnChanged = func(v string) { gs.cfg.OutputDir = core.NormalizeOutputDir(v) }

	outputForm := widget.NewForm(
		widget.NewFormItem("Name", nameEntry),
		widget.NewFormItem("Folder", outDirEntry),
	)
	outputBtn := widget.NewButtonWithIcon("Output…", theme.SettingsIcon(), func() {
		d := dialog.NewCustom("ROM name and folder", "Done", outputForm, gs.win)
		d.Resize(fyne.NewSize(440, 180))
		d.Show()
	})

	gs.compileBtn = widget.NewButtonWithIcon("Compile ROM (.gbc)", theme.MediaPlayIcon(), func() { gs.doCompile() })
	gs.compileBtn.Importance = widget.HighImportance
	gs.compileBtn.Disable()
	syncCodecUI()
	actionBox := container.NewVBox(
		gs.compileBtn,
		container.NewGridWithColumns(2, outputBtn,
			widget.NewButtonWithIcon("Open folder", theme.FolderIcon(), func() { openOutputFolder(gs.cfg.OutputDir) })),
	)

	refresh := func() {
		nameEntry.SetText(gs.cfg.Name)
		outDirEntry.SetText(gs.cfg.OutputDir)
	}
	footer := container.NewVBox(gs.estimateLbl, gs.estimateBar, actionBox)
	return container.NewBorder(nil, footer, nil, nil, panelColumn(encSec.tile, tvpSec.tile)), refresh
}

func (gs *gifEditorState) openGIF() {
	pickFile("Open image or GIF", false, fileFilter{"Images and GIFs", slices.Concat(imageExts, gifExts)}, gs.setStatus, gs.loadGIF)
}

func (gs *gifEditorState) setName(path string) {
	gs.cfg.Name = core.NameFromPath(path)
	if gs.settingsRefresh != nil {
		gs.settingsRefresh()
	}
}

func (gs *gifEditorState) updateInfo() {
	if len(gs.srcFrames) == 0 {
		gs.infoLbl.SetText("No " + gs.emptyKind() + " loaded")
		return
	}
	if !gs.videoMode && len(gs.srcFrames) == 1 {
		gs.infoLbl.SetText(fmt.Sprintf("Still image · %d×%d px source", gs.srcSize.X, gs.srcSize.Y))
		return
	}
	fps := video.GIFFPS(gs.delays)
	if gs.videoMode {
		fps = gs.targetFPS
	}
	gs.infoLbl.SetText(fmt.Sprintf("%d frames  ·  %.1f fps  ·  %.1f s  ·  %d×%d px source",
		len(gs.srcFrames), fps, float64(len(gs.srcFrames))/fps, gs.srcSize.X, gs.srcSize.Y))
}

func (gs *gifEditorState) showFrame(i int) {
	if i < 0 || i >= len(gs.srcFrames) {
		return
	}
	gs.currentFrame = i

	delay := 10
	if i < len(gs.delays) && gs.delays[i] > 0 {
		delay = gs.delays[i]
	}
	gs.frameLabel.SetText(fmt.Sprintf("Frame %d / %d  ·  %d ms", i+1, len(gs.srcFrames), delay*10))

	gs.cropWidget.SrcImage = gs.srcFrames[i]
	gs.cropWidget.Refresh()
	gs.refreshFrameView()
}

func (gs *gifEditorState) refreshFrameView() {
	if gs.processedView == nil {
		return
	}
	if gs.previewEnabled && len(gs.procFrames) > 0 {
		gs.inputLbl.SetText("Before " + gs.kind() + " compression")
		gs.cropWidget.Hide()
		frame := gs.procFrames[min(gs.currentFrame, len(gs.procFrames)-1)]
		preview := videoDetail(frame, gs.cfg, gs.srcSize)
		if gs.cfg.VideoCodec.IsDMG() {
			gs.processedView.Image = video.DMGPreview(preview)
		} else {
			gs.processedView.Image = preview
		}
		gs.processedView.Show()
		gs.processedView.Refresh()
		return
	}
	gs.processedView.Hide()
	gs.processedView.Image = nil
	gs.cropWidget.Show()
	gs.applyFitMode()
	if gs.previewEnabled && len(gs.srcFrames) > 0 {
		gs.inputLbl.SetText("Input · preparing preview…")
	}
}

var fitLabels = []string{"Crop to fill the screen", "Letterbox (whole frame)"}

// applyFitMode sets up the crop widget for the fit mode: a crop to fill the
// screen keeps its shape and snaps to it; a letterboxed one is free.
func (gs *gifEditorState) applyFitMode() {
	gs.cropWidget.FixAspect = !gs.cfg.Letterbox
	gs.cropWidget.SnapFunc = snapGBRect
	gs.inputLbl.SetText("Input  ·  drag to crop (snaps to 160×144)")
	if gs.cfg.Letterbox {
		gs.cropWidget.SnapFunc = nil
		gs.inputLbl.SetText("Input  ·  drag to crop (any shape, letterboxed)")
	}
}

func (gs *gifEditorState) refreshCropInfo() {
	gs.cropInfoLbl.SetText(cropInfoText(gs.cfg.CropRect))
}

func (gs *gifEditorState) togglePlay() {
	if gs.playing {
		gs.stopPlay()
	} else {
		gs.startPlay()
	}
}

func (gs *gifEditorState) stopPlay() {
	if !gs.playing {
		return
	}
	gs.playing = false
	if gs.playStop != nil {
		close(gs.playStop)
		gs.playStop = nil
	}
	gs.playBtn.SetIcon(theme.MediaPlayIcon())
}

func (p *progressDialog) phase(lo, hi float64, label string) func(done, total int) {
	return func(done, total int) {
		if total <= 0 {
			return
		}
		p.set(lo+(hi-lo)*float64(done)/float64(total), progressText(label, done, total, 1))
	}
}

// fitPhase shows a Trim/Split encode. A part is encoded in several passes that
// each restart at its first frame, so the bar holds the furthest point reached
// instead of jumping back, and the caption names the part and pass.
func (p *progressDialog) fitPhase(lo, hi float64, split bool) video.FitProgress {
	reached := 0.0
	return func(part, pass, done, total int) {
		if total <= 0 {
			return
		}
		reached = max(reached, float64(done)/float64(total))
		label := fmt.Sprintf("Fitting · pass %d — frame %d / %d…", pass, done, total)
		if split {
			label = fmt.Sprintf("Part %d · pass %d — frame %d / %d…", part, pass, done, total)
		}
		p.set(lo+(hi-lo)*reached, label)
	}
}

// setQuality shows the encoder tolerance q on the percent slider.
func (gs *gifEditorState) setQuality(q int) {
	gs.qualitySlider.SetValue(float64(video.PercentFromQuality(q)))
	gs.qualityVal.SetText(fmt.Sprintf("%d %%", video.PercentFromQuality(q)))
	gs.cfg.Quality = q
}

func (gs *gifEditorState) warnTruncated(res video.Result) {
	mb := gs.cfg.MaxVideoMB
	if mb <= 0 {
		mb = 8
	}
	advice := "lower the Quality or trim the clip"
	if mb < 8 {
		advice = "raise the Max ROM size, " + advice
	}
	if gs.videoMode {
		advice = "lower the frame rate, " + advice
		if !gs.cfg.VideoCodec.IsTVP() {
			advice = "choose Split under “If too long”, " + advice
		}
	}
	msg := fmt.Sprintf(
		"Too long for a %d MB ROM — only %d of %d frames fit.\n"+
			"The rest were dropped and playback loops at the cut.\n\nTo fit more: %s.",
		mb, res.FramesUsed, res.FramesTotal, advice)
	dialog.ShowInformation("Output truncated", msg, gs.win)
}

func (gs *gifEditorState) encodeParams() (float64, []byte) {
	if gs.videoMode {
		if gs.cfg.MuteVideo {
			return gs.targetFPS, nil
		}
		return gs.targetFPS, gs.audioPCM
	}
	return video.GIFDisplayFPS, nil
}

func (gs *gifEditorState) openMedia() {
	pickFile("Open video or GIF", false,
		fileFilter{"Video & GIF", slices.Concat(videoExts, gifExts)},
		gs.setStatus, func(path string) {
			if hasExt(path, gifExts) {
				gs.loadGIF(path)
			} else {
				gs.loadVideo(path)
			}
		})
}

func (gs *gifEditorState) openVideo() {
	pickFile("Open Video", false,
		fileFilter{"Video", videoExts},
		gs.setStatus, gs.loadVideo)
}

func uniformDelays(n int, fps float64) []int {
	d := 10
	if fps > 0 {
		d = max(1, int(100/fps+0.5))
	}
	delays := make([]int, n)
	for i := range delays {
		delays[i] = d
	}
	return delays
}

// setFrames replaces the frames; srcSize is the size the crop is expressed in
// (zero means the frames' own size).
func (gs *gifEditorState) setFrames(frames []*image.RGBA, srcSize image.Point, delays []int, resetCrop bool) {
	gs.stopPlay()
	if srcSize == (image.Point{}) {
		srcSize = frames[0].Bounds().Size()
	}
	gs.srcFrames = frames
	gs.srcSize = srcSize
	gs.cropWidget.ImgSize = srcSize
	gs.delays = delays
	gs.invalidateFrames()
	gs.currentFrame = 0
	if resetCrop {
		gs.cfg.CropRect = image.Rectangle{}
		gs.cfg.CropEnabled = false
		gs.cropWidget.SetImage(frames[0])
	} else {
		gs.cropWidget.SrcImage = frames[0]
	}
	if len(frames) <= 1 {
		gs.frameControls.Hide()
		gs.frameSlider.Max = 1
		gs.frameSlider.SetValue(0)
		gs.frameSlider.Disable()
	} else {
		gs.frameControls.Show()
		gs.frameSlider.Max = float64(len(frames) - 1)
		gs.frameSlider.SetValue(0)
		gs.frameSlider.Enable()
	}
	if !gs.busy.Load() && !gs.compilePending {
		gs.compileBtn.Enable()
	}
	gs.refreshCropInfo()
	gs.showFrame(0)
	gs.updateInfo()
	gs.scheduleEstimate()
}

// overflowMode is what the video export does when the clip doesn't fit.
// (Cutting the video alone is gone: the player loops at the cut, so the audio
// past it, which the ROM held in full, was never heard. Trim drops both.)
type overflowMode int

const (
	overflowTrim overflowMode = iota
	overflowQuality
	overflowSplit
)

var overflowLabels = []string{"Trim the clip", "Fit by lowering the quality", "Split into several ROMs"}

var overflowHints = []string{
	"If the ROM fills up, the end of the video and audio will be cut.",
	"Chooses quality automatically. If the clip still exceeds the limit, the end is trimmed.",
	"Several ROMs: name_part1, name_part2…",
}

// setStatus is safe to call from any goroutine.
func (gs *gifEditorState) setStatus(msg string) {
	setText(gs.statusBar, msg)
}

func parseFPSInput(s string) (float64, bool) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "fps"))
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || !(v >= 1 && v <= 60) {
		return 0, false
	}
	return v, true
}

func (gs *gifEditorState) applyFPS(v string) {
	n, ok := parseFPSInput(v)
	if !ok {
		gs.setStatus("Frame rate must be between 1 and 60 fps.")
		if gs.fpsSelect != nil {
			gs.fpsSelect.SetText(fmt.Sprintf("%g fps", gs.targetFPS))
		}
		return
	}
	if n == gs.targetFPS {
		return
	}
	if gs.videoSrcPath == "" {
		gs.targetFPS = n
		if gs.fpsSelect != nil {
			gs.fpsSelect.SetText(fmt.Sprintf("%g fps", n))
		}
		return
	}
	if gs.loading.Load() {
		gs.setStatus("Still loading the video — try again in a moment.")
		gs.fpsSelect.SetText(fmt.Sprintf("%g fps", gs.targetFPS))
		return
	}
	path := gs.videoSrcPath
	if !gs.loading.CompareAndSwap(false, true) {
		return
	}
	gs.cancelEstimate()
	gs.estimate = nil
	gs.estimateBar.Hide()
	gs.estimateLbl.SetText("Updating frame rate…")
	goSafe(gs.setStatus, func() { gs.decodeVideo(path, false, n) })
}

type fpsSelectEntry struct {
	widget.SelectEntry
	onFocusLost func(string)
}

func newFPSSelectEntry(opts []string, onFocusLost func(string)) *fpsSelectEntry {
	e := &fpsSelectEntry{onFocusLost: onFocusLost}
	e.ExtendBaseWidget(e)
	e.SetOptions(opts)
	return e
}

func (e *fpsSelectEntry) FocusLost() {
	e.SelectEntry.FocusLost()
	if e.onFocusLost != nil {
		e.onFocusLost(e.Text)
	}
}

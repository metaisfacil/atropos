package ui

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"atropos/internal/raster"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
)

type stubBackend struct {
	nextID             int
	previews           map[string]*image.NRGBA
	calibPreviews      map[string]*image.NRGBA
	compositorPreviews map[string]*image.NRGBA
	current            *image.NRGBA
	corners            []image.Point
	settings           AllSettings
	lastStitchReq      CompositorStitchRequest
	lastOverlayReq     CompositorStitchRequest
	sam3Status         SAM3Status
	sam3DetectResult   *SAM3DetectResult
	sam3DetectErr      error
	sam3DetectCalls    int
	sam3LastDetectReq  SAM3DetectRequest
	sam3CropCalls      int
	sam3LastCropReq    SAM3CropRequest
	sam3CancelCalls    int
	sam3ResetCalls     int
	sam3DeleteCalls    int
	sam3DeleteResult   *SAM3DeleteResult
	sam3DeleteErr      error
}

func newStubBackend() *stubBackend {
	return &stubBackend{
		previews:           make(map[string]*image.NRGBA),
		calibPreviews:      make(map[string]*image.NRGBA),
		compositorPreviews: make(map[string]*image.NRGBA),
		settings: AllSettings{
			TouchupBackend:            "patchmatch",
			IOPaintURL:                "http://127.0.0.1:8086/",
			PatchMatchGradientBlend:   true,
			WarpFillMode:              "clamp",
			WarpFillColor:             "#ffffff",
			CropEdgePixels:            3,
			DiscCenterCutout:          true,
			DiscCutoutPercent:         11,
			CornerMaxCorners:          500,
			CornerMinDistance:         100,
			CornerSettingsVersion:     1,
			TouchupRemainsActive:      true,
			StraightEdgeRemainsActive: true,
			AutoDetectOnModeSwitch:    true,
			SAM3Prompts:               defaultSAM3PromptsText,
			SAM3Confidence:            defaultSAM3ConfPct,
			SAM3Margin:                0,
			SAM3NonRectMargin:         defaultSAM3NonRectMarginPct,
			SAM3Precision:             defaultSAM3Precision,
		},
		sam3Status: SAM3Status{Ready: true, OrientReady: true, Precision: defaultSAM3Precision, Dir: "/tmp/sam3"},
	}
}

func (s *stubBackend) registerPreview(img *image.NRGBA) string {
	s.nextID++
	url := fmt.Sprintf("/preview/stub-%d.jpg", s.nextID)
	s.previews[url] = img
	return url
}

func (s *stubBackend) cleanResult(msg string) *ProcessResult {
	if s.current == nil {
		return &ProcessResult{Message: msg}
	}
	b := s.current.Bounds()
	return &ProcessResult{
		Preview: s.registerPreview(s.current),
		Width:   b.Dx(),
		Height:  b.Dy(),
		Message: msg,
	}
}

func decodeTestPNG(path string) (*image.NRGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		return nil, err
	}
	return raster.ToNRGBA(img), nil
}

func (s *stubBackend) SetHost(AppHost)                 {}
func (s *stubBackend) Logf(string, ...interface{})     {}
func (s *stubBackend) OpenURL(string) error            { return nil }
func (s *stubBackend) GetAllSettings() AllSettings     { return s.settings }
func (s *stubBackend) SaveAllSettings(c AllSettings) error {
	s.settings = c
	if c.SAM3Precision != "" {
		s.sam3Status.Precision = c.SAM3Precision
	}
	return nil
}
func (s *stubBackend) GetLaunchArgs() LaunchArgs       { return LaunchArgs{} }
func (s *stubBackend) OpenImageDialog() (string, error) { return "", nil }
func (s *stubBackend) OpenSaveDialog() (string, error)  { return "", nil }
func (s *stubBackend) LoadImage(req LoadImageRequest) (*ImageInfo, error) {
	img, err := decodeTestPNG(req.FilePath)
	if err != nil {
		return nil, err
	}
	s.current = img
	s.corners = []image.Point{{X: 24, Y: 20}, {X: img.Bounds().Dx() - 24, Y: 20}}
	b := img.Bounds()
	return &ImageInfo{
		Width:   b.Dx(),
		Height:  b.Dy(),
		Preview: s.registerPreview(img),
		Format:  "PNG",
		SuggestedCornerParams: SuggestedCornerParams{
			MinDistance: 100,
			MaxCorners:  500,
		},
	}, nil
}
func (s *stubBackend) LoadImageFromClipboard() (*ImageInfo, error) { return nil, fmt.Errorf("empty") }
func (s *stubBackend) SaveImage(SaveRequest) (*ProcessResult, error) { return &ProcessResult{}, nil }
func (s *stubBackend) RecropImage() (*ImageInfo, error)              { return nil, fmt.Errorf("none") }
func (s *stubBackend) RunPostSaveCommand(string, string) error       { return nil }
func (s *stubBackend) GetCleanPreview() (*ProcessResult, error)      { return s.cleanResult("Ready"), nil }
func (s *stubBackend) DetectCorners(CornerDetectRequest) (*ProcessResult, error) {
	res := s.cleanResult("Detected corners")
	res.Corners = append([]image.Point(nil), s.corners...)
	return res, nil
}
func (s *stubBackend) CancelCornerDetect() {}
func (s *stubBackend) ClickCorner(req ClickCornerRequest) (*ClickCornerResult, error) {
	return &ClickCornerResult{SnappedX: req.X, SnappedY: req.Y, Count: 1}, nil
}
func (s *stubBackend) RestoreCornerOverlay(RestoreCornerOverlayRequest) (*ProcessResult, error) {
	res := s.cleanResult("Restored corners")
	res.Corners = append([]image.Point(nil), s.corners...)
	return res, nil
}
func (s *stubBackend) UndoLastCorner() int                          { return 0 }
func (s *stubBackend) ResetCorners() (*ProcessResult, error) {
	res := s.cleanResult("Reset")
	res.Corners = append([]image.Point(nil), s.corners...)
	return res, nil
}
func (s *stubBackend) SkipCrop() (*ProcessResult, error)            { return s.cleanResult("Skipped"), nil }
func (s *stubBackend) DrawDisc(req DiscDrawRequest) (*ProcessResult, error) {
	d := req.Radius * 2
	if d < 2 {
		d = 2
	}
	img := image.NewNRGBA(image.Rect(0, 0, d, d))
	s.current = img
	res := s.cleanResult("Disc drawn")
	res.DiscCenterX = req.CenterX
	res.DiscCenterY = req.CenterY
	res.DiscRadius = req.Radius
	return res, nil
}
func (s *stubBackend) StraightEdgeRotate(StraightEdgeRotateRequest) (*ProcessResult, error) { return s.cleanResult(""), nil }
func (s *stubBackend) RotateDisc(DiscRotateRequest) (*ProcessResult, error)                 { return s.cleanResult(""), nil }
func (s *stubBackend) ShiftDisc(ShiftDiscRequest) (*ProcessResult, error)                   { return s.cleanResult(""), nil }
func (s *stubBackend) DiscShiftPreview() (*DiscShiftPreview, error) {
	return nil, fmt.Errorf("stub: no disc shift preview")
}
func (s *stubBackend) GetPixelColor(PixelColorRequest) (*ProcessResult, error)              { return s.cleanResult(""), nil }
func (s *stubBackend) SetFeatherRadius(FeatherRadiusRequest) (*ProcessResult, error)        { return s.cleanResult(""), nil }
func (s *stubBackend) SetFeatherSize(FeatherSizeRequest) (*ProcessResult, error)            { return s.cleanResult(""), nil }
func (s *stubBackend) SetDiscSettings(DiscSettings) (*ProcessResult, error)                 { return s.cleanResult(""), nil }
func (s *stubBackend) ResetDisc() (*ProcessResult, error)                                   { return s.cleanResult("Reset"), nil }
func (s *stubBackend) AddLine(LineAddRequest) (*ProcessResult, error)                       { return &ProcessResult{}, nil }
func (s *stubBackend) SetLines([]LineAddRequest) (*ProcessResult, error)                    { return &ProcessResult{}, nil }
func (s *stubBackend) ProcessLines() (*ProcessResult, error)                                { return s.cleanResult(""), nil }
func (s *stubBackend) ClearLines() (*ProcessResult, error)                                  { return s.cleanResult("Reset"), nil }
func (s *stubBackend) NormalCrop(NormalCropRequest) (*ProcessResult, error)                 { return s.cleanResult(""), nil }
func (s *stubBackend) ResetNormal() (*ProcessResult, error)                                 { return s.cleanResult("Reset"), nil }
func (s *stubBackend) SAM3Status() SAM3Status                                               { return s.sam3Status }
func (s *stubBackend) SAM3Detect(req SAM3DetectRequest) (*SAM3DetectResult, error) {
	s.sam3DetectCalls++
	s.sam3LastDetectReq = req
	if s.sam3DetectErr != nil {
		return nil, s.sam3DetectErr
	}
	if s.sam3DetectResult != nil {
		return s.sam3DetectResult, nil
	}
	return &SAM3DetectResult{Message: "No objects found"}, nil
}
func (s *stubBackend) SAM3Crop(req SAM3CropRequest) (*ProcessResult, error) {
	s.sam3CropCalls++
	s.sam3LastCropReq = req
	img := image.NewNRGBA(image.Rect(0, 0, 80, 60))
	s.current = img
	return s.cleanResult(fmt.Sprintf("Cropped object %d", req.Index+1)), nil
}
func (s *stubBackend) ResetSAM3() (*ProcessResult, error) {
	s.sam3ResetCalls++
	return s.cleanResult("SAM3 crop reset"), nil
}
func (s *stubBackend) CancelSAM3() bool           { s.sam3CancelCalls++; return false }
func (s *stubBackend) SAM3Progress() SAM3Progress { return SAM3Progress{} }
func (s *stubBackend) DeleteSAM3Models() (*SAM3DeleteResult, error) {
	s.sam3DeleteCalls++
	if s.sam3DeleteErr != nil {
		return nil, s.sam3DeleteErr
	}
	removed := s.sam3Status.CachedBytes
	s.sam3Status.Ready = false
	s.sam3Status.Loaded = false
	s.sam3Status.Device = ""
	s.sam3Status.OrientReady = false
	s.sam3Status.CachedBytes = 0
	if s.sam3Status.MissingBytes == 0 {
		s.sam3Status.MissingBytes = 890 * 1024 * 1024
	}
	if s.sam3DeleteResult != nil {
		return s.sam3DeleteResult, nil
	}
	return &SAM3DeleteResult{
		RemovedBytes: removed,
		Message:      "Deleted cached SAM3 models",
	}, nil
}
func (s *stubBackend) Undo() (*ProcessResult, error)                                        { return &ProcessResult{}, nil }
func (s *stubBackend) Redo() (*ProcessResult, error)                                        { return &ProcessResult{}, nil }
func (s *stubBackend) Crop(CropRequest) (*ProcessResult, error)                             { return s.cleanResult(""), nil }
func (s *stubBackend) Rotate(RotateRequest) (*ProcessResult, error)                         { return s.cleanResult(""), nil }
func (s *stubBackend) ResizeImage(ResizeRequest) (*ProcessResult, error)                    { return s.cleanResult(""), nil }
func (s *stubBackend) TrimBorders() (*ProcessResult, error)                                 { return s.cleanResult(""), nil }
func (s *stubBackend) AutoContrast(AutoContrastRequest) (*ProcessResult, error)             { return s.cleanResult(""), nil }
func (s *stubBackend) Descreen(DescreenRequest) (*ProcessResult, error)                     { return s.cleanResult(""), nil }
func (s *stubBackend) DustRemoval(DustRemovalRequest) (*ProcessResult, error)               { return s.cleanResult(""), nil }
func (s *stubBackend) SetLevels(SetLevelsRequest) (*ProcessResult, error)                   { return s.cleanResult(""), nil }
func (s *stubBackend) CopySelectionToClipboard(AdjustmentSelection) (string, error)         { return "", nil }
func (s *stubBackend) TouchUpApplyStrokes(TouchUpStrokeRequest) (*ProcessResult, error)   { return s.cleanResult(""), nil }
func (s *stubBackend) CancelTouchup() bool                                                  { return false }
func (s *stubBackend) ResolvePreviewImage(url string) (*image.NRGBA, bool) {
	img, ok := s.previews[url]
	return img, ok
}
func (s *stubBackend) ResolveCalibrationImage(url string) (*image.NRGBA, bool) {
	img, ok := s.calibPreviews[url]
	return img, ok
}
func (s *stubBackend) ResolveCompositorImage(url string) (*image.NRGBA, bool) {
	img, ok := s.compositorPreviews[url]
	return img, ok
}
func (s *stubBackend) registerCompositorPreview(img *image.NRGBA) string {
	s.nextID++
	url := fmt.Sprintf("/compositor/stub-%d.jpg", s.nextID)
	s.compositorPreviews[url] = img
	return url
}
func (s *stubBackend) CalibrationOpenFilesDialog() ([]string, error) { return nil, nil }
func (s *stubBackend) CalibrationLoadImage(req CalibrationLoadRequest) (*CalibrationImageInfo, error) {
	img, err := decodeTestPNG(req.FilePath)
	if err != nil {
		return nil, err
	}
	s.nextID++
	url := fmt.Sprintf("/calib/stub-%d.jpg", s.nextID)
	s.calibPreviews[url] = img
	return &CalibrationImageInfo{
		ImagePath: req.FilePath,
		Preview:   url,
		Width:     img.Bounds().Dx(),
		Height:    img.Bounds().Dy(),
	}, nil
}
func (s *stubBackend) CalibrationClearPreview() {}
func (s *stubBackend) CalibrationSaveDataset(CalibrationSaveRequest) (*CalibrationSaveResult, error) {
	return &CalibrationSaveResult{Cancelled: true}, nil
}
func (s *stubBackend) CompositorOpenFilesDialog() ([]string, error)                { return nil, nil }
func (s *stubBackend) CompositorStitch(req CompositorStitchRequest) (*CompositorResult, error) {
	s.lastStitchReq = req
	return &CompositorResult{
		Preview: s.registerCompositorPreview(image.NewNRGBA(image.Rect(0, 0, 120, 80))),
		Width:   120,
		Height:  80,
		Message: "Stitched",
	}, nil
}
func (s *stubBackend) CompositorAlignOverlay(req CompositorStitchRequest) (*CompositorResult, error) {
	s.lastOverlayReq = req
	return &CompositorResult{
		Preview: s.registerCompositorPreview(image.NewNRGBA(image.Rect(0, 0, 120, 80))),
		Width:   120,
		Height:  80,
		Message: "Aligned",
	}, nil
}
func (s *stubBackend) CompositorAddMask(CompositorMaskRequest) (*CompositorResult, error) {
	return &CompositorResult{}, nil
}
func (s *stubBackend) CompositorUndoMask() (*CompositorResult, error)        { return &CompositorResult{}, nil }
func (s *stubBackend) CompositorClearMasks() (*CompositorResult, error)      { return &CompositorResult{}, nil }
func (s *stubBackend) CompositorRefreshPreview() (*CompositorResult, error)  { return &CompositorResult{}, fmt.Errorf("none") }
func (s *stubBackend) CompositorLoadResult(CompositorLoadResultRequest) (*ImageInfo, error) {
	return nil, fmt.Errorf("none")
}

func writeTestScanPNG(t *testing.T, name string, w, h int) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	bg := color.NRGBA{R: 20, G: 20, B: 20, A: 255}
	fg := color.NRGBA{R: 235, G: 230, B: 220, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x >= 24 && x < w-24 && y >= 20 && y < h-20 {
				img.SetNRGBA(x, y, fg)
			} else {
				img.SetNRGBA(x, y, bg)
			}
		}
	}
	p := filepath.Join(t.TempDir(), name)
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create test png: %v", err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return p
}

func newTestEditorUI(t *testing.T) *EditorUI {
	t.Helper()
	ui := NewEditorUI(newStubBackend(), nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.InitOnStartup()
	return ui
}

func TestResizeModalAspectLockAndUpscaleConfirm(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "main.png", 240, 180)
	ui.handleModeSwitch("normal")
	ui.loadFile(scan, false)
	ui.handleSkipCrop()

	ui.resizeState.open(ui)
	ui.resizeState.setWidth(480)
	if ui.resizeState.height != 360 || ui.resizeState.scalePct != 200 {
		t.Fatalf("aspect-locked resize = (%d,%d @ %d%%), want (480,360 @ 200%%)",
			ui.resizeState.width, ui.resizeState.height, ui.resizeState.scalePct)
	}
	ui.resizeState.setWidth(2000)
	ui.resizeState.tryApply(ui)
	if ui.confirmDialog == nil {
		t.Fatal("expected 2M-pixel upscale confirmation dialog")
	}
}

func TestHeadlessLayoutAllModesAccordionsAndModals(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "layout.png", 240, 180)

	renderFrame := func(name string) {
		t.Helper()
		var ops op.Ops
		gtx := layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1280, 900)),
			Now:         time.Now(),
		}
		dims := ui.layoutRoot(gtx)
		if dims.Size != image.Pt(1280, 900) {
			t.Fatalf("%s: root dims = %v, want (1280,900)", name, dims.Size)
		}
	}

	// 1. Unloaded initial view
	renderFrame("unloaded")

	// 2. Loaded across all 4 modes with open accordions & sub-tools
	ui.loadFile(scan, false)
	ui.accAdjustmentsOpen = true
	ui.accToolsOpen = true
	ui.accShortcutsOpen = true
	ui.useDescreenTool = true
	ui.useDustRemovalTool = true
	ui.useTouchupTool = true
	ui.adjustmentSelectionActive = true
	ui.adjustmentRect = &rectI{X1: 10, Y1: 10, X2: 100, Y2: 80}
	ui.touchupCursor = &touchupCursorState{X: 50, Y: 50}
	renderFrame("corner_accordions")

	ui.handleModeSwitch("disc")
	ui.discActive = true
	ui.discCenter = image.Pt(120, 90)
	ui.discRadius = 60
	ui.discInitialRadius = 60
	ui.settings.DiscCenterCutout = true
	ui.accAdjustmentsOpen = true
	ui.accShortcutsOpen = true
	renderFrame("disc_active")

	ui.handleModeSwitch("line")
	ui.lines = []lineI{{X1: 20, Y1: 20, X2: 220, Y2: 25}, {X1: 220, Y1: 25, X2: 215, Y2: 160}}
	renderFrame("line_mode")

	ui.handleModeSwitch("normal")
	ui.normalRect = &rectI{X1: 15, Y1: 15, X2: 180, Y2: 140}
	renderFrame("normal_mode")

	// 3. Every open modal
	ui.errorMessage = "Sample error message"
	renderFrame("error_modal")
	ui.errorMessage = ""

	ui.confirmDialog = &confirmDialogState{
		Title: "Confirm", Message: "Save changes?", YesLabel: "Save", NoLabel: "Don't save", CancelLabel: "Cancel",
		YesVariant: btnPrimary, NoVariant: btnDanger,
	}
	renderFrame("confirm_modal")
	ui.confirmDialog = nil

	ui.aboutOpen = true
	renderFrame("about_modal")
	ui.aboutOpen = false

	ui.resizeState.open(ui)
	renderFrame("resize_modal")
	ui.resizeOpen = false

	ui.optionsState.open(ui)
	for _, tab := range optionsTabs {
		ui.optionsState.activeTab = tab.id
		renderFrame("options_" + tab.id)
	}
	ui.optionsOpen = false

	ui.compositorState.open(ui)
	ui.compositorState.paths = []string{scan, scan}
	ui.compositorState.orientation = "ltr"
	renderFrame("compositor_stitch")
	ui.compositorState.orientation = "overlay"
	ui.compositorState.alignedLayers = 2
	ui.compositorState.previewURL = ui.preview
	ui.compositorState.previewDims = ui.realImageDims
	ui.compositorState.maskStroke = []f32.Point{f32.Pt(0.2, 0.2), f32.Pt(0.5, 0.5)}
	renderFrame("compositor_overlay")
	ui.compositorOpen = false

	ui.calibState.open(ui)
	ui.calibState.addPaths([]string{scan}, ui)
	ui.calibState.corners = []CalibrationPoint{{X: 24, Y: 20}, {X: 215, Y: 20}}
	renderFrame("calibration_modal")
	ui.calibState.closeNow(ui)
}

func TestModalCardClickDoesNotCloseOptions(t *testing.T) {
	ui := newTestEditorUI(t)

	if &ui.optionsState.modalTags.scrim == &ui.optionsState.modalTags.card {
		t.Fatal("modalTags.scrim and modalTags.card alias to the same address")
	}
	vp := ui.mainViewport
	if &vp.canvasTag == &vp.hScrollTag || &vp.canvasTag == &vp.vScrollTag || &vp.hScrollTag == &vp.vScrollTag {
		t.Fatal("viewport pointer tags alias to the same address")
	}

	var router input.Router
	var ops op.Ops
	frame := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1280, 900)),
			Now:         time.Now(),
		}
		ui.layoutRoot(gtx)
		router.Frame(&ops)
	}

	ui.optionsState.open(ui)
	if !ui.optionsOpen {
		t.Fatal("expected optionsOpen=true after open")
	}
	frame()

	// Click inside the Options card background (header area around centered 540x480 card)
	router.Queue(
		pointer.Event{
			Kind:     pointer.Press,
			Source:   pointer.Mouse,
			Buttons:  pointer.ButtonPrimary,
			Position: f32.Pt(640, 225),
		},
		pointer.Event{
			Kind:     pointer.Release,
			Source:   pointer.Mouse,
			Position: f32.Pt(640, 225),
		},
	)
	frame()
	if !ui.optionsOpen {
		t.Fatal("clicking inside Options card background unexpectedly closed the modal")
	}

	// Click outside the Options card on the dark backdrop scrim
	router.Queue(
		pointer.Event{
			Kind:     pointer.Press,
			Source:   pointer.Mouse,
			Buttons:  pointer.ButtonPrimary,
			Position: f32.Pt(20, 20),
		},
		pointer.Event{
			Kind:     pointer.Release,
			Source:   pointer.Mouse,
			Position: f32.Pt(20, 20),
		},
	)
	frame()
	if ui.optionsOpen {
		t.Fatal("clicking backdrop scrim did not close Options modal")
	}
}

func TestDustRemovalDropdownOpensAndSelectsOption(t *testing.T) {
	ui := newTestEditorUI(t)
	ui.dustLevel = "medium"
	opts := []uiSelectOption{
		{Value: "low", Label: "Low"},
		{Value: "medium", Label: "Medium"},
		{Value: "high", Label: "High"},
	}

	var router input.Router
	var ops op.Ops
	frame := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(300, 400)),
			Now:         time.Now(),
		}
		ui.overlays.beginFrame(gtx)
		layout.Inset{Top: unit.Dp(10), Left: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			cg := gtx
			cg.Constraints.Min = image.Pt(160, 0)
			cg.Constraints.Max.X = 160
			return ui.ddDustLevel.Layout(cg, ui.th, ui.overlays, opts, ui.dustLevel, true, func(val string) {
				ui.dustLevel = val
			})
		})
		ui.overlays.layoutOverlayPass(gtx)
		router.Frame(&ops)
	}

	frame()

	// Click trigger button to open dropdown.
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(60, 22)},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(60, 22)},
	)
	frame()
	frame()
	if !ui.ddDustLevel.open {
		t.Fatal("expected Dust removal dropdown to open when clicked")
	}

	// Click first popup option ("Low") below anchorPos.
	optPt := f32.Pt(ui.ddDustLevel.anchorPos.X+40, ui.ddDustLevel.anchorPos.Y+14)
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: optPt},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: optPt},
	)
	frame()
	if ui.ddDustLevel.open {
		t.Fatal("expected dropdown to close after selecting an option")
	}
	if ui.dustLevel != "low" {
		t.Fatalf("dustLevel = %q, want %q", ui.dustLevel, "low")
	}

	// Re-open and click outside to dismiss without changing selection.
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(60, 22)},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(60, 22)},
	)
	frame()
	frame()
	if !ui.ddDustLevel.open {
		t.Fatal("expected Dust removal dropdown to re-open on second click")
	}
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(250, 300)},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(250, 300)},
	)
	frame()
	if ui.ddDustLevel.open {
		t.Fatal("expected outside click to dismiss dropdown")
	}
	if ui.dustLevel != "low" {
		t.Fatalf("dustLevel changed on dismiss to %q, want %q", ui.dustLevel, "low")
	}
}

func TestAdjustmentsSelectionHeaderIconDoesNotCollapseAccordion(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "acc_select.png", 200, 160)
	ui.loadFile(scan, false)
	ui.accAdjustmentsOpen = true

	var router input.Router
	var ops op.Ops
	frame := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(320, 400)),
			Now:         time.Now(),
		}
		ui.overlays.beginFrame(gtx)
		cg := gtx
		cg.Constraints.Min = image.Pt(320, 0)
		ui.layoutAdjustmentsAccordion(cg, 300)
		ui.overlays.layoutOverlayPass(gtx)
		router.Frame(&ops)
	}

	clickAt := func(pt f32.Point) {
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pt},
		)
		frame()
		frame()
	}

	frame()

	// Pre-crop: selection icon is disabled; clicking it must not collapse the accordion.
	iconPt := f32.Pt(277, 21)
	clickAt(iconPt)
	if !ui.accAdjustmentsOpen || ui.adjustmentSelectionActive {
		t.Fatalf("pre-crop click on selection icon changed state unexpectedly: open=%v sel=%v",
			ui.accAdjustmentsOpen, ui.adjustmentSelectionActive)
	}

	// Post-crop: selection icon toggles selection mode without closing Adjustments.
	ui.handleSkipCrop()
	frame()

	clickAt(iconPt)
	if !ui.adjustmentSelectionActive || !ui.accAdjustmentsOpen {
		t.Fatalf("expected selection active and accordion open after first icon click, got sel=%v open=%v",
			ui.adjustmentSelectionActive, ui.accAdjustmentsOpen)
	}

	clickAt(iconPt)
	if ui.adjustmentSelectionActive || !ui.accAdjustmentsOpen {
		t.Fatalf("expected selection inactive and accordion open after second icon click, got sel=%v open=%v",
			ui.adjustmentSelectionActive, ui.accAdjustmentsOpen)
	}

	// Clicking the title closes the accordion.
	clickAt(f32.Pt(40, 21))
	if ui.accAdjustmentsOpen {
		t.Fatal("expected clicking accordion title to close Adjustments")
	}

	// Clicking the arrow re-opens the accordion.
	clickAt(f32.Pt(304, 21))
	if !ui.accAdjustmentsOpen {
		t.Fatal("expected clicking accordion arrow to reopen Adjustments")
	}
}

func TestAccordionCloseNeverPopsHeightWithMultipleOpenPanels(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "acc_close_pop.png", 200, 160)
	ui.loadFile(scan, false)
	ui.handleSkipCrop()
	ui.handleModeSwitch("disc")
	ui.applyDrawDisc(100, 80, 40)
	ui.lastWindowSz = image.Pt(1400, 900)
	ui.accAdjustmentsOpen = true
	ui.accToolsOpen = false
	ui.accShortcutsOpen = true

	var router input.Router
	var ops op.Ops
	now := time.Now()
	maxAccHForTest := func() int {
		openCount := 0
		if ui.accAdjustmentsOpen {
			openCount++
		}
		if ui.accToolsOpen {
			openCount++
		}
		if ui.accShortcutsOpen {
			openCount++
		}
		h := int(0.30 * float64(ui.lastWindowSz.Y))
		switch openCount {
		case 2:
			h = int(0.18 * float64(ui.lastWindowSz.Y))
		case 3:
			h = int(0.12 * float64(ui.lastWindowSz.Y))
		}
		return max(h, 110)
	}
	stepFrame := func() (adjH, shH int) {
		now = now.Add(16 * time.Millisecond)
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(360, 860)),
			Now:         now,
		}
		ui.overlays.beginFrame(gtx)
		cg := gtx
		cg.Constraints.Min = image.Pt(320, 0)
		cg.Constraints.Max = image.Pt(320, 860)
		maxH := maxAccHForTest()
		adjH = ui.layoutAdjustmentsAccordion(cg, maxH).Size.Y
		shH = ui.layoutShortcutsAccordion(cg, maxH).Size.Y
		ui.overlays.layoutOverlayPass(gtx)
		router.Frame(&ops)
		return adjH, shH
	}

	// Render initial settled open state (2 panels open -> maxAccH = 162px).
	prevAdjH, prevShH := stepFrame()
	if prevAdjH <= 50 || prevShH <= 50 {
		t.Fatalf("expected both panels open on first frame, got adjH=%d shH=%d", prevAdjH, prevShH)
	}

	// Close Adjustments while Shortcuts remains open (openCount drops 2 -> 1, maxAccH jumps 162 -> 270).
	ui.accAdjustmentsOpen = false
	var sawShSmoothStep bool
	for i := 0; i < 40; i++ {
		adjH, shH := stepFrame()
		if adjH > prevAdjH {
			t.Fatalf("frame %d: Adjustments popped taller on close: prev=%d cur=%d", i, prevAdjH, adjH)
		}
		if shH < prevShH {
			t.Fatalf("frame %d: Shortcuts shrank while expanding: prev=%d cur=%d", i, prevShH, shH)
		}
		if shH > prevShH && ui.accShortcuts.animating {
			sawShSmoothStep = true
		}
		prevAdjH, prevShH = adjH, shH
	}
	if ui.accAdjustments.displayH != 0 || ui.accAdjustments.animating {
		t.Fatalf("expected Adjustments settled closed, got displayH=%v animating=%v",
			ui.accAdjustments.displayH, ui.accAdjustments.animating)
	}
	if !sawShSmoothStep {
		t.Fatal("expected Shortcuts to expand smoothly across frames after Adjustments closed")
	}

	// Close Shortcuts from settled expanded state and ensure strictly monotonic shrink.
	ui.accShortcutsOpen = false
	for i := 0; i < 40; i++ {
		_, shH := stepFrame()
		if shH > prevShH {
			t.Fatalf("frame %d: Shortcuts popped taller on close: prev=%d cur=%d", i, prevShH, shH)
		}
		prevShH = shH
	}
	if ui.accShortcuts.displayH != 0 || ui.accShortcuts.animating {
		t.Fatalf("expected Shortcuts settled closed, got displayH=%v animating=%v",
			ui.accShortcuts.displayH, ui.accShortcuts.animating)
	}
}

func TestSidebarAndAccordionContentHorizontallyCentered(t *testing.T) {
	ui := newTestEditorUI(t)
	var ops op.Ops

	// 1. Slideout accordion content gets equal 16px left inset and 16px right gutter
	// (6px inner inset + 10px Occupy scrollbar), so 320px card gives 288px body width.
	var acc uiAccordion
	var bodyMaxX int
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(320, 400)),
		Now:         time.Now(),
	}
	acc.Layout(gtx, ui.th, "Shortcuts", true, 240, nil, nil, func(gtx layout.Context) layout.Dimensions {
		bodyMaxX = gtx.Constraints.Max.X
		return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 120)}
	})
	if bodyMaxX != 288 {
		t.Fatalf("accordion body max width = %d, want 288 (16px left + 16px right gutter)", bodyMaxX)
	}

	// 2. Main sidebar middle mode area gives controls the same centered 320px width
	// (360px sidebar - 20px left - 20px right) both with and without scrolling.
	ui.handleModeSwitch("normal")
	measureMiddle := func(availH int) int {
		ops.Reset()
		mg := layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(360, availH)),
			Now:         time.Now(),
		}
		var modeW int
		// Mirror layoutMiddleModeArea calling normal/line/corner panel constraints.
		if ui.modePanelH > 0 && ui.modePanelH <= availH {
			cg := mg
			cg.Constraints.Min.Y = 0
			cg.Constraints.Max.Y = availH
			dims := layout.Inset{Left: unit.Dp(20), Right: unit.Dp(20)}.Layout(cg, func(gtx layout.Context) layout.Dimensions {
				modeW = gtx.Constraints.Max.X
				return layout.Dimensions{Size: image.Pt(modeW, 80)}
			})
			ui.modePanelH = dims.Size.Y
		} else {
			layout.Inset{Right: unit.Dp(4)}.Layout(mg, func(gtx layout.Context) layout.Dimensions {
				return styledList(ui.th, &ui.sidebarList).Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
					return layout.Inset{Left: unit.Dp(20), Right: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						modeW = gtx.Constraints.Max.X
						return layout.Dimensions{Size: image.Pt(modeW, 200)}
					})
				})
			})
		}
		return modeW
	}

	scrollW := measureMiddle(120)
	if scrollW != 320 {
		t.Fatalf("scrolling middle area content width = %d, want 320", scrollW)
	}
	ui.modePanelH = 80
	noScrollW := measureMiddle(300)
	if noScrollW != 320 {
		t.Fatalf("non-scrolling middle area content width = %d, want 320", noScrollW)
	}

	// Exercise the actual EditorUI.layoutMiddleModeArea in both overflowing and fitted heights.
	ui.modePanelH = 0
	overflowGtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(360, 120)),
		Now:         time.Now(),
	}
	ui.layoutMiddleModeArea(overflowGtx)
	if ui.modePanelH <= 0 {
		t.Fatal("expected layoutMiddleModeArea to measure modePanelH")
	}
	fitGtx := overflowGtx
	fitGtx.Constraints = layout.Exact(image.Pt(360, ui.modePanelH+100))
	ui.layoutMiddleModeArea(fitGtx)
}

func TestCompositorModalLayoutCompactHeaderRowsAndSpacer(t *testing.T) {
	ui := newTestEditorUI(t)
	var ops op.Ops

	spacerGtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Constraints{Min: image.Pt(250, 0), Max: image.Pt(250, 40)},
	}
	if d := flexSpacer(spacerGtx); d.Size.X != 250 {
		t.Fatalf("flexSpacer width = %d, want 250", d.Size.X)
	}

	c := &ui.compositorState
	c.ensureInit()

	renderModal := func(orientation string, paths []string) {
		c.orientation = orientation
		c.paths = paths
		ui.compositorOpen = true
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1200, 900)),
			Now:         time.Now(),
		}
		ui.overlays.beginFrame(gtx)
		c.layout(gtx, ui)
		ui.overlays.layoutOverlayPass(gtx)
	}

	// Render empty Stitch mode, populated Stitch mode, and Overlay mode cleanly.
	renderModal("ltr", nil)
	renderModal("ltr", []string{filepath.Join("scans", "scan_01.png"), filepath.Join("scans", "scan_02.png")})
	renderModal("overlay", []string{filepath.Join("scans", "scan_01.png"), filepath.Join("scans", "scan_02.png")})

	// Measure preview pane with tight Min.X=584 (matching layoutCenteredModal card inner width):
	// rotate buttons must remain compact beside a single-line Preview label (never wrapping 1 char/line).
	ops.Reset()
	tightPaneGtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(584, 300)),
		Now:         time.Now(),
	}
	paneDims := c.layoutStitchPreviewPane(tightPaneGtx, ui)
	if paneDims.Size != image.Pt(584, 300) {
		t.Fatalf("stitch preview pane dims = %v, want 584x300", paneDims.Size)
	}
	// If rotBtn had captured tight Min.X=584, LastLayout.ViewportH would collapse to <= 160px.
	if c.viewport.LastLayout.ViewportH < 240 || c.viewport.LastLayout.ViewportW > 584 {
		t.Fatalf("expected compact rotate header leaving >=240px for viewport (<=584w), got %dx%d",
			c.viewport.LastLayout.ViewportW, c.viewport.LastLayout.ViewportH)
	}

	// Measure file list section with tight Min.X=584 to verify compact item rows.
	ops.Reset()
	c.orientation = "ltr"
	c.paths = []string{filepath.Join("scans", "scan_01.png"), filepath.Join("scans", "scan_02.png")}
	tightFilesGtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(584, 185)),
		Now:         time.Now(),
	}
	filesDims := c.layoutFilesSection(tightFilesGtx, ui)
	if filesDims.Size != image.Pt(584, 185) {
		t.Fatalf("files section dims = %v, want 584x185", filesDims.Size)
	}
}

func TestSkipCropThenResetButtonFlow(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "skip_reset.png", 200, 160)
	ui.loadFile(scan, false)
	if !ui.cornersDetected || ui.cropSkipped || ui.canRecrop {
		t.Fatalf("unexpected initial state: cornersDetected=%v cropSkipped=%v canRecrop=%v",
			ui.cornersDetected, ui.cropSkipped, ui.canRecrop)
	}

	var router input.Router
	var ops op.Ops
	frame := func() layout.Dimensions {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Constraints{Min: image.Pt(280, 0), Max: image.Pt(280, 300)},
			Now:         time.Now(),
		}
		ui.overlays.beginFrame(gtx)
		dims := ui.layoutActionButtons(gtx)
		ui.overlays.layoutOverlayPass(gtx)
		router.Frame(&ops)
		return dims
	}
	clickAt := func(pt f32.Point) {
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pt},
		)
		frame()
		frame()
	}

	preDims := frame()
	if preDims.Size.Y < 55 {
		t.Fatalf("expected Detect + Skip crop rows >= 55px tall, got %v", preDims.Size)
	}

	// Click "Skip crop" (second row centered around x=140, y=50).
	clickAt(f32.Pt(140, 50))
	if !ui.cropSkipped || !ui.canRecrop || ui.cornersDetected {
		t.Fatalf("after Skip crop click: cropSkipped=%v canRecrop=%v cornersDetected=%v, want true/true/false",
			ui.cropSkipped, ui.canRecrop, ui.cornersDetected)
	}
	if ui.errorMessage != "" {
		t.Fatalf("unexpected error after Skip crop click: %q", ui.errorMessage)
	}

	// Click "Reset" (right half of second row around x=212, y=50) and verify immediate return to pre-crop.
	clickAt(f32.Pt(212, 50))
	if ui.cropSkipped || ui.canRecrop || !ui.cornersDetected {
		t.Fatalf("after Reset click: cropSkipped=%v canRecrop=%v cornersDetected=%v, want false/false/true",
			ui.cropSkipped, ui.canRecrop, ui.cornersDetected)
	}
	if ui.errorMessage != "" || ui.confirmDialog != nil {
		t.Fatalf("unexpected error/confirm dialog after Reset click: err=%q confirm=%v", ui.errorMessage, ui.confirmDialog != nil)
	}
}

type gatedStubBackend struct {
	*stubBackend
	gate chan struct{}
}

func (g *gatedStubBackend) waitGate() {
	if g.gate != nil {
		<-g.gate
	}
}

func (g *gatedStubBackend) LoadImage(req LoadImageRequest) (*ImageInfo, error) {
	g.waitGate()
	return g.stubBackend.LoadImage(req)
}

func (g *gatedStubBackend) ResetCorners() (*ProcessResult, error) {
	g.waitGate()
	return g.stubBackend.ResetCorners()
}

func (g *gatedStubBackend) ResetDisc() (*ProcessResult, error) {
	g.waitGate()
	return g.stubBackend.ResetDisc()
}

func (g *gatedStubBackend) ClearLines() (*ProcessResult, error) {
	g.waitGate()
	return g.stubBackend.ClearLines()
}

func (g *gatedStubBackend) ResetNormal() (*ProcessResult, error) {
	g.waitGate()
	return g.stubBackend.ResetNormal()
}

func TestModeSwitchHasNoLoadingFlickerOrSidebarLayoutJump(t *testing.T) {
	scan := writeTestScanPNG(t, "modeswitch_flicker.png", 240, 180)
	gb := &gatedStubBackend{stubBackend: newStubBackend()}
	ui := NewEditorUI(gb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	flushBackend := func() {
		t.Helper()
		done := make(chan struct{})
		ui.backendJobs <- func() { close(done) }
		<-done
		ui.drainUIQueue()
	}

	// 1. Full document load sets loadingFull=true while in flight and clears it once applied.
	loadGate := make(chan struct{})
	gb.gate = loadGate
	ui.loadFile(scan, false)
	if !ui.loadingFull || !ui.loading || !ui.isBusy() {
		t.Fatalf("expected loadingFull=true while loadFile is in flight: loadingFull=%v loading=%v busy=%v",
			ui.loadingFull, ui.loading, ui.isBusy())
	}
	close(loadGate)
	flushBackend()
	flushBackend()
	if ui.loadingFull || ui.loading || ui.isBusy() || !ui.imageLoaded || !ui.cornersDetected {
		t.Fatalf("expected loadFile to clear loadingFull and populate corners: loadingFull=%v loading=%v busy=%v loaded=%v corners=%v",
			ui.loadingFull, ui.loading, ui.isBusy(), ui.imageLoaded, ui.cornersDetected)
	}

	// Render one full root frame so FitWidth is initialized and measure Corner panel height.
	var ops op.Ops
	renderRoot := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1280, 900)),
			Now:         time.Now(),
		}
		ui.layoutRoot(gtx)
	}
	renderMiddleAt := func(h int) int {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(360, h)),
			Now:         time.Now(),
		}
		ui.overlays.beginFrame(gtx)
		ui.layoutMiddleModeArea(gtx)
		ui.overlays.layoutOverlayPass(gtx)
		return ui.modePanelH
	}

	renderRoot()
	savedFitW := ui.mainViewport.FitWidth
	if savedFitW <= 0 {
		t.Fatalf("expected FitWidth > 0 after initial render, got %v", savedFitW)
	}
	cornerMiddleH := renderMiddleAt(220)
	if cornerMiddleH <= 220 {
		t.Fatalf("expected corner mode panel height > 220 at 360px width, got %d", cornerMiddleH)
	}

	// 2. Switching across all modes asynchronously never flashes loadingFull, loading, isBusy, or zero FitWidth,
	// updates sidebar modePanelH on the very first frame, and restores cached corners immediately on return.
	for _, nextMode := range []string{"disc", "line", "normal", "corner"} {
		gate := make(chan struct{})
		gb.gate = gate
		ui.handleModeSwitch(nextMode)

		if ui.loadingFull || ui.loading || ui.isBusy() {
			close(gate)
			flushBackend()
			t.Fatalf("switch to %s unexpectedly set busy/loading overlay: loadingFull=%v loading=%v busy=%v",
				nextMode, ui.loadingFull, ui.loading, ui.isBusy())
		}
		if ui.mainViewport.FitWidth <= 0 {
			close(gate)
			flushBackend()
			t.Fatalf("switch to %s zeroed FitWidth synchronously", nextMode)
		}
		if nextMode == "corner" && (!ui.cornersDetected || len(ui.detectedCornerPts) == 0) {
			close(gate)
			flushBackend()
			t.Fatalf("switch back to corner did not synchronously restore cached corner dots")
		}

		// Sidebar middle area must reflect the new mode's height on the very first frame (no 1-frame jump).
		immediateH := renderMiddleAt(220)
		if nextMode == "disc" && (immediateH <= 0 || immediateH > 220 || immediateH == cornerMiddleH) {
			close(gate)
			flushBackend()
			t.Fatalf("switch to disc kept stale sidebar height: got %d (corner was %d)", immediateH, cornerMiddleH)
		}
		if nextMode == "corner" && immediateH != cornerMiddleH {
			close(gate)
			flushBackend()
			t.Fatalf("switch back to corner had wrong first-frame height %d, want %d", immediateH, cornerMiddleH)
		}

		renderRoot()
		close(gate)
		flushBackend()
	}
}

func TestCompositorAcceptsDroppedImageFiles(t *testing.T) {
	ui := newTestEditorUI(t)
	scan1 := writeTestScanPNG(t, "drop1.png", 120, 90)
	scan2 := writeTestScanPNG(t, "drop2.jpg", 120, 90)
	scan3 := writeTestScanPNG(t, "drop3.png", 120, 90)

	ui.compositorState.open(ui)
	ui.handleDroppedFiles([]string{scan1, "notes.txt", scan2})

	got := ui.compositorState.paths
	if len(got) != 2 || got[0] != scan1 || got[1] != scan2 {
		t.Fatalf("compositor paths = %v, want [%q %q]", got, scan1, scan2)
	}
	if ui.compositorState.statusMsg != "2 image(s) queued" {
		t.Fatalf("compositor statusMsg = %q, want %q", ui.compositorState.statusMsg, "2 image(s) queued")
	}
	if ui.imageLoaded {
		t.Fatal("dropping files into open compositor unexpectedly loaded main editor image")
	}

	// Drops while compositor is busy must be ignored.
	ui.compositorState.busy = true
	ui.handleDroppedFiles([]string{scan3})
	if len(ui.compositorState.paths) != 2 {
		t.Fatalf("expected busy compositor to ignore drop, got %d paths", len(ui.compositorState.paths))
	}
	ui.compositorState.busy = false

	// Closing compositor resumes routing drops to the main editor.
	ui.compositorOpen = false
	ui.handleDroppedFiles([]string{scan1})
	if !ui.imageLoaded {
		t.Fatal("expected dropping file with compositor closed to load main editor image")
	}
}

func TestCompositorOverlayReducedPreviewFillsStage(t *testing.T) {
	ui := newTestEditorUI(t)
	sb := ui.app.(*stubBackend)
	reducedDims := image.Pt(102, 140)
	reducedImg := image.NewNRGBA(image.Rectangle{Max: reducedDims})
	url := sb.registerCompositorPreview(reducedImg)

	c := &ui.compositorState
	c.ensureInit()
	c.orientation = "overlay"
	c.alignedLayers = 2
	c.paths = []string{"scan1.png", "scan2.png"}
	c.previewURL = url
	c.previewDims = image.Pt(510, 700)

	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(760, 620)),
		Now:         time.Now(),
	}
	ui.overlays.beginFrame(gtx)
	c.layoutOverlayPreviewPane(gtx, ui)
	ui.overlays.layoutOverlayPass(gtx)

	if c.viewport.activeEntry == nil {
		t.Fatal("expected compositor viewport activeEntry after layoutOverlayPreviewPane")
	}
	if c.viewport.activeEntry.dims != reducedDims {
		t.Fatalf("compositor viewport activeEntry.dims = %v, want %v", c.viewport.activeEntry.dims, reducedDims)
	}
	wantRect := image.Rectangle{Max: reducedDims}
	if c.viewport.activeEntry.rect != wantRect {
		t.Fatalf("compositor viewport activeEntry.rect = %v, want %v", c.viewport.activeEntry.rect, wantRect)
	}
}

func TestCompositorReorderAndRemovePointerClicks(t *testing.T) {
	runMode := func(orientation string) {
		ui := newTestEditorUI(t)
		sb := ui.app.(*stubBackend)
		previewURL := sb.registerCompositorPreview(image.NewNRGBA(image.Rect(0, 0, 120, 90)))
		scanA := filepath.Join("scans", "aeternam moongod 2026-11-19-0001.tif")
		scanB := filepath.Join("scans", "aeternam moongod 2026-11-19-0002.tif")
		scanC := filepath.Join("scans", "aeternam moongod 2026-11-19-0003.tif")
		c := &ui.compositorState
		c.open(ui)
		c.orientation = orientation
		c.paths = []string{scanA, scanB, scanC}
		c.previewURL = previewURL
		c.previewDims = image.Pt(120, 90)
		if orientation == "overlay" {
			c.alignedLayers = 3
			c.activeLayer = 2
		}

		var router input.Router
		var ops op.Ops
		frame := func() {
			ops.Reset()
			gtx := layout.Context{
				Ops:         &ops,
				Source:      router.Source(),
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
				Constraints: layout.Exact(image.Pt(1280, 900)),
				Now:         time.Now(),
			}
			ui.layoutRoot(gtx)
			router.Frame(&ops)
		}

		findButtons := func(label string) []image.Rectangle {
			nodes := router.AppendSemantics(nil)
			seen := make(map[image.Rectangle]bool)
			var rects []image.Rectangle
			var walk func([]input.SemanticNode)
			walk = func(ns []input.SemanticNode) {
				for _, n := range ns {
					if n.Desc.Gestures == input.ClickGesture && !n.Desc.Bounds.Empty() && !seen[n.Desc.Bounds] {
						matched := n.Desc.Label == label
						if !matched {
							for _, child := range n.Children {
								if child.Desc.Label == label {
									matched = true
									break
								}
							}
						}
						if matched {
							seen[n.Desc.Bounds] = true
							rects = append(rects, n.Desc.Bounds)
						}
					}
					if len(n.Children) > 0 {
						walk(n.Children)
					}
				}
			}
			walk(nodes)
			sort.Slice(rects, func(i, j int) bool {
				return rects[i].Min.Y < rects[j].Min.Y
			})
			return rects
		}

		clickRect := func(r image.Rectangle) {
			pt := f32.Pt(float32(r.Min.X+r.Dx()/2), float32(r.Min.Y+r.Dy()/2))
			router.Queue(
				pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt},
				pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
				pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pt},
			)
			frame()
			frame()
		}

		frame()

		downRects := findButtons("▼")
		if len(downRects) != 2 {
			t.Fatalf("%s: expected 2 enabled ▼ semantic rects for 3 rows, got %v", orientation, downRects)
		}
		upRects := findButtons("▲")
		if len(upRects) != 2 {
			t.Fatalf("%s: expected 2 enabled ▲ semantic rects for 3 rows, got %v", orientation, upRects)
		}
		delRects := findButtons("✕")
		if len(delRects) != 3 {
			t.Fatalf("%s: expected 3 ✕ semantic rects, got %v", orientation, delRects)
		}

		// Clicking disabled ▲ on row 0 (just left of row 0 ▼) and disabled ▼ on last row (between last ▲ and last ✕) must do nothing.
		row0DisabledUp := downRects[0].Sub(image.Pt(downRects[0].Dx()+3, 0))
		clickRect(row0DisabledUp)
		if c.paths[0] != scanA || c.paths[1] != scanB || c.paths[2] != scanC || c.previewURL == "" {
			t.Fatalf("%s: clicking disabled row 0 ▲ altered state: paths=%v preview=%q", orientation, c.paths, c.previewURL)
		}
		lastRowDisabledDown := image.Rect(upRects[1].Max.X+3, delRects[2].Min.Y, delRects[2].Min.X-3, delRects[2].Max.Y)
		clickRect(lastRowDisabledDown)
		if c.paths[0] != scanA || c.paths[1] != scanB || c.paths[2] != scanC || c.previewURL == "" {
			t.Fatalf("%s: clicking disabled last-row ▼ altered state: paths=%v preview=%q", orientation, c.paths, c.previewURL)
		}

		// Click Row 0 ▼ -> swaps scanA/scanB and invalidates stale preview/alignment.
		clickRect(downRects[0])
		if len(c.paths) != 3 || c.paths[0] != scanB || c.paths[1] != scanA || c.paths[2] != scanC {
			t.Fatalf("%s: after clicking row 0 ▼ (%v), paths = %v, want [%q %q %q]", orientation, downRects[0], c.paths, scanB, scanA, scanC)
		}
		if c.previewURL != "" || c.alignedLayers != 0 {
			t.Fatalf("%s: expected reorder to clear stale preview/alignment, got preview=%q alignedLayers=%d", orientation, c.previewURL, c.alignedLayers)
		}
		wantMsg := `Order updated — click "Stitch images" to update`
		if orientation == "overlay" {
			wantMsg = `Order updated — click "Align scans" to update`
		}
		if c.statusMsg != wantMsg {
			t.Fatalf("%s: reorder statusMsg = %q, want %q", orientation, c.statusMsg, wantMsg)
		}

		// Click Row 1 ▲ -> swaps back.
		upRects = findButtons("▲")
		if len(upRects) != 2 {
			t.Fatalf("%s: expected 2 enabled ▲ semantic rects after reorder, got %v", orientation, upRects)
		}
		clickRect(upRects[0])
		if len(c.paths) != 3 || c.paths[0] != scanA || c.paths[1] != scanB || c.paths[2] != scanC {
			t.Fatalf("%s: after clicking row 1 ▲ (%v), paths = %v, want [%q %q %q]", orientation, upRects[0], c.paths, scanA, scanB, scanC)
		}

		// Re-populate stale preview and remove last row (✕) -> clears preview/alignment and clamps activeLayer.
		c.previewURL = previewURL
		if orientation == "overlay" {
			c.alignedLayers = 3
			c.activeLayer = 2
		}
		frame()
		delRects = findButtons("✕")
		if len(delRects) != 3 {
			t.Fatalf("%s: expected 3 ✕ semantic rects before remove, got %v", orientation, delRects)
		}
		clickRect(delRects[2])
		if len(c.paths) != 2 || c.paths[0] != scanA || c.paths[1] != scanB {
			t.Fatalf("%s: after clicking row 2 ✕, paths = %v, want [%q %q]", orientation, c.paths, scanA, scanB)
		}
		if c.previewURL != "" || c.alignedLayers != 0 {
			t.Fatalf("%s: expected remove to clear preview/alignment, got preview=%q alignedLayers=%d", orientation, c.previewURL, c.alignedLayers)
		}
		if orientation == "overlay" && c.activeLayer != 1 {
			t.Fatalf("overlay: expected activeLayer clamped to 1 after removing row 2, got %d", c.activeLayer)
		}
		if c.statusMsg != "2 image(s) queued" {
			t.Fatalf("%s: remove statusMsg = %q, want %q", orientation, c.statusMsg, "2 image(s) queued")
		}
	}

	runMode("ltr")
	runMode("overlay")
}

func TestCompositorMiddleTruncatePreservesDistinguishingSuffix(t *testing.T) {
	ui := newTestEditorUI(t)
	var ops op.Ops
	gtx := layout.Context{
		Ops:    &ops,
		Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Now:    time.Now(),
	}

	paths := []string{
		filepath.Join("scans", "aeternam moongod 2026-11-19-0001.tif"),
		filepath.Join("scans", "aeternam moongod 2026-11-19-0002.tif"),
	}
	const maxWidth = 170
	out1 := middleTruncateLabel(gtx, ui.th, unit.Sp(12), maxWidth, "Ref. ", compositorDisplayName(paths, 0))
	out2 := middleTruncateLabel(gtx, ui.th, unit.Sp(12), maxWidth, "2. ", compositorDisplayName(paths, 1))

	if out1 == out2 {
		t.Fatalf("expected middle-truncated labels to differ, both were %q", out1)
	}
	if !strings.Contains(out1, "0001.tif") {
		t.Fatalf("expected first label %q to preserve suffix 0001.tif", out1)
	}
	if !strings.Contains(out2, "0002.tif") {
		t.Fatalf("expected second label %q to preserve suffix 0002.tif", out2)
	}
	if w1 := measureLabelWidth(gtx, ui.th, unit.Sp(12), out1); w1 > maxWidth {
		t.Fatalf("first label %q width %d exceeds budget %d", out1, w1, maxWidth)
	}
	if w2 := measureLabelWidth(gtx, ui.th, unit.Sp(12), out2); w2 > maxWidth {
		t.Fatalf("second label %q width %d exceeds budget %d", out2, w2, maxWidth)
	}

	// Duplicate basenames from different directories include their parent folder name.
	dupPaths := []string{
		filepath.Join("rollA", "scan_01.tif"),
		filepath.Join("rollB", "scan_01.tif"),
	}
	if got := compositorDisplayName(dupPaths, 0); got != "rollA/scan_01.tif" {
		t.Fatalf("compositorDisplayName(dup, 0) = %q, want %q", got, "rollA/scan_01.tif")
	}
	if got := compositorDisplayName(dupPaths, 1); got != "rollB/scan_01.tif" {
		t.Fatalf("compositorDisplayName(dup, 1) = %q, want %q", got, "rollB/scan_01.tif")
	}
}

func TestCompositorFileListNoUnusedRightScrollbarGutter(t *testing.T) {
	ui := newTestEditorUI(t)
	c := &ui.compositorState
	c.open(ui)
	c.orientation = "ltr"

	var router input.Router
	var ops op.Ops
	const boxW, boxH = 584, 185
	frame := func() {
		for len(c.upBtns) < len(c.paths) {
			c.upBtns = append(c.upBtns, widget.Clickable{})
			c.downBtns = append(c.downBtns, widget.Clickable{})
			c.delBtns = append(c.delBtns, widget.Clickable{})
		}
		for len(c.rotBtns) < len(c.paths) {
			c.rotBtns = append(c.rotBtns, widget.Clickable{})
		}
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(boxW, boxH)),
			Now:         time.Now(),
		}
		ui.overlays.beginFrame(gtx)
		c.layoutFilesSection(gtx, ui)
		ui.overlays.layoutOverlayPass(gtx)
		router.Frame(&ops)
	}
	firstDeleteRight := func() int {
		nodes := router.AppendSemantics(nil)
		var delRight int
		var walk func([]input.SemanticNode)
		walk = func(ns []input.SemanticNode) {
			for _, n := range ns {
				if n.Desc.Gestures == input.ClickGesture && !n.Desc.Bounds.Empty() {
					for _, child := range n.Children {
						if child.Desc.Label == "✕" {
							if n.Desc.Bounds.Max.X > delRight {
								delRight = n.Desc.Bounds.Max.X
							}
							break
						}
					}
				}
				if len(n.Children) > 0 {
					walk(n.Children)
				}
			}
		}
		walk(nodes)
		return delRight
	}

	// Non-scrollable (2 items): no 10px scrollbar gutter should be reserved on the right.
	c.paths = []string{"scan_01.png", "scan_02.png"}
	frame()
	frame()
	nonScrollDelRight := firstDeleteRight()
	if gap := boxW - nonScrollDelRight; gap > 10 {
		t.Fatalf("non-scrollable right gap = %dpx (delRight=%d, boxW=%d), want <= 10px (no unused scrollbar gutter)", gap, nonScrollDelRight, boxW)
	}

	// Scrollable (10 items): Occupy reserves scrollbar width so ✕ shifts left cleanly.
	c.paths = make([]string, 10)
	for i := range c.paths {
		c.paths[i] = fmt.Sprintf("scan_%02d.png", i+1)
	}
	frame()
	frame()
	scrollDelRight := firstDeleteRight()
	if scrollDelRight >= nonScrollDelRight-4 {
		t.Fatalf("scrollable delRight=%d did not reserve scrollbar room relative to non-scrollable delRight=%d", scrollDelRight, nonScrollDelRight)
	}
}

func TestCompositorPerImageRotationPointerFlow(t *testing.T) {
	ui := newTestEditorUI(t)
	sb := ui.app.(*stubBackend)
	previewURL := sb.registerPreview(image.NewNRGBA(image.Rect(0, 0, 120, 90)))
	scanA := filepath.Join("scans", "scan_a.png")
	scanB := filepath.Join("scans", "scan_b.png")

	c := &ui.compositorState
	c.open(ui)
	c.orientation = "ltr"
	c.paths = []string{scanA, scanB}
	c.previewURL = previewURL
	c.previewDims = image.Pt(120, 90)

	var router input.Router
	var ops op.Ops
	frame := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1280, 900)),
			Now:         time.Now(),
		}
		ui.layoutRoot(gtx)
		router.Frame(&ops)
	}

	findButtons := func(label string) []image.Rectangle {
		nodes := router.AppendSemantics(nil)
		seen := make(map[image.Rectangle]bool)
		var rects []image.Rectangle
		var walk func([]input.SemanticNode)
		walk = func(ns []input.SemanticNode) {
			for _, n := range ns {
				if n.Desc.Gestures == input.ClickGesture && !n.Desc.Bounds.Empty() && !seen[n.Desc.Bounds] {
					matched := n.Desc.Label == label
					if !matched {
						for _, child := range n.Children {
							if child.Desc.Label == label {
								matched = true
								break
							}
						}
					}
					if matched {
						seen[n.Desc.Bounds] = true
						rects = append(rects, n.Desc.Bounds)
					}
				}
				if len(n.Children) > 0 {
					walk(n.Children)
				}
			}
		}
		walk(nodes)
		sort.Slice(rects, func(i, j int) bool {
			return rects[i].Min.Y < rects[j].Min.Y
		})
		return rects
	}

	clickRect := func(r image.Rectangle) {
		pt := f32.Pt(float32(r.Min.X+r.Dx()/2), float32(r.Min.Y+r.Dy()/2))
		router.Queue(
			pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt},
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pt},
		)
		frame()
		frame()
	}

	frame()

	// Click Row 1 ↻ -> 90°, clears stale preview, prompts to re-stitch.
	rotRects := findButtons("↻")
	if len(rotRects) != 2 {
		t.Fatalf("expected 2 ↻ buttons, got %v", rotRects)
	}
	clickRect(rotRects[1])
	if len(c.rotations) != 2 || c.rotations[0] != 0 || c.rotations[1] != 1 {
		t.Fatalf("rotations after first click = %v, want [0 1]", c.rotations)
	}
	if c.previewURL != "" {
		t.Fatalf("expected rotation click to clear stale preview, got %q", c.previewURL)
	}
	wantStatus := `Rotation updated — click "Stitch images" to update`
	if c.statusMsg != wantStatus {
		t.Fatalf("statusMsg = %q, want %q", c.statusMsg, wantStatus)
	}

	// Click "↻ 90°" -> 180° (restrict to file list rows y < 330 so preview "↻ 90°" is excluded).
	rot90All := findButtons("↻ 90°")
	var rot90 []image.Rectangle
	for _, r := range rot90All {
		if r.Max.Y < 330 {
			rot90 = append(rot90, r)
		}
	}
	if len(rot90) != 1 {
		t.Fatalf("expected 1 row '↻ 90°' button, got %v (all=%v)", rot90, rot90All)
	}
	clickRect(rot90[0])
	if c.rotations[0] != 0 || c.rotations[1] != 2 {
		t.Fatalf("rotations after second click = %v, want [0 2]", c.rotations)
	}
	if len(findButtons("↻ 180°")) != 1 {
		t.Fatal("expected '↻ 180°' button after second click")
	}

	// Move Row 1 up (▲) -> rotations swap alongside paths.
	upRects := findButtons("▲")
	if len(upRects) != 1 {
		t.Fatalf("expected 1 enabled ▲ button for 2 rows, got %v", upRects)
	}
	clickRect(upRects[0])
	if c.paths[0] != scanB || c.paths[1] != scanA || c.rotations[0] != 2 || c.rotations[1] != 0 {
		t.Fatalf("after reorder: paths=%v rots=%v, want [%q %q] [2 0]", c.paths, c.rotations, scanB, scanA)
	}

	// Click "Stitch images" -> sends updated order and RotationSteps [2, 0].
	stitchRects := findButtons("Stitch images")
	if len(stitchRects) != 1 {
		t.Fatalf("expected 1 Stitch images button, got %v", stitchRects)
	}
	clickRect(stitchRects[0])
	if len(sb.lastStitchReq.ImagePaths) != 2 || sb.lastStitchReq.ImagePaths[0] != scanB || sb.lastStitchReq.ImagePaths[1] != scanA {
		t.Fatalf("lastStitchReq.ImagePaths = %v, want [%q %q]", sb.lastStitchReq.ImagePaths, scanB, scanA)
	}
	if len(sb.lastStitchReq.RotationSteps) != 2 || sb.lastStitchReq.RotationSteps[0] != 2 || sb.lastStitchReq.RotationSteps[1] != 0 {
		t.Fatalf("lastStitchReq.RotationSteps = %v, want [2 0]", sb.lastStitchReq.RotationSteps)
	}

	// Cycle Row 0 from 180° -> 270° -> 0°.
	clickRect(findButtons("↻ 180°")[0])
	if c.rotations[0] != 3 || len(findButtons("↻ 270°")) != 1 {
		t.Fatalf("expected rotation 3 ('↻ 270°'), got rots=%v", c.rotations)
	}
	clickRect(findButtons("↻ 270°")[0])
	if c.rotations[0] != 0 || len(findButtons("↻")) != 2 {
		t.Fatalf("expected rotation wrapped back to 0 ('↻'), got rots=%v", c.rotations)
	}

	// Delete Row 0 -> both paths and rotations shrink in sync.
	clickRect(findButtons("✕")[0])
	if len(c.paths) != 1 || c.paths[0] != scanA || len(c.rotations) != 1 || c.rotations[0] != 0 {
		t.Fatalf("after remove row 0: paths=%v rots=%v", c.paths, c.rotations)
	}
}

func TestCompositorRotatedPreviewResolvesFromCache(t *testing.T) {
	ui := newTestEditorUI(t)
	sb := ui.app.(*stubBackend)
	orig := image.NewNRGBA(image.Rect(0, 0, 200, 120))
	orig.SetNRGBA(10, 5, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
	url := sb.registerCompositorPreview(orig)

	c := &ui.compositorState
	c.ensureInit()
	c.orientation = "ltr"
	c.previewURL = url
	c.previewDims = image.Pt(200, 120)

	// Step 1 (90° CW): rotated 120x200 image cached and reused across calls.
	c.rotationSteps = 1
	rot1a, ok := c.resolveCompositorImage(ui, c.effectivePreviewKey())
	if !ok || rot1a == nil || rot1a.Bounds().Size() != image.Pt(120, 200) {
		t.Fatalf("step 1 resolve failed: ok=%v img=%v", ok, rot1a)
	}
	rot1b, ok := c.resolveCompositorImage(ui, c.effectivePreviewKey())
	if !ok || rot1b != rot1a {
		t.Fatalf("expected second resolve at step 1 to hit rotatedCacheImg pointer: got %p != %p", rot1b, rot1a)
	}

	// Step 3 (270° CW): rebuilds cache for 270°, then reuses pointer.
	c.rotationSteps = 3
	rot3a, ok := c.resolveCompositorImage(ui, c.effectivePreviewKey())
	if !ok || rot3a == nil || rot3a.Bounds().Size() != image.Pt(120, 200) || rot3a == rot1a {
		t.Fatalf("step 3 resolve unexpected: ok=%v bounds=%v samePtr=%v", ok, rot3a.Bounds().Size(), rot3a == rot1a)
	}
	rot3b, ok := c.resolveCompositorImage(ui, c.effectivePreviewKey())
	if !ok || rot3b != rot3a {
		t.Fatal("expected second resolve at step 3 to hit cache")
	}

	// Step 2 (180°): rebuilds cache for 200x120, then reuses pointer.
	c.rotationSteps = 2
	rot2a, ok := c.resolveCompositorImage(ui, c.effectivePreviewKey())
	if !ok || rot2a == nil || rot2a.Bounds().Size() != image.Pt(200, 120) {
		t.Fatalf("step 2 resolve unexpected: ok=%v img=%v", ok, rot2a)
	}
	rot2b, ok := c.resolveCompositorImage(ui, c.effectivePreviewKey())
	if !ok || rot2b != rot2a {
		t.Fatal("expected second resolve at step 2 to hit cache")
	}

	// Step 0: returns original pointer and clears rotated cache.
	c.rotationSteps = 0
	got0, ok := c.resolveCompositorImage(ui, c.effectivePreviewKey())
	if !ok || got0 != orig || c.rotatedCacheImg != nil || c.rotatedCacheKey != "" {
		t.Fatalf("step 0 should return orig and clear cache: ok=%v same=%v cacheImg=%v cacheKey=%q", ok, got0 == orig, c.rotatedCacheImg != nil, c.rotatedCacheKey)
	}

	// Re-populate cache then clearResult() must release it.
	c.rotationSteps = 1
	_, _ = c.resolveCompositorImage(ui, c.effectivePreviewKey())
	c.clearResult()
	if c.rotatedCacheImg != nil || c.rotatedCacheKey != "" {
		t.Fatalf("clearResult left rotated cache behind: key=%q img=%v", c.rotatedCacheKey, c.rotatedCacheImg != nil)
	}
}



// Before any crop every mode shows the same full scan, so switching modes
// keeps the user's zoom and scroll; leaving a post-crop state resets them
// because the full scan replaces the cropped result.
func TestModeSwitchKeepsZoomUntilPostCrop(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "modeswitch_zoom.png", 240, 180)
	ui.loadFile(scan, false)

	var ops op.Ops
	render := func() {
		ops.Reset()
		ui.layoutRoot(layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1280, 900)),
			Now:         time.Now(),
		})
	}
	render()
	ui.mainViewport.SetZoomKeepCenter(3)
	render()
	zoom, sx, sy := ui.mainViewport.Zoom, ui.mainViewport.ScrollX, ui.mainViewport.ScrollY
	if zoom != 3 || sx <= 0 || sy <= 0 {
		t.Fatalf("setup: zoom=%v scroll=(%v,%v), want zoom 3 with non-zero scroll", zoom, sx, sy)
	}

	for _, mode := range []string{"disc", "line", "normal", "corner"} {
		ui.handleModeSwitch(mode)
		render()
		if v := ui.mainViewport; v.Zoom != zoom || v.ScrollX != sx || v.ScrollY != sy {
			t.Fatalf("pre-crop switch to %s reset the view: zoom=%v scroll=(%v,%v), want %v (%v,%v)", mode, v.Zoom, v.ScrollX, v.ScrollY, zoom, sx, sy)
		}
	}

	ui.handleModeSwitch("normal")
	ui.handleSkipCrop()
	render()
	ui.mainViewport.SetZoomKeepCenter(3)
	render()
	ui.handleModeSwitch("disc")
	render()
	if v := ui.mainViewport; v.Zoom != 1 || v.ScrollX != 0 || v.ScrollY != 0 {
		t.Fatalf("post-crop switch kept the view: zoom=%v scroll=(%v,%v), want fit", v.Zoom, v.ScrollX, v.ScrollY)
	}
}

func TestFailedLoadPasteAndCompositorPreserveCropState(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "keep_state.png", 240, 180)
	ui.loadFile(scan, false)
	ui.handleModeSwitch("disc")
	ui.applyDrawDisc(120, 90, 50)
	ui.unsavedChanges = false
	wantPreview := ui.preview
	wantDims := ui.realImageDims

	// 1. Failed file load keeps DiscActive / CanRecrop / Preview intact.
	ui.loadFile(filepath.Join(t.TempDir(), "missing.png"), false)
	if ui.errorMessage == "" {
		t.Fatal("expected error message after failed LoadFile")
	}
	ui.errorMessage = ""
	if !ui.discActive || !ui.canRecrop || !ui.canSave() || ui.preview != wantPreview || ui.realImageDims != wantDims {
		t.Fatalf("failed loadFile wiped UI state: disc=%v recrop=%v save=%v preview=%q dims=%v",
			ui.discActive, ui.canRecrop, ui.canSave(), ui.preview, ui.realImageDims)
	}

	// 2. Failed clipboard paste keeps DiscActive / CanRecrop / Preview intact.
	ui.handlePasteImage()
	if ui.errorMessage == "" {
		t.Fatal("expected error message after failed paste")
	}
	ui.errorMessage = ""
	if !ui.discActive || !ui.canRecrop || !ui.canSave() || ui.preview != wantPreview || ui.realImageDims != wantDims {
		t.Fatalf("failed handlePasteImage wiped UI state: disc=%v recrop=%v save=%v preview=%q dims=%v",
			ui.discActive, ui.canRecrop, ui.canSave(), ui.preview, ui.realImageDims)
	}

	// 3. Failed compositor load keeps compositor open and main editor crop state intact.
	ui.compositorState.open(ui)
	ui.compositorState.previewURL = wantPreview
	ui.compositorState.handleLoadOutput(ui)
	if ui.errorMessage == "" || !ui.compositorOpen {
		t.Fatalf("expected error and compositor to remain open: err=%q open=%v", ui.errorMessage, ui.compositorOpen)
	}
	ui.errorMessage = ""
	ui.compositorOpen = false
	if !ui.discActive || !ui.canRecrop || !ui.canSave() || ui.preview != wantPreview || ui.realImageDims != wantDims {
		t.Fatalf("failed handleLoadOutput wiped UI state: disc=%v recrop=%v save=%v preview=%q dims=%v",
			ui.discActive, ui.canRecrop, ui.canSave(), ui.preview, ui.realImageDims)
	}
}

type resettableGatedStub struct {
	*gatedStubBackend
	fullImg *image.NRGBA
}

func (r *resettableGatedStub) ResetDisc() (*ProcessResult, error) {
	r.waitGate()
	if r.fullImg != nil {
		r.current = r.fullImg
	}
	return r.stubBackend.ResetDisc()
}

func TestRapidDoubleModeSwitchFromPostCropResetsViewportAndDefersCorners(t *testing.T) {
	scan := writeTestScanPNG(t, "double_switch.png", 240, 180)
	gb := &resettableGatedStub{gatedStubBackend: &gatedStubBackend{stubBackend: newStubBackend()}}
	ui := NewEditorUI(gb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	flushBackend := func() {
		t.Helper()
		done := make(chan struct{})
		ui.backendJobs <- func() { close(done) }
		<-done
		ui.drainUIQueue()
	}

	ui.loadFile(scan, false)
	flushBackend()
	flushBackend()
	gb.fullImg = gb.current
	ui.handleModeSwitch("disc")
	flushBackend()
	ui.applyDrawDisc(120, 90, 50)
	flushBackend()

	var ops op.Ops
	render := func() {
		ops.Reset()
		ui.layoutRoot(layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1280, 900)),
			Now:         time.Now(),
		})
	}
	render()
	ui.mainViewport.SetZoomKeepCenter(3)
	render()

	// Block backend reset while rapidly switching Disc -> Normal -> Corner.
	gate := make(chan struct{})
	gb.gate = gate
	ui.handleModeSwitch("normal")
	ui.handleModeSwitch("corner")

	// While ResetNormal/ResetCorners is still pending, corner dots must NOT be painted over the cropped disc.
	if ui.cornersDetected || len(ui.detectedCornerPts) != 0 {
		close(gate)
		flushBackend()
		t.Fatalf("double switch synchronously painted full-scan corner dots over cropped image: detected=%v pts=%d",
			ui.cornersDetected, len(ui.detectedCornerPts))
	}
	if !ui.pendingPostCropReset {
		close(gate)
		flushBackend()
		t.Fatal("expected pendingPostCropReset=true during rapid double switch")
	}

	close(gate)
	flushBackend()
	render()
	if ui.pendingPostCropReset {
		t.Fatal("expected pendingPostCropReset cleared after backend switch completed")
	}
	if v := ui.mainViewport; v.Zoom != 1 || v.ScrollX != 0 || v.ScrollY != 0 {
		t.Fatalf("double switch from post-crop kept zoom/scroll: zoom=%v scroll=(%v,%v), want fit",
			v.Zoom, v.ScrollX, v.ScrollY)
	}
	if ui.realImageDims != image.Pt(240, 180) || !ui.cornersDetected {
		t.Fatalf("expected full scan dims (240,180) and corners detected after switch, got dims=%v corners=%v",
			ui.realImageDims, ui.cornersDetected)
	}
}

type recropStubBackend struct {
	*stubBackend
	recropInfo *ImageInfo
}

func (r *recropStubBackend) RecropImage() (*ImageInfo, error) {
	return r.recropInfo, nil
}

func TestExecuteRecropPreservesMetadataUpdatesCornerParamsAndResetsCache(t *testing.T) {
	sb := newStubBackend()
	rb := &recropStubBackend{stubBackend: sb}
	ui := NewEditorUI(rb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "recrop_ui.png", 240, 180)
	ui.LoadFile(scan)
	ui.SwitchMode("normal")
	ui.ApplyNormalCrop(10, 10, 110, 90)
	croppedImg := image.NewNRGBA(image.Rect(0, 0, 100, 80))
	sb.current = croppedImg
	rb.recropInfo = &ImageInfo{
		Width:                 100,
		Height:                80,
		Preview:               sb.registerPreview(croppedImg),
		Format:                "TIFF",
		DPIX:                  600,
		DPIY:                  600,
		SuggestedCornerParams: SuggestedCornerParams{MinDistance: 28, MaxCorners: 350},
	}

	ui.settings.AutoCornerParams = true
	ui.minDistance = 999
	ui.maxCorners = 123
	ui.mainViewport.PresentedSource = "stale-key"
	ui.mainViewport.activeEntry = &viewportRasterEntry{}

	ui.executeRecrop()

	if ui.imageMeta.Format != "TIFF" || ui.imageMeta.DPIX != 600 || ui.imageMeta.DPIY != 600 {
		t.Fatalf("executeRecrop lost imageMeta: %+v", ui.imageMeta)
	}
	if ui.minDistance != 28 || ui.maxCorners != 350 {
		t.Fatalf("executeRecrop did not apply SuggestedCornerParams: minDist=%d maxCorners=%d", ui.minDistance, ui.maxCorners)
	}
	if ui.mainViewport.PresentedSource != "" || ui.mainViewport.activeEntry != nil {
		t.Fatalf("executeRecrop did not reset mainViewport cache: presented=%q activeEntry=%v", ui.mainViewport.PresentedSource, ui.mainViewport.activeEntry != nil)
	}
}

type lockstepStubBackend struct {
	*stubBackend
	detectCalls     int
	drawDiscCalls   int
	processLineErr  error
	processLineHits int
	undoRes         *ProcessResult
	redoRes         *ProcessResult
}

func (l *lockstepStubBackend) DetectCorners(req CornerDetectRequest) (*ProcessResult, error) {
	l.detectCalls++
	return l.stubBackend.DetectCorners(req)
}

func (l *lockstepStubBackend) DrawDisc(req DiscDrawRequest) (*ProcessResult, error) {
	l.drawDiscCalls++
	return l.stubBackend.DrawDisc(req)
}

func (l *lockstepStubBackend) ProcessLines() (*ProcessResult, error) {
	l.processLineHits++
	if l.processLineErr != nil {
		return nil, l.processLineErr
	}
	return l.stubBackend.ProcessLines()
}

func (l *lockstepStubBackend) Undo() (*ProcessResult, error) {
	if l.undoRes != nil {
		return l.undoRes, nil
	}
	return l.stubBackend.Undo()
}

func (l *lockstepStubBackend) Redo() (*ProcessResult, error) {
	if l.redoRes != nil {
		return l.redoRes, nil
	}
	return l.stubBackend.Redo()
}

func TestCornerDetectBlockedPostWarpAndHistoryPhaseLockstep(t *testing.T) {
	sb := newStubBackend()
	lb := &lockstepStubBackend{stubBackend: sb}
	ui := NewEditorUI(lb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "lockstep_ui.png", 240, 180)
	ui.LoadFile(scan)

	// Post-warp Corner: handleDetectCorners must be blocked.
	ui.canRecrop = true
	ui.cornerCount = 4
	callsBefore := lb.detectCalls
	ui.handleDetectCorners()
	if lb.detectCalls != callsBefore {
		t.Fatalf("expected DetectCorners blocked post-warp, got %d new calls", lb.detectCalls-callsBefore)
	}

	// Enable post-crop tools then Undo back to pre-crop: all post-crop tools must clear.
	ui.useTouchupTool = true
	ui.useStraightEdgeTool = true
	ui.useDustRemovalTool = true
	ui.useDescreenTool = true
	ui.adjustmentSelectionActive = true
	ui.adjustmentRect = &rectI{X1: 5, Y1: 5, X2: 50, Y2: 50}
	ui.featherSize = 25
	lb.undoRes = &ProcessResult{
		Changed:               true,
		Uncropped:             true,
		Preview:               ui.preview,
		Width:                 240,
		Height:                180,
		HasHistoryFeatherSize: true,
		HistoryFeatherSize:    0,
		SelectedCorners:       []image.Point{{10, 10}, {20, 10}, {20, 20}},
	}
	ui.Undo()
	if ui.useTouchupTool || ui.useStraightEdgeTool || ui.useDustRemovalTool || ui.useDescreenTool || ui.adjustmentSelectionActive || ui.adjustmentRect != nil {
		t.Fatal("Undo to pre-crop left post-crop tools active")
	}
	if ui.featherSize != 0 {
		t.Fatalf("Undo did not restore HistoryFeatherSize=0, got %d", ui.featherSize)
	}

	// Redo back to post-crop in Corner mode: cornerCount=4 and detectedCornerPts=nil.
	lb.redoRes = &ProcessResult{
		Changed:   true,
		Uncropped: false,
		Preview:   ui.preview,
		Width:     100,
		Height:    80,
	}
	ui.Redo()
	if ui.cornerCount != 4 || ui.cornersDetected || len(ui.detectedCornerPts) != 0 || len(ui.selectedCornerPts) != 0 {
		t.Fatalf("Redo in Corner mode left pre-crop overlay: count=%d detected=%v pts=%d sel=%d",
			ui.cornerCount, ui.cornersDetected, len(ui.detectedCornerPts), len(ui.selectedCornerPts))
	}

	// Line mode: ProcessLines clears ui.lines, failed 4th line pops to 3 lines, Undo/Redo keep linesProcessed & lines in lockstep.
	ui.SwitchMode("line")
	lb.processLineErr = fmt.Errorf("parallel lines")
	for i := 0; i < 4; i++ {
		ui.applyAddLine(image.Pt(10, 10+i*10), image.Pt(100, 10+i*10))
	}
	if len(ui.lines) != 3 {
		t.Fatalf("failed 4th line left %d lines in UI, want 3", len(ui.lines))
	}
	lb.processLineErr = nil
	ui.applyAddLine(image.Pt(10, 10), image.Pt(10, 100))
	if !ui.linesProcessed || len(ui.lines) != 0 {
		t.Fatalf("ProcessLines success did not clear ui.lines or set linesProcessed: processed=%v lines=%d", ui.linesProcessed, len(ui.lines))
	}
	ui.Undo()
	if ui.linesProcessed || len(ui.lines) != 0 {
		t.Fatalf("Undo in Line mode did not clear linesProcessed/lines: processed=%v lines=%d", ui.linesProcessed, len(ui.lines))
	}
	ui.Redo()
	if !ui.linesProcessed || len(ui.lines) != 0 {
		t.Fatalf("Redo in Line mode did not set linesProcessed=true: processed=%v lines=%d", ui.linesProcessed, len(ui.lines))
	}
}

func TestSkipCropBlocksCanvasCropGesturesAcrossAllModes(t *testing.T) {
	sb := newStubBackend()
	lb := &lockstepStubBackend{stubBackend: sb}
	ui := NewEditorUI(lb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "skip_blocks.png", 240, 180)
	ui.LoadFile(scan)

	var ops op.Ops
	info := viewportLayoutInfo{
		StageX:      0,
		StageY:      0,
		StageWidth:  240,
		StageHeight: 180,
		StageDims:   image.Pt(240, 180),
		ViewportW:   240,
		ViewportH:   180,
	}
	drag := func(p1, p2 f32.Point) {
		ops.Reset()
		gtx := layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Now: time.Now()}
		ui.handleCanvasPointer(gtx, info, pointer.Event{Kind: pointer.Press, Buttons: pointer.ButtonPrimary, Position: p1})
		ui.handleCanvasPointer(gtx, info, pointer.Event{Kind: pointer.Drag, Buttons: pointer.ButtonPrimary, Position: p2})
		ui.handleCanvasPointer(gtx, info, pointer.Event{Kind: pointer.Release, Position: p2})
	}

	// Disc mode after SkipCrop: drag does NOT DrawDisc.
	ui.SwitchMode("disc")
	ui.SkipCrop()
	discBefore := lb.drawDiscCalls
	drag(f32.Pt(60, 60), f32.Pt(120, 60))
	if lb.drawDiscCalls != discBefore || ui.discActive {
		t.Fatalf("disc drag fired after SkipCrop: calls=%d active=%v", lb.drawDiscCalls, ui.discActive)
	}

	// Line mode after SkipCrop: drag does NOT add lines.
	ui.SwitchMode("line")
	ui.SkipCrop()
	drag(f32.Pt(10, 10), f32.Pt(100, 10))
	if len(ui.lines) != 0 {
		t.Fatalf("line drag added %d lines after SkipCrop", len(ui.lines))
	}

	// Normal mode after SkipCrop: drag does NOT create normalRect, Enter does NOT crop.
	ui.SwitchMode("normal")
	ui.SkipCrop()
	drag(f32.Pt(10, 10), f32.Pt(100, 100))
	if ui.normalRect != nil {
		t.Fatalf("normal drag created rect after SkipCrop: %+v", ui.normalRect)
	}
	ui.normalRect = &rectI{X1: 10, Y1: 10, X2: 50, Y2: 50}
	ui.handleEditorKeyDown(key.Event{Name: key.NameEnter, State: key.Press})
	if ui.realImageDims != image.Pt(240, 180) {
		t.Fatalf("Enter in Normal mode cropped after SkipCrop")
	}

	// Corner mode after SkipCrop: Ctrl+click does NOT select corner.
	ui.SwitchMode("corner")
	ui.SkipCrop()
	ops.Reset()
	gtx := layout.Context{Ops: &ops, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Now: time.Now()}
	ui.handleCanvasPointer(gtx, info, pointer.Event{Kind: pointer.Press, Buttons: pointer.ButtonPrimary, Modifiers: key.ModCtrl, Position: f32.Pt(30, 30)})
	ui.handleCanvasPointer(gtx, info, pointer.Event{Kind: pointer.Release, Modifiers: key.ModCtrl, Position: f32.Pt(30, 30)})
	if ui.cornerCount != 0 || len(ui.selectedCornerPts) != 0 {
		t.Fatalf("corner click selected point after SkipCrop: count=%d", ui.cornerCount)
	}
}

type touchupCopyStubBackend struct {
	*stubBackend
	lastCopiedSel AdjustmentSelection
	copiedCalls   int
	resizeImg     *image.NRGBA
}

func (s *touchupCopyStubBackend) CopySelectionToClipboard(sel AdjustmentSelection) (string, error) {
	s.copiedCalls++
	s.lastCopiedSel = sel
	return "Copied", nil
}

func (s *touchupCopyStubBackend) ResizeImage(req ResizeRequest) (*ProcessResult, error) {
	s.resizeImg = image.NewNRGBA(image.Rect(0, 0, req.Width, req.Height))
	s.current = s.resizeImg
	return s.cleanResult("Resized"), nil
}

func (s *touchupCopyStubBackend) TrimBorders() (*ProcessResult, error) {
	s.current = image.NewNRGBA(image.Rect(0, 0, 90, 70))
	res := s.cleanResult("Trimmed")
	res.Changed = true
	return res, nil
}

func (s *touchupCopyStubBackend) Crop(req CropRequest) (*ProcessResult, error) {
	b := s.current.Bounds()
	w, h := max(1, b.Dx()-max(1, req.Amount)), max(1, b.Dy()-max(1, req.Amount))
	if req.Direction == "left" || req.Direction == "right" {
		h = b.Dy()
	} else {
		w = b.Dx()
	}
	s.current = image.NewNRGBA(image.Rect(0, 0, w, h))
	return s.cleanResult("Cropped"), nil
}

func TestTouchupPreservesAdjustmentSelectionAndClearsStaleGeometryRects(t *testing.T) {
	sb := newStubBackend()
	tb := &touchupCopyStubBackend{stubBackend: sb}
	ui := NewEditorUI(tb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "adj_touchup.png", 240, 180)
	ui.SwitchMode("normal")
	ui.LoadFile(scan)
	ui.ApplyNormalCrop(20, 20, 140, 120)

	// Activate Selection + draw rect, then toggle Touch-up via UI button click.
	ui.accAdjustmentsOpen = true
	ui.adjustmentSelectionActive = true
	ui.adjustmentRect = &rectI{X1: 10, Y1: 10, X2: 60, Y2: 60}

	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(360, 700)),
		Now:         time.Now(),
	}
	ui.btnTouchupToggle.Click()
	ui.overlays.beginFrame(gtx)
	ui.layoutAdjustmentsBody(gtx)
	ui.overlays.layoutOverlayPass(gtx)

	if !ui.useTouchupTool || !ui.adjustmentSelectionActive {
		t.Fatalf("expected both useTouchupTool and adjustmentSelectionActive true: touchup=%v sel=%v",
			ui.useTouchupTool, ui.adjustmentSelectionActive)
	}
	if ui.activeSelection() == nil || ui.mainVisualState().AdjustmentRect == nil {
		t.Fatal("expected activeSelection and visual AdjustmentRect to remain visible under Touch-up")
	}

	info := viewportLayoutInfo{StageWidth: 120, StageHeight: 100, StageDims: image.Pt(120, 100), ViewportW: 120, ViewportH: 100}
	// Click outside selection -> must be ignored.
	ui.handleCanvasPointer(gtx, info, pointer.Event{Kind: pointer.Press, Buttons: pointer.ButtonPrimary, Position: f32.Pt(90, 90)})
	if ui.touchupDragging {
		t.Fatal("touch-up outside active selection should be ignored")
	}
	// Click inside selection -> starts touch-up stroke.
	ui.handleCanvasPointer(gtx, info, pointer.Event{Kind: pointer.Press, Buttons: pointer.ButtonPrimary, Position: f32.Pt(30, 30)})
	if !ui.touchupDragging {
		t.Fatal("touch-up inside active selection did not start stroke")
	}
	ui.cancelActiveCanvasDrag()

	// Disable selection toggle -> clears rect; outside click works and Ctrl+C copies full image (not stale rect).
	ui.btnSelToggle.Click()
	ops.Reset()
	ui.overlays.beginFrame(gtx)
	ui.layoutAdjustmentsAccordion(gtx, 400)
	ui.overlays.layoutOverlayPass(gtx)
	if ui.adjustmentSelectionActive || ui.adjustmentRect != nil {
		t.Fatalf("toggling selection off did not clear selection state: active=%v rect=%v", ui.adjustmentSelectionActive, ui.adjustmentRect)
	}
	ui.useTouchupTool = true
	ui.handleCanvasPointer(gtx, info, pointer.Event{Kind: pointer.Press, Buttons: pointer.ButtonPrimary, Position: f32.Pt(90, 90)})
	if !ui.touchupDragging {
		t.Fatal("touch-up should work across full image once selection is turned off")
	}
	ui.cancelActiveCanvasDrag()

	// Even if a stale adjustmentRect existed with selection inactive, Ctrl+C must copy full image.
	ui.adjustmentSelectionActive = false
	ui.adjustmentRect = &rectI{X1: 10, Y1: 10, X2: 20, Y2: 20}
	ui.handleEditorKeyDown(key.Event{Name: key.Name("C"), Modifiers: key.ModShortcut, State: key.Press})
	if tb.copiedCalls == 0 || tb.lastCopiedSel.X1 != 0 || tb.lastCopiedSel.X2 != float64(ui.realImageDims.X) {
		t.Fatalf("Ctrl+C used inactive adjustmentRect: calls=%d sel=%+v dims=%v", tb.copiedCalls, tb.lastCopiedSel, ui.realImageDims)
	}

	// Geometry changes clear adjustmentRect and normalRect while preserving adjustmentSelectionActive.
	for _, fn := range []func(){
		func() { ui.handleResizeApply(80, 70) },
		func() { ui.handleTrimBorders() },
		func() { ui.applyOptimisticKeyboardCrop("left") },
		func() { ui.applyKeyboardRotate(false) },
	} {
		ui.adjustmentSelectionActive = true
		ui.adjustmentRect = &rectI{X1: 1, Y1: 1, X2: 10, Y2: 10}
		ui.normalRect = &rectI{X1: 2, Y1: 2, X2: 12, Y2: 12}
		fn()
		if ui.adjustmentRect != nil || ui.normalRect != nil {
			t.Fatalf("geometry edit did not clear selection rects: adj=%v normal=%v", ui.adjustmentRect, ui.normalRect)
		}
		if !ui.adjustmentSelectionActive {
			t.Fatal("geometry edit unexpectedly turned off adjustmentSelectionActive toggle")
		}
	}
}

type touchupHistoryStubBackend struct {
	*stubBackend
	cancelCalls   int
	undoCalls     int
	redoCalls     int
	lastReqID     uint64
	touchupActive bool
}

func (s *touchupHistoryStubBackend) TouchUpApplyStrokes(req TouchUpStrokeRequest) (*ProcessResult, error) {
	s.lastReqID = req.RequestID
	s.touchupActive = true
	return &ProcessResult{Message: "running"}, nil
}

func (s *touchupHistoryStubBackend) CancelTouchup() bool {
	s.cancelCalls++
	was := s.touchupActive
	s.touchupActive = false
	return was
}

func (s *touchupHistoryStubBackend) Undo() (*ProcessResult, error) {
	s.undoCalls++
	return s.stubBackend.Undo()
}

func (s *touchupHistoryStubBackend) Redo() (*ProcessResult, error) {
	s.redoCalls++
	return s.stubBackend.Redo()
}

func TestUndoCancelsInFlightTouchupWithoutPoppingHistoryUI(t *testing.T) {
	tb := &touchupHistoryStubBackend{stubBackend: newStubBackend()}
	ui := NewEditorUI(tb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "undo_touchup_ui.png", 240, 180)
	ui.SwitchMode("normal")
	ui.LoadFile(scan)
	ui.ApplyNormalCrop(20, 20, 140, 120)

	ui.touchupStrokes = []TouchUpPoint{{X: 10, Y: 10}}
	ui.commitTouchup()
	if !ui.touchupPending {
		t.Fatal("expected touchupPending=true after commitTouchup")
	}

	// Ctrl+Z while touchup is pending cancels touch-up WITHOUT calling backend Undo().
	cancelsBefore := tb.cancelCalls
	ui.Undo()
	if tb.cancelCalls != cancelsBefore+1 || tb.undoCalls != 0 || ui.touchupPending {
		t.Fatalf("Ctrl+Z during touchup: cancelDelta=%d undo=%d pending=%v", tb.cancelCalls-cancelsBefore, tb.undoCalls, ui.touchupPending)
	}
}

func TestStaleTouchupDoneIgnoredAcrossCancelAndModeSwitch(t *testing.T) {
	tb := &touchupHistoryStubBackend{stubBackend: newStubBackend()}
	ui := NewEditorUI(tb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "stale_touchup_ui.png", 240, 180)
	ui.SwitchMode("normal")
	ui.LoadFile(scan)
	ui.ApplyNormalCrop(20, 20, 140, 120)

	// Start first touch-up, record its RequestID.
	ui.touchupStrokes = []TouchUpPoint{{X: 10, Y: 10}}
	ui.commitTouchup()
	firstReqID := tb.lastReqID

	// Cancel and immediately start a second touch-up.
	ui.Undo()
	ui.touchupStrokes = []TouchUpPoint{{X: 30, Y: 30}}
	ui.commitTouchup()
	secondReqID := tb.lastReqID
	if secondReqID == firstReqID {
		t.Fatal("expected distinct RequestIDs for sequential touch-ups")
	}

	// Late Cancelled event from the first touch-up must NOT clear second touch-up's pending state.
	ui.onTouchupDone(touchUpDoneEvent{RequestID: firstReqID, Cancelled: true})
	if !ui.touchupPending || ui.activeTouchupReqID != secondReqID {
		t.Fatalf("late cancelled event clobbered active touch-up: pending=%v activeReq=%d", ui.touchupPending, ui.activeTouchupReqID)
	}

	// Switch mode before second touch-up completes; late completion must NOT overwrite new mode preview/dims/unsavedChanges.
	ui.SwitchMode("disc")
	discPreview := ui.preview
	discDims := ui.realImageDims
	ui.onTouchupDone(touchUpDoneEvent{
		RequestID: secondReqID,
		Preview:   "/__atropos/stale/999.jpg",
		Width:     55,
		Height:    44,
		Message:   "Touch-up applied.",
	})
	if ui.preview != discPreview || ui.realImageDims != discDims || ui.unsavedChanges {
		t.Fatalf("late touch-up completion overwrote switched mode state: preview=%q dims=%v unsaved=%v",
			ui.preview, ui.realImageDims, ui.unsavedChanges)
	}
}

type shortcutGuardStubBackend struct {
	*gatedStubBackend
	featherCalls    int
	cornerCalls     int
	undoCornerCount int
	samePreviewCrop string
}

func (s *shortcutGuardStubBackend) Crop(req CropRequest) (*ProcessResult, error) {
	if s.samePreviewCrop != "" {
		return &ProcessResult{
			Preview: s.samePreviewCrop,
			Width:   10,
			Height:  10,
			Changed: false,
			Message: "crop amount smaller than one source pixel",
		}, nil
	}
	return s.stubBackend.Crop(req)
}

func (s *shortcutGuardStubBackend) SetFeatherSize(req FeatherSizeRequest) (*ProcessResult, error) {
	s.waitGate()
	s.featherCalls++
	return s.stubBackend.SetFeatherSize(req)
}

func (s *shortcutGuardStubBackend) ShiftDisc(req ShiftDiscRequest) (*ProcessResult, error) {
	s.waitGate()
	return &ProcessResult{
		Preview:     "/preview/shifted-disc.jpg",
		Message:     "shifted-disc",
		Width:       100,
		Height:      100,
		DiscCenterX: 125,
		DiscCenterY: 95,
		DiscRadius:  50,
	}, nil
}

func (s *shortcutGuardStubBackend) ClickCorner(req ClickCornerRequest) (*ClickCornerResult, error) {
	s.waitGate()
	s.cornerCalls++
	return &ClickCornerResult{
		SnappedX: req.X,
		SnappedY: req.Y,
		Count:    s.cornerCalls,
	}, nil
}

func (s *shortcutGuardStubBackend) UndoLastCorner() int {
	return s.undoCornerCount
}

func TestOptimisticCropOnOnePixelEdgeDoesNotWedge(t *testing.T) {
	sb := &shortcutGuardStubBackend{gatedStubBackend: &gatedStubBackend{stubBackend: newStubBackend()}}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "one_px_crop.png", 10, 10)
	ui.SwitchMode("normal")
	ui.LoadFile(scan)
	onePx := image.NewNRGBA(image.Rect(0, 0, 1, 10))
	sb.current = onePx
	ui.canRecrop = true
	ui.realImageDims = image.Pt(1, 10)
	ui.setPreview(sb.registerPreview(onePx))

	// Pressing 'A' (left crop) on 1px width must return early without wedging optimisticCrop.
	ui.applyOptimisticKeyboardCrop("left")
	if ui.optimisticCrop != nil || ui.unsavedChanges {
		t.Fatalf("1px axis edge crop wedged or marked unsaved: opt=%v unsaved=%v", ui.optimisticCrop, ui.unsavedChanges)
	}

	// Even when dimensions > 1 (e.g. upscaled disc sub-pixel no-op), same Preview clears optimisticCrop cleanly.
	ui.realImageDims = image.Pt(10, 10)
	sb.current = image.NewNRGBA(image.Rect(0, 0, 10, 10))
	sameURL := sb.registerPreview(sb.current)
	sb.samePreviewCrop = sameURL
	ui.setPreview(sameURL)
	ui.applyOptimisticKeyboardCrop("left")
	if ui.optimisticCrop != nil || ui.unsavedChanges || ui.realImageDims != image.Pt(10, 10) {
		t.Fatalf("no-op crop with identical preview wedged optimisticCrop: opt=%v unsaved=%v dims=%v",
			ui.optimisticCrop, ui.unsavedChanges, ui.realImageDims)
	}
}

func TestShiftWheelOutsideDiscModeDoesNotMutateRedoOrUnsaved(t *testing.T) {
	sb := &shortcutGuardStubBackend{gatedStubBackend: &gatedStubBackend{stubBackend: newStubBackend()}}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "wheel_guard.png", 240, 180)
	ui.LoadFile(scan)
	ui.SwitchMode("normal")
	ui.SkipCrop()
	ui.unsavedChanges = false

	var router input.Router
	var ops op.Ops
	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1280, 900)),
			Now:         time.Now(),
		}
		ui.layoutRoot(gtx)
		router.Frame(&ops)
	}
	sendShiftScroll := func() {
		render()
		pt := f32.Pt(700, 400)
		router.Queue(pointer.Event{
			Kind:      pointer.Scroll,
			Source:    pointer.Mouse,
			Position:  pt,
			Modifiers: key.ModShift,
			Scroll:    f32.Pt(0, -10),
		})
		render()
	}

	sendShiftScroll()
	if sb.featherCalls != 0 || ui.unsavedChanges {
		t.Fatalf("Shift+Wheel fired SetFeatherSize in normal mode: calls=%d unsaved=%v", sb.featherCalls, ui.unsavedChanges)
	}
	ui.SwitchMode("disc")
	sendShiftScroll()
	if sb.featherCalls != 0 || ui.unsavedChanges {
		t.Fatalf("Shift+Wheel fired SetFeatherSize before disc was drawn: calls=%d unsaved=%v", sb.featherCalls, ui.unsavedChanges)
	}
	// Once disc is drawn, Shift+Wheel DOES adjust feather.
	ui.applyDrawDisc(120, 90, 50)
	sendShiftScroll()
	if sb.featherCalls != 1 {
		t.Fatalf("expected Shift+Wheel to adjust feather on active disc, got %d calls", sb.featherCalls)
	}
}

func TestRapidCornerClicksAndUndoLastCornerStayInSync(t *testing.T) {
	gb := &shortcutGuardStubBackend{
		gatedStubBackend: &gatedStubBackend{stubBackend: newStubBackend()},
		undoCornerCount:  1,
	}
	ui := NewEditorUI(gb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	flushBackend := func() {
		t.Helper()
		done := make(chan struct{})
		ui.backendJobs <- func() { close(done) }
		<-done
		ui.drainUIQueue()
	}

	scan := writeTestScanPNG(t, "rapid_corners.png", 240, 180)
	ui.loadFile(scan, false)
	flushBackend()
	flushBackend()

	// Gate 4th corner click: isBusy() must block a rapid 5th click.
	ui.cornerCount = 3
	ui.selectedCornerPts = []image.Point{{10, 10}, {200, 10}, {200, 150}}
	gate := make(chan struct{})
	gb.gate = gate
	ui.handleCornerClick(image.Pt(10, 150), true)
	if !ui.cornerClickPending || !ui.isBusy() {
		close(gate)
		flushBackend()
		t.Fatalf("expected cornerClickPending and isBusy on 4th click: pending=%v busy=%v", ui.cornerClickPending, ui.isBusy())
	}
	ui.handleCornerClick(image.Pt(12, 140), true)
	close(gate)
	flushBackend()
	if gb.cornerCalls != 1 {
		t.Fatalf("expected 5th click blocked while 4th in flight, got %d ClickCorner calls", gb.cornerCalls)
	}

	// UndoLastCorner syncs UI cornerCount to authoritative backend return value.
	gb.gate = nil
	ui.cornerCount = 3
	ui.selectedCornerPts = []image.Point{{10, 10}, {200, 10}, {200, 150}}
	ui.handleEditorKeyDown(key.Event{Name: key.Name("Z"), Modifiers: key.ModShortcut, State: key.Press})
	flushBackend()
	if ui.cornerCount != 1 || len(ui.selectedCornerPts) != 1 {
		t.Fatalf("UndoLastCorner did not adopt backend count 1: count=%d pts=%d", ui.cornerCount, len(ui.selectedCornerPts))
	}
}

func TestStaleShortcutCallbacksIgnoredAfterModeSwitch(t *testing.T) {
	gb := &shortcutGuardStubBackend{gatedStubBackend: &gatedStubBackend{stubBackend: newStubBackend()}}
	ui := NewEditorUI(gb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	flushBackend := func() {
		t.Helper()
		done := make(chan struct{})
		ui.backendJobs <- func() { close(done) }
		<-done
		ui.drainUIQueue()
	}

	scan := writeTestScanPNG(t, "stale_shortcut.png", 240, 180)
	ui.SwitchMode("disc")
	ui.loadFile(scan, false)
	flushBackend()
	ui.applyDrawDisc(120, 90, 50)
	flushBackend()
	ui.unsavedChanges = false

	gate := make(chan struct{})
	gb.gate = gate
	ui.handleEditorKeyDown(key.Event{Name: key.NameRightArrow, State: key.Press})
	ui.handleModeSwitch("normal")
	close(gate)
	flushBackend()

	if ui.discActive || ui.unsavedChanges || ui.preview == "/preview/shifted-disc.jpg" || ui.statusText == "shifted-disc" {
		t.Fatalf("stale ShiftDisc callback leaked into normal mode: discActive=%v unsaved=%v preview=%q status=%q",
			ui.discActive, ui.unsavedChanges, ui.preview, ui.statusText)
	}
}

type autoContrastSliderStubBackend struct {
	*stubBackend
	acBlack int
	acWhite int
}

func (s *autoContrastSliderStubBackend) AutoContrast(req AutoContrastRequest) (*ProcessResult, error) {
	res := s.stubBackend.cleanResult("Auto Contrast applied")
	res.Black = s.acBlack
	res.White = s.acWhite
	return res, nil
}

func TestUILevelsSlidersSyncWithAutoContrastAndResetOnCommit(t *testing.T) {
	sb := &autoContrastSliderStubBackend{
		stubBackend: newStubBackend(),
		acBlack:     42,
		acWhite:     218,
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "levels_sync.png", 240, 180)
	ui.SwitchMode("normal")
	ui.LoadFile(scan)

	// Pre-warp levels -> DrawDisc / NormalCrop must reset UI sliders to 0/255.
	ui.handleLevelsCommit(30, 220)
	if ui.blackPoint != 30 || ui.whitePoint != 220 {
		t.Fatalf("handleLevelsCommit didn't update sliders: (%d,%d)", ui.blackPoint, ui.whitePoint)
	}
	ui.ApplyNormalCrop(10, 10, 150, 130)
	if ui.blackPoint != 0 || ui.whitePoint != 255 {
		t.Fatalf("NormalCrop did not reset levels sliders: (%d,%d)", ui.blackPoint, ui.whitePoint)
	}

	// AutoContrast updates UI sliders to returned Black/White endpoints.
	ui.handleAutoContrast()
	if ui.blackPoint != 42 || ui.whitePoint != 218 {
		t.Fatalf("handleAutoContrast did not sync sliders: got (%d,%d), want (42,218)", ui.blackPoint, ui.whitePoint)
	}

	// Non-disc committing Resize resets UI sliders to 0/255.
	ui.handleResizeApply(100, 90)
	if ui.blackPoint != 0 || ui.whitePoint != 255 {
		t.Fatalf("non-disc Resize did not reset levels sliders: (%d,%d)", ui.blackPoint, ui.whitePoint)
	}
}

type saveLifecycleStubBackend struct {
	*stubBackend
	launchArgs      LaunchArgs
	saveDialogPath  string
	saveDialogGate  chan struct{}
	saveDialogCalls atomic.Int32
	saveCalls       int
	postSaveCalls   int
	postSaveErr     error
	trimResult      *ProcessResult
	dustResult      *ProcessResult
}

func (s *saveLifecycleStubBackend) GetLaunchArgs() LaunchArgs {
	return s.launchArgs
}

func (s *saveLifecycleStubBackend) OpenSaveDialog() (string, error) {
	s.saveDialogCalls.Add(1)
	if s.saveDialogGate != nil {
		<-s.saveDialogGate
	}
	return s.saveDialogPath, nil
}

func (s *saveLifecycleStubBackend) SaveImage(req SaveRequest) (*ProcessResult, error) {
	s.saveCalls++
	return &ProcessResult{Message: "Saved to " + req.OutputPath}, nil
}

func (s *saveLifecycleStubBackend) RunPostSaveCommand(string, string) error {
	s.postSaveCalls++
	return s.postSaveErr
}

func (s *saveLifecycleStubBackend) TrimBorders() (*ProcessResult, error) {
	if s.trimResult != nil {
		return s.trimResult, nil
	}
	return s.stubBackend.TrimBorders()
}

func (s *saveLifecycleStubBackend) DustRemoval(req DustRemovalRequest) (*ProcessResult, error) {
	if s.dustResult != nil {
		return s.dustResult, nil
	}
	return s.stubBackend.DustRemoval(req)
}

func TestHandleCloseRequestWithoutCanSaveOffersCloseWithoutSaving(t *testing.T) {
	sb := newStubBackend()
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "close_unsaved_prewarp.png", 240, 180)
	ui.LoadFile(scan)
	// Simulate pre-warp unsaved edits (e.g. Levels) where canSave() is still false.
	ui.unsavedChanges = true
	if ui.canSave() {
		t.Fatal("expected pre-warp canSave() == false")
	}

	ui.handleCloseRequest()
	if ui.confirmDialog == nil {
		t.Fatal("expected confirm dialog when closing pre-warp unsaved image")
	}
	if ui.confirmDialog.YesLabel != "Close without saving" || ui.confirmDialog.NoLabel != "" {
		t.Fatalf("expected 2-button Close without saving dialog, got Yes=%q No=%q", ui.confirmDialog.YesLabel, ui.confirmDialog.NoLabel)
	}
	ui.confirmDialog.OnYes()
	if ui.confirmDialog != nil || !ui.allowClose {
		t.Fatalf("expected OnYes to dismiss dialog and set allowClose: dialog=%v allowClose=%v", ui.confirmDialog, ui.allowClose)
	}
}

func TestCLIPostSaveRunsOnceAndExitsWithoutPrompt(t *testing.T) {
	sb := &saveLifecycleStubBackend{
		stubBackend:    newStubBackend(),
		saveDialogPath: filepath.Join(t.TempDir(), "out.png"),
		launchArgs: LaunchArgs{
			PostSaveEnabled: true,
			PostSaveCommand: "viewer {path}",
			PostSaveExit:    true,
		},
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "post_save.png", 240, 180)
	ui.SwitchMode("normal")
	ui.LoadFile(scan)
	ui.ApplyNormalCrop(10, 10, 140, 120)

	ui.handleSaveImage(nil)
	if sb.saveCalls != 1 || sb.postSaveCalls != 1 {
		t.Fatalf("expected 1 save and 1 post-save call, got save=%d post=%d", sb.saveCalls, sb.postSaveCalls)
	}
	if ui.unsavedChanges || !ui.allowClose {
		t.Fatalf("expected unsavedChanges=false and allowClose=true, got unsaved=%v allowClose=%v", ui.unsavedChanges, ui.allowClose)
	}
	if ui.confirmDialog != nil {
		t.Fatal("unexpected confirm dialog after CLI post-save-exit")
	}

	// Failed post-save command must still clear unsavedChanges, show error, and stay open.
	sb.postSaveErr = fmt.Errorf("exec failed")
	ui.allowClose = false
	ui.unsavedChanges = true
	ui.handleSaveImage(nil)
	if ui.unsavedChanges {
		t.Fatal("expected unsavedChanges=false when SaveImage succeeded even if post-save failed")
	}
	if ui.allowClose {
		t.Fatal("expected allowClose=false when post-save command errored")
	}
	if ui.errorMessage == "" {
		t.Fatal("expected error dialog message when post-save command failed")
	}
}

func TestFlushPendingSaveDoesNotOpenDuplicateSaveDialog(t *testing.T) {
	gate := make(chan struct{})
	sb := &saveLifecycleStubBackend{
		stubBackend:    newStubBackend(),
		saveDialogPath: filepath.Join(t.TempDir(), "out.png"),
		saveDialogGate: gate,
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()
	defer func() {
		close(gate)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			ui.drainUIQueue()
			if !ui.openingSaveDialog && !ui.savingImage {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	scan := writeTestScanPNG(t, "dup_save.png", 240, 180)
	// Load synchronously enough on normal mode state.
	ui.imageLoaded = true
	ui.mode = "normal"
	ui.canRecrop = true
	_ = scan

	ui.handleSaveImage(func() {})
	if !ui.openingSaveDialog || !ui.isBusy() {
		t.Fatalf("expected openingSaveDialog=true and isBusy=true, got opening=%v busy=%v", ui.openingSaveDialog, ui.isBusy())
	}
	// flushPendingSave and a second handleSaveImage while OpenSaveDialog is open must be ignored.
	ui.flushPendingSave()
	ui.handleSaveImage(nil)

	deadline := time.Now().Add(time.Second)
	for sb.saveDialogCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := sb.saveDialogCalls.Load(); got != 1 {
		t.Fatalf("expected OpenSaveDialog to be called once, got %d", got)
	}
}

func TestNoOpTrimAndDustDoNotMarkUnsavedChanges(t *testing.T) {
	sb := &saveLifecycleStubBackend{
		stubBackend: newStubBackend(),
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "noop_trim_dust.png", 240, 180)
	ui.SwitchMode("normal")
	ui.LoadFile(scan)
	ui.ApplyNormalCrop(20, 20, 140, 120)
	ui.unsavedChanges = false

	// Seed a selection rect to ensure no-op trim doesn't clear it or mark unsaved.
	ui.adjustmentSelectionActive = true
	ui.adjustmentRect = &rectI{X1: 5, Y1: 5, X2: 50, Y2: 50}
	sb.trimResult = &ProcessResult{
		Preview: "/preview/same.jpg",
		Message: "No border strips detected",
		Width:   ui.realImageDims.X,
		Height:  ui.realImageDims.Y,
		Changed: false,
	}
	ui.handleTrimBorders()
	if ui.unsavedChanges {
		t.Fatal("no-op TrimBorders marked unsavedChanges=true")
	}
	if ui.adjustmentRect == nil {
		t.Fatal("no-op TrimBorders cleared adjustmentRect")
	}

	sb.dustResult = &ProcessResult{
		Preview: "/preview/same.jpg",
		Message: "No dust detected at medium strength",
		Width:   ui.realImageDims.X,
		Height:  ui.realImageDims.Y,
		Changed: false,
	}
	ui.handleDustRemoval()
	if ui.unsavedChanges {
		t.Fatal("no-op DustRemoval marked unsavedChanges=true")
	}

	// Changing trim/dust marks unsavedChanges=true.
	sb.dustResult = &ProcessResult{
		Preview: "/preview/dusted.jpg",
		Message: "Dust removal applied",
		Width:   ui.realImageDims.X,
		Height:  ui.realImageDims.Y,
		Changed: true,
	}
	ui.handleDustRemoval()
	if !ui.unsavedChanges {
		t.Fatal("real DustRemoval did not mark unsavedChanges=true")
	}
}

type calibGateStubBackend struct {
	*stubBackend
	loadStarted chan struct{}
	loadGate    chan struct{}
	loadErr     error
	loadInfo    *CalibrationImageInfo
}

func (s *calibGateStubBackend) CalibrationLoadImage(req CalibrationLoadRequest) (*CalibrationImageInfo, error) {
	close(s.loadStarted)
	<-s.loadGate
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	return s.loadInfo, nil
}

func TestCompositorAddPathsClearsStaleResult(t *testing.T) {
	sb := newStubBackend()
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	ui.compositorState.open(ui)
	ui.compositorState.addPaths([]string{"a.png", "b.png"}, ui)
	ui.compositorState.handleRun(ui)
	if ui.compositorState.previewURL == "" || ui.compositorState.previewDims == (image.Point{}) {
		t.Fatalf("expected stitched preview before adding more paths, got url=%q dims=%v",
			ui.compositorState.previewURL, ui.compositorState.previewDims)
	}

	// Adding another path must invalidate the previous stitch/overlay output.
	ui.compositorState.addPaths([]string{"c.png"}, ui)
	if ui.compositorState.previewURL != "" || ui.compositorState.previewDims != (image.Point{}) {
		t.Fatalf("addPaths left stale compositor result: url=%q dims=%v",
			ui.compositorState.previewURL, ui.compositorState.previewDims)
	}

	// While busy, Escape and Close click must not close the Compositor modal.
	ui.compositorState.busy = true
	ui.handleModalShortcut(key.Event{Name: key.NameEscape, State: key.Press})
	if !ui.compositorOpen {
		t.Fatal("Escape closed busy Compositor modal")
	}
	ui.compositorState.btnClose.Click()
	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(900, 760)),
		Now:         time.Now(),
	}
	ui.compositorState.layout(gtx, ui)
	if !ui.compositorOpen {
		t.Fatal("Close button closed busy Compositor modal")
	}
}

func TestCalibrationCloseDuringLoadIgnoresLateCallback(t *testing.T) {
	sb := &calibGateStubBackend{
		stubBackend: newStubBackend(),
		loadStarted: make(chan struct{}),
		loadGate:    make(chan struct{}),
		loadInfo: &CalibrationImageInfo{
			ImagePath: "late.png",
			Preview:   "/calib/late.jpg",
			Width:     100,
			Height:    80,
		},
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	ui.calibState.open(ui)
	ui.calibState.addPaths([]string{"scan1.png"}, ui)
	<-sb.loadStarted
	if !ui.calibState.busy {
		t.Fatal("expected calibration modal to be busy during load")
	}

	// User closes calibration modal while image decode is in flight.
	ui.calibState.closeNow(ui)
	if ui.calibrationOpen || ui.calibState.busy {
		t.Fatalf("closeNow did not reset modal open/busy state: open=%v busy=%v", ui.calibrationOpen, ui.calibState.busy)
	}

	// Release late backend response and drain UI queue.
	close(sb.loadGate)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		ui.drainUIQueue()
		time.Sleep(5 * time.Millisecond)
	}
	if ui.calibState.previewURL != "" || ui.calibState.dims != (image.Point{}) || ui.errorMessage != "" {
		t.Fatalf("late calibration callback mutated closed modal: url=%q dims=%v err=%q",
			ui.calibState.previewURL, ui.calibState.dims, ui.errorMessage)
	}
}

func TestStackedModalBackdropClickDoesNotDismissUnderlyingModal(t *testing.T) {
	sb := newStubBackend()
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	ui.optionsState.open(ui)
	ui.aboutOpen = true

	var router input.Router
	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Source:      router.Source(),
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(1000, 800)),
		Now:         time.Now(),
	}

	// Frame 1: register hit areas for both stacked modals (options under about).
	ui.layoutModals(gtx)
	router.Frame(gtx.Ops)

	// Backdrop click at corner (5,5) must dismiss only top modal (About), leaving Options open.
	router.Queue(
		pointer.Event{
			Kind:     pointer.Press,
			Buttons:  pointer.ButtonPrimary,
			Source:   pointer.Mouse,
			Position: f32.Pt(5, 5),
		},
		pointer.Event{
			Kind:     pointer.Release,
			Source:   pointer.Mouse,
			Position: f32.Pt(5, 5),
		},
	)
	ops.Reset()
	gtx.Ops = &ops
	ui.layoutModals(gtx)
	router.Frame(gtx.Ops)

	if ui.aboutOpen {
		t.Fatal("top modal (About) was not dismissed by backdrop click")
	}
	if !ui.optionsOpen {
		t.Fatal("underlying modal (Options) was also dismissed by top modal's backdrop click")
	}

	// Second backdrop click dismisses the now-top Options modal.
	router.Queue(
		pointer.Event{
			Kind:     pointer.Press,
			Buttons:  pointer.ButtonPrimary,
			Source:   pointer.Mouse,
			Position: f32.Pt(5, 5),
		},
		pointer.Event{
			Kind:     pointer.Release,
			Source:   pointer.Mouse,
			Position: f32.Pt(5, 5),
		},
	)
	ops.Reset()
	gtx.Ops = &ops
	ui.layoutModals(gtx)
	router.Frame(gtx.Ops)
	if ui.optionsOpen {
		t.Fatal("Options modal was not dismissed on subsequent backdrop click")
	}
}

type setLinesStubBackend struct {
	*stubBackend
	clearCalls int
	setCalls   int
	lastLines  []LineAddRequest
}

func (s *setLinesStubBackend) ClearLines() (*ProcessResult, error) {
	s.clearCalls++
	return s.stubBackend.ClearLines()
}

func (s *setLinesStubBackend) SetLines(lines []LineAddRequest) (*ProcessResult, error) {
	s.setCalls++
	s.lastLines = append([]LineAddRequest(nil), lines...)
	return &ProcessResult{}, nil
}

func TestSyncBackendLinesUsesSetLinesNotClearLines(t *testing.T) {
	sb := &setLinesStubBackend{stubBackend: newStubBackend()}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "sync_lines.png", 240, 180)
	ui.SwitchMode("line")
	ui.LoadFile(scan)

	ui.lines = []lineI{{X1: 10, Y1: 10, X2: 100, Y2: 12}, {X1: 100, Y1: 12, X2: 105, Y2: 90}}
	clearBefore := sb.clearCalls
	ui.syncBackendLines()
	if sb.clearCalls != clearBefore {
		t.Fatalf("syncBackendLines called ClearLines %d times, want 0", sb.clearCalls-clearBefore)
	}
	if sb.setCalls != 1 || len(sb.lastLines) != 2 || sb.lastLines[0].X1 != 10 || sb.lastLines[1].Y2 != 90 {
		t.Fatalf("unexpected SetLines call: count=%d lines=%+v", sb.setCalls, sb.lastLines)
	}
}

func TestDiscSelectionLevelsSliderSyncOnClearAndCtrlA(t *testing.T) {
	sb := &autoContrastSliderStubBackend{
		stubBackend: newStubBackend(),
		acBlack:     55,
		acWhite:     205,
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "disc_sel_sync.png", 240, 240)
	ui.SwitchMode("disc")
	ui.LoadFile(scan)
	ui.applyDrawDisc(120, 120, 80)

	// Apply whole-disc Levels (40, 220).
	ui.handleLevelsCommit(40, 220)
	if ui.blackPoint != 40 || ui.whitePoint != 220 || ui.discBlackPoint != 40 || ui.discWhitePoint != 220 {
		t.Fatalf("whole-disc levels did not sync: ui=(%d,%d) disc=(%d,%d)",
			ui.blackPoint, ui.whitePoint, ui.discBlackPoint, ui.discWhitePoint)
	}

	// Select whole image with Ctrl+A -> sliders reset to 0/255, whole-disc baseline kept at (40,220).
	ui.adjustmentSelectionActive = true
	ui.handleEditorKeyDown(key.Event{Name: key.Name("A"), Modifiers: key.ModShortcut, State: key.Press})
	if ui.blackPoint != 0 || ui.whitePoint != 255 {
		t.Fatalf("Ctrl+A did not reset sliders to 0/255: (%d,%d)", ui.blackPoint, ui.whitePoint)
	}

	// Clear selection without editing via Ctrl+D -> restores whole-disc (40, 220).
	ui.handleEditorKeyDown(key.Event{Name: key.Name("D"), Modifiers: key.ModShortcut, State: key.Press})
	if ui.blackPoint != 40 || ui.whitePoint != 220 {
		t.Fatalf("Ctrl+D without selection edit did not restore whole-disc sliders: (%d,%d)", ui.blackPoint, ui.whitePoint)
	}

	// Draw selection and commit selection AutoContrast (55, 205), which bakes whole-disc levels.
	ui.adjustmentRect = &rectI{X1: 10, Y1: 10, X2: 60, Y2: 60}
	ui.handleAutoContrast()
	if ui.blackPoint != 55 || ui.whitePoint != 205 || ui.discBlackPoint != 0 || ui.discWhitePoint != 255 {
		t.Fatalf("selection AutoContrast mismatch: ui=(%d,%d) disc=(%d,%d)",
			ui.blackPoint, ui.whitePoint, ui.discBlackPoint, ui.discWhitePoint)
	}

	// Clearing selection after selection edit resets sliders to baked neutral (0, 255).
	ui.handleEditorKeyDown(key.Event{Name: key.Name("D"), Modifiers: key.ModShortcut, State: key.Press})
	if ui.blackPoint != 0 || ui.whitePoint != 255 {
		t.Fatalf("Ctrl+D after selection edit left stale selection sliders: (%d,%d)", ui.blackPoint, ui.whitePoint)
	}
}

func TestOptionsDiscCutoutDisabledWhileBusy(t *testing.T) {
	sb := newStubBackend()
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "opt_cutout_busy.png", 240, 240)
	ui.SwitchMode("disc")
	ui.LoadFile(scan)
	ui.applyDrawDisc(120, 120, 80)

	initial := ui.settings.DiscCenterCutout
	ui.touchupPending = true // isBusy() == true
	ui.optionsState.open(ui)
	ui.optionsState.activeTab = "modes"
	ui.optionsState.chkDiscCutout.Click()

	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(900, 760)),
		Now:         time.Now(),
	}
	ui.optionsState.layout(gtx, ui)
	if ui.settings.DiscCenterCutout != initial {
		t.Fatalf("Options toggled DiscCenterCutout while busy: got %v want %v", ui.settings.DiscCenterCutout, initial)
	}

	ui.handleDiscCutoutCommit(25)
	if ui.settings.DiscCutoutPercent == 25 {
		t.Fatal("handleDiscCutoutCommit modified cutout percent while discActive && isBusy()")
	}
}

func TestInvalidateDiscShiftLiveResetsWarmWant(t *testing.T) {
	sb := newStubBackend()
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	ui.discShiftWarm = &discShiftLiveLayer{}
	ui.discShiftWarmWant = discShiftWarmWant{eligible: true, key: discShiftLiveKey{source: "/preview/a.jpg"}}
	ui.invalidateDiscShiftLive()
	if ui.discShiftWarmWant != (discShiftWarmWant{}) || ui.discShiftWarm != nil {
		t.Fatalf("invalidateDiscShiftLive did not reset warm want/cache: want=%+v warm=%v", ui.discShiftWarmWant, ui.discShiftWarm)
	}

	ui.discShiftWarmWant = discShiftWarmWant{eligible: true, key: discShiftLiveKey{source: "/preview/a.jpg"}}
	ui.setPreview("/preview/b.jpg")
	if ui.discShiftWarmWant != (discShiftWarmWant{}) {
		t.Fatalf("setPreview did not reset warm want on new preview: %+v", ui.discShiftWarmWant)
	}
}

func TestDropAndCloseBlockedWhileSavingOrOpeningSaveDialog(t *testing.T) {
	gate := make(chan struct{})
	sb := &saveLifecycleStubBackend{
		stubBackend:    newStubBackend(),
		saveDialogPath: filepath.Join(t.TempDir(), "out.png"),
		saveDialogGate: gate,
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()
	defer func() {
		close(gate)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			ui.drainUIQueue()
			if !ui.openingSaveDialog && !ui.savingImage {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	ui.imageLoaded = true
	ui.mode = "normal"
	ui.canRecrop = true
	ui.unsavedChanges = true

	ui.handleSaveImage(nil)
	if !ui.openingSaveDialog {
		t.Fatal("expected openingSaveDialog=true")
	}

	// File drop, Ctrl+O, Ctrl+V, and Ctrl+W close must all be ignored while save dialog is open.
	scan := writeTestScanPNG(t, "dropped_while_saving.png", 120, 90)
	ui.handleDroppedFiles([]string{scan})
	ui.drainUIQueue()
	if !ui.openingSaveDialog {
		t.Fatal("dropped file cleared openingSaveDialog while save picker was open")
	}
	ui.handleEditorKeyDown(key.Event{Name: key.Name("O"), Modifiers: key.ModShortcut, State: key.Press})
	ui.handleEditorKeyDown(key.Event{Name: key.Name("V"), Modifiers: key.ModShortcut, State: key.Press})
	ui.handleCloseRequest()
	if ui.confirmDialog != nil || ui.allowClose {
		t.Fatalf("close allowed while saving/opening save dialog: dialog=%v allowClose=%v", ui.confirmDialog, ui.allowClose)
	}
}

func TestCtrlZAfterTouchupCommittedBeforeQueueDrainUndoesStroke(t *testing.T) {
	tb := &touchupHistoryStubBackend{stubBackend: newStubBackend()}
	ui := NewEditorUI(tb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "ctrlz_committed_touchup.png", 240, 180)
	ui.SwitchMode("normal")
	ui.LoadFile(scan)
	ui.ApplyNormalCrop(20, 20, 140, 120)

	// Simulate commitTouchup() having completed on backend (CancelTouchup returns false)
	// before onTouchupDone drained on UI thread.
	ui.touchupPending = true
	tb.touchupActive = false

	undoBefore := tb.undoCalls
	ui.Undo()
	if tb.undoCalls != undoBefore+1 || ui.touchupPending {
		t.Fatalf("Ctrl+Z after already-committed touch-up did not undo cleanly: undoDelta=%d pending=%v",
			tb.undoCalls-undoBefore, ui.touchupPending)
	}
}

type modalAsyncStubBackend struct {
	*stubBackend
	calibDialogStarted  chan struct{}
	calibDialogGate     chan struct{}
	calibDialogPaths    []string
	calibSaveStarted    chan struct{}
	calibSaveGate       chan struct{}
	compRefreshStarted  chan struct{}
	compRefreshGate     chan struct{}
	compRefreshRes      *CompositorResult
	compLoadStarted     chan struct{}
	compLoadGate        chan struct{}
	compLoadInfo        *ImageInfo
}

func (s *modalAsyncStubBackend) CalibrationOpenFilesDialog() ([]string, error) {
	if s.calibDialogStarted != nil {
		close(s.calibDialogStarted)
	}
	if s.calibDialogGate != nil {
		<-s.calibDialogGate
	}
	return s.calibDialogPaths, nil
}

func (s *modalAsyncStubBackend) CalibrationSaveDataset(CalibrationSaveRequest) (*CalibrationSaveResult, error) {
	if s.calibSaveStarted != nil {
		close(s.calibSaveStarted)
	}
	if s.calibSaveGate != nil {
		<-s.calibSaveGate
	}
	return &CalibrationSaveResult{Count: 1, OutputPath: "out.json"}, nil
}

func (s *modalAsyncStubBackend) CompositorRefreshPreview() (*CompositorResult, error) {
	if s.compRefreshStarted != nil {
		close(s.compRefreshStarted)
	}
	if s.compRefreshGate != nil {
		<-s.compRefreshGate
	}
	return s.compRefreshRes, nil
}

func (s *modalAsyncStubBackend) CompositorLoadResult(CompositorLoadResultRequest) (*ImageInfo, error) {
	if s.compLoadStarted != nil {
		close(s.compLoadStarted)
	}
	if s.compLoadGate != nil {
		<-s.compLoadGate
	}
	return s.compLoadInfo, nil
}

func TestCalibrationAddScansAndExportClosedMidFlightDoNotWedgeBusy(t *testing.T) {
	sb := &modalAsyncStubBackend{
		stubBackend:        newStubBackend(),
		calibDialogStarted: make(chan struct{}),
		calibDialogGate:    make(chan struct{}),
		calibDialogPaths:   []string{"late1.png"},
		calibSaveStarted:   make(chan struct{}),
		calibSaveGate:      make(chan struct{}),
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	// 1. CalibrationOpenFilesDialog closes before user picks files -> no load starts, not wedged.
	ui.calibState.open(ui)
	ui.calibState.handleAddScans(ui)
	<-sb.calibDialogStarted
	if !ui.calibState.openingDialog || !ui.calibState.isBusy() {
		t.Fatal("expected openingDialog=true during CalibrationOpenFilesDialog")
	}
	ui.calibState.closeNow(ui)
	close(sb.calibDialogGate)
	deadline := time.Now().Add(time.Second)
	for ui.calibState.openingDialog && time.Now().Before(deadline) {
		ui.drainUIQueue()
		time.Sleep(5 * time.Millisecond)
	}
	if ui.calibState.isBusy() || len(ui.calibState.queue) != 0 {
		t.Fatalf("late CalibrationOpenFilesDialog mutated closed modal: busy=%v queue=%d",
			ui.calibState.isBusy(), len(ui.calibState.queue))
	}

	// 2. CalibrationSaveDataset closed mid-flight + reopened -> open() resets busy cleanly.
	ui.calibState.open(ui)
	ui.calibState.queue = []calibQueueItem{{
		path:    "done.png",
		status:  "done",
		width:   100,
		height:  80,
		corners: []CalibrationPoint{{X: 0, Y: 0}, {X: 10, Y: 0}, {X: 10, Y: 10}, {X: 0, Y: 10}},
	}}
	ui.calibState.handleExportJSON(ui)
	<-sb.calibSaveStarted
	ui.calibState.closeNow(ui)
	ui.calibState.open(ui)
	close(sb.calibSaveGate)
	deadline = time.Now().Add(time.Second)
	for ui.calibState.busy && time.Now().Before(deadline) {
		ui.drainUIQueue()
		time.Sleep(5 * time.Millisecond)
	}
	if ui.calibState.isBusy() {
		t.Fatalf("calibration remained wedged busy after reopen")
	}
}

func TestCompositorLoadOutputSetsBusyAndRefreshPreviewRespectsGeneration(t *testing.T) {
	sb := &modalAsyncStubBackend{
		stubBackend:        newStubBackend(),
		compRefreshStarted: make(chan struct{}),
		compRefreshGate:    make(chan struct{}),
		compRefreshRes: &CompositorResult{
			Preview: "/compositor/stale.jpg",
			Width:   99,
			Height:  77,
			Message: "stale preview",
		},
		compLoadStarted: make(chan struct{}),
		compLoadGate:    make(chan struct{}),
		compLoadInfo: &ImageInfo{
			Width:   120,
			Height:  80,
			Preview: "/preview/loaded.jpg",
		},
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	// Part 1: open() starts CompositorRefreshPreview, then user adds a path before it finishes.
	ui.compositorState.paths = []string{"a.png"}
	ui.compositorState.previewURL = "/compositor/prev.jpg"
	ui.compositorState.open(ui)
	<-sb.compRefreshStarted
	ui.compositorState.addPaths([]string{"b.png"}, ui)
	if ui.compositorState.previewURL != "" {
		t.Fatal("addPaths did not clear previous previewURL")
	}
	close(sb.compRefreshGate)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		ui.drainUIQueue()
		time.Sleep(5 * time.Millisecond)
	}
	if ui.compositorState.previewURL != "" {
		t.Fatalf("stale CompositorRefreshPreview overwrote cleared previewURL: %q", ui.compositorState.previewURL)
	}

	// Part 2: handleLoadOutput sets compositor c.busy=true while in flight and blocks Esc.
	ui.compositorState.previewURL = "/compositor/ready.jpg"
	ui.compositorState.handleLoadOutput(ui)
	<-sb.compLoadStarted
	if !ui.compositorState.isBusy() {
		t.Fatal("expected compositor isBusy() == true during handleLoadOutput")
	}
	ui.handleModalShortcut(key.Event{Name: key.NameEscape, State: key.Press})
	if !ui.compositorOpen {
		t.Fatal("Escape closed compositor while handleLoadOutput was in flight")
	}
	close(sb.compLoadGate)
	deadline = time.Now().Add(time.Second)
	for (ui.compositorState.isBusy() || ui.compositorOpen) && time.Now().Before(deadline) {
		ui.drainUIQueue()
		time.Sleep(5 * time.Millisecond)
	}
	if ui.compositorState.isBusy() || ui.compositorOpen {
		t.Fatalf("handleLoadOutput did not complete cleanly: busy=%v open=%v",
			ui.compositorState.isBusy(), ui.compositorOpen)
	}
}

func TestStackedModalEscapeMatchesVisualTopmostOrder(t *testing.T) {
	sb := newStubBackend()
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	ui.optionsState.open(ui)
	ui.aboutOpen = true

	ui.handleModalShortcut(key.Event{Name: key.NameEscape, State: key.Press})
	if ui.aboutOpen {
		t.Fatal("Escape did not close visual topmost modal (About)")
	}
	if !ui.optionsOpen {
		t.Fatal("Escape closed underlying Options modal before About")
	}

	ui.handleModalShortcut(key.Event{Name: key.NameEscape, State: key.Press})
	if ui.optionsOpen {
		t.Fatal("second Escape did not close Options modal")
	}
}

func TestTouchupBrushRemainsActiveAfterStrokeWhenConfigured(t *testing.T) {
	tb := &touchupHistoryStubBackend{stubBackend: newStubBackend()}
	ui := NewEditorUI(tb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "sticky_touchup_ui.png", 240, 180)
	ui.SwitchMode("normal")
	ui.LoadFile(scan)
	ui.ApplyNormalCrop(20, 20, 140, 120)

	if !ui.settings.TouchupRemainsActive {
		t.Fatal("expected default TouchupRemainsActive to be true")
	}
	ui.useTouchupTool = true
	ui.touchupCursor = &touchupCursorState{X: 10, Y: 10}
	ui.touchupStrokes = []TouchUpPoint{{X: 10, Y: 10}}
	ui.commitTouchup()
	reqID := tb.lastReqID
	ui.onTouchupDone(touchUpDoneEvent{
		RequestID: reqID,
		Preview:   ui.preview,
		Width:     120,
		Height:    100,
		Message:   "Touch-up applied.",
	})
	if !ui.useTouchupTool {
		t.Fatal("expected useTouchupTool to remain true when TouchupRemainsActive is true")
	}

	// Second stroke commits cleanly without re-toggling the tool.
	ui.touchupStrokes = []TouchUpPoint{{X: 25, Y: 25}}
	ui.commitTouchup()
	if !ui.touchupPending || tb.lastReqID == reqID {
		t.Fatalf("expected second stroke pending with new reqID: pending=%v reqID=%d prev=%d", ui.touchupPending, tb.lastReqID, reqID)
	}

	// When disabled, stroke completion deactivates the brush and clears cursor.
	ui.settings.TouchupRemainsActive = false
	ui.onTouchupDone(touchUpDoneEvent{
		RequestID: tb.lastReqID,
		Preview:   ui.preview,
		Width:     120,
		Height:    100,
		Message:   "Touch-up applied.",
	})
	if ui.useTouchupTool || ui.touchupCursor != nil {
		t.Fatalf("expected TouchupRemainsActive=false to deactivate brush and cursor: active=%v cursor=%v", ui.useTouchupTool, ui.touchupCursor)
	}
}

type historyBoundaryStubBackend struct {
	*stubBackend
	mu                sync.Mutex
	cropped           bool
	undoCalls         int
	redoCalls         int
	undoCornerCalls   int
	undoErr           error
	undoStarted       chan struct{}
	undoGate          chan struct{}
	redoStarted       chan struct{}
	redoGate          chan struct{}
	undoCornerStarted chan struct{}
	undoCornerGate    chan struct{}
	origPreview       string
	cropPreview       string
}

func (s *historyBoundaryStubBackend) Undo() (*ProcessResult, error) {
	s.mu.Lock()
	s.undoCalls++
	started, gate, err := s.undoStarted, s.undoGate, s.undoErr
	s.undoStarted, s.undoGate = nil, nil
	s.mu.Unlock()
	if started != nil {
		close(started)
	}
	if gate != nil {
		<-gate
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.cropped {
		return &ProcessResult{Changed: false, Message: "Nothing to undo"}, nil
	}
	s.cropped = false
	return &ProcessResult{
		Changed:   true,
		Uncropped: true,
		Preview:   s.origPreview,
		Width:     240,
		Height:    180,
		Message:   "Undone",
	}, nil
}

func (s *historyBoundaryStubBackend) Redo() (*ProcessResult, error) {
	s.mu.Lock()
	s.redoCalls++
	started, gate := s.redoStarted, s.redoGate
	s.redoStarted, s.redoGate = nil, nil
	s.mu.Unlock()
	if started != nil {
		close(started)
	}
	if gate != nil {
		<-gate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cropped {
		return &ProcessResult{Changed: false, Message: "Nothing to redo"}, nil
	}
	s.cropped = true
	return &ProcessResult{
		Changed:   true,
		Uncropped: false,
		Preview:   s.cropPreview,
		Width:     120,
		Height:    100,
		Message:   "Redone",
	}, nil
}

func (s *historyBoundaryStubBackend) UndoLastCorner() int {
	s.mu.Lock()
	s.undoCornerCalls++
	started, gate := s.undoCornerStarted, s.undoCornerGate
	s.undoCornerStarted, s.undoCornerGate = nil, nil
	s.mu.Unlock()
	if started != nil {
		close(started)
	}
	if gate != nil {
		<-gate
	}
	return 1
}

func TestRapidUndoRedoAtHistoryBoundaryStaysInSync(t *testing.T) {
	hb := &historyBoundaryStubBackend{
		stubBackend: newStubBackend(),
		cropped:     true,
		origPreview: "/preview/orig-240x180.jpg",
		cropPreview: "/preview/crop-120x100.jpg",
	}
	ui := NewEditorUI(hb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	flushBackend := func() {
		t.Helper()
		done := make(chan struct{})
		ui.backendJobs <- func() { close(done) }
		<-done
		ui.drainUIQueue()
	}

	ui.imageLoaded = true
	ui.mode = "normal"
	ui.canRecrop = true
	ui.unsavedChanges = true
	ui.preview = hb.cropPreview
	ui.realImageDims = image.Pt(120, 100)

	// 1. Rapid Ctrl+Z (plus Ctrl+Y and direct Undo/Redo) while first Undo at boundary is in flight.
	undoStarted := make(chan struct{})
	undoGate := make(chan struct{})
	hb.mu.Lock()
	hb.undoStarted = undoStarted
	hb.undoGate = undoGate
	hb.mu.Unlock()

	ui.handleEditorKeyDown(key.Event{Name: key.Name("Z"), Modifiers: key.ModShortcut, State: key.Press})
	<-undoStarted
	if !ui.historyPending || !ui.isBusy() {
		close(undoGate)
		flushBackend()
		t.Fatalf("expected historyPending=true and isBusy=true while Undo in flight: pending=%v busy=%v", ui.historyPending, ui.isBusy())
	}

	// Re-entrant shortcuts and direct Undo/Redo calls must be ignored while job #1 runs.
	ui.handleEditorKeyDown(key.Event{Name: key.Name("Z"), Modifiers: key.ModShortcut, State: key.Press})
	ui.handleEditorKeyDown(key.Event{Name: key.Name("Y"), Modifiers: key.ModShortcut, State: key.Press})
	ui.Undo()
	ui.Redo()

	close(undoGate)
	flushBackend()

	hb.mu.Lock()
	uCalls, rCalls := hb.undoCalls, hb.redoCalls
	hb.mu.Unlock()
	if uCalls != 1 || rCalls != 0 {
		t.Fatalf("expected exactly 1 Undo and 0 Redo calls during rapid Ctrl+Z, got undo=%d redo=%d", uCalls, rCalls)
	}
	if ui.historyPending || ui.isBusy() {
		t.Fatalf("historyPending remained stuck after Undo: pending=%v busy=%v", ui.historyPending, ui.isBusy())
	}
	if ui.canRecrop || ui.canSave() || ui.unsavedChanges || ui.preview != hb.origPreview || ui.realImageDims != image.Pt(240, 180) {
		t.Fatalf("UI desynced from backend after rapid Ctrl+Z at boundary: canRecrop=%v canSave=%v unsaved=%v preview=%q dims=%v",
			ui.canRecrop, ui.canSave(), ui.unsavedChanges, ui.preview, ui.realImageDims)
	}

	// Subsequent Ctrl+Z at empty stack clears historyPending cleanly and shows status.
	ui.handleEditorKeyDown(key.Event{Name: key.Name("Z"), Modifiers: key.ModShortcut, State: key.Press})
	flushBackend()
	if ui.historyPending || ui.isBusy() || ui.statusText != "Nothing to undo" {
		t.Fatalf("boundary no-op Undo left bad state: pending=%v busy=%v status=%q", ui.historyPending, ui.isBusy(), ui.statusText)
	}

	// 2. Rapid Ctrl+Y at Redo boundary must keep UI synced to re-cropped state.
	redoStarted := make(chan struct{})
	redoGate := make(chan struct{})
	hb.mu.Lock()
	hb.redoStarted = redoStarted
	hb.redoGate = redoGate
	hb.mu.Unlock()

	ui.handleEditorKeyDown(key.Event{Name: key.Name("Y"), Modifiers: key.ModShortcut, State: key.Press})
	<-redoStarted
	if !ui.historyPending || !ui.isBusy() {
		close(redoGate)
		flushBackend()
		t.Fatalf("expected historyPending=true and isBusy=true while Redo in flight: pending=%v busy=%v", ui.historyPending, ui.isBusy())
	}
	ui.handleEditorKeyDown(key.Event{Name: key.Name("Y"), Modifiers: key.ModShortcut, State: key.Press})
	ui.Redo()

	close(redoGate)
	flushBackend()

	hb.mu.Lock()
	rCalls = hb.redoCalls
	hb.mu.Unlock()
	if rCalls != 1 {
		t.Fatalf("expected exactly 1 Redo call during rapid Ctrl+Y, got %d", rCalls)
	}
	if ui.historyPending || ui.isBusy() {
		t.Fatalf("historyPending remained stuck after Redo: pending=%v busy=%v", ui.historyPending, ui.isBusy())
	}
	if !ui.canRecrop || !ui.canSave() || !ui.unsavedChanges || ui.preview != hb.cropPreview || ui.realImageDims != image.Pt(120, 100) {
		t.Fatalf("UI desynced from backend after rapid Ctrl+Y at boundary: canRecrop=%v canSave=%v unsaved=%v preview=%q dims=%v",
			ui.canRecrop, ui.canSave(), ui.unsavedChanges, ui.preview, ui.realImageDims)
	}

	// Subsequent Ctrl+Y at empty redo stack clears historyPending cleanly.
	ui.handleEditorKeyDown(key.Event{Name: key.Name("Y"), Modifiers: key.ModShortcut, State: key.Press})
	flushBackend()
	if ui.historyPending || ui.isBusy() || ui.statusText != "Nothing to redo" {
		t.Fatalf("boundary no-op Redo left bad state: pending=%v busy=%v status=%q", ui.historyPending, ui.isBusy(), ui.statusText)
	}

	// 3. Backend Undo error must still clear historyPending.
	hb.mu.Lock()
	hb.undoErr = fmt.Errorf("undo failed")
	hb.mu.Unlock()
	ui.Undo()
	flushBackend()
	if ui.historyPending || ui.isBusy() || ui.errorMessage != "undo failed" {
		t.Fatalf("Undo error left bad state: pending=%v busy=%v err=%q", ui.historyPending, ui.isBusy(), ui.errorMessage)
	}
	ui.errorMessage = ""
	hb.mu.Lock()
	hb.undoErr = nil
	hb.mu.Unlock()

	// 4. UndoLastCorner sets historyPending so rapid Ctrl+Y cannot drop its UI sync.
	ui.mode = "corner"
	ui.canRecrop = false
	ui.cornerCount = 2
	ui.selectedCornerPts = []image.Point{{10, 10}, {20, 20}}
	ucStarted := make(chan struct{})
	ucGate := make(chan struct{})
	hb.mu.Lock()
	hb.undoCornerStarted = ucStarted
	hb.undoCornerGate = ucGate
	redoBefore := hb.redoCalls
	hb.mu.Unlock()

	ui.handleEditorKeyDown(key.Event{Name: key.Name("Z"), Modifiers: key.ModShortcut, State: key.Press})
	<-ucStarted
	if !ui.historyPending || !ui.isBusy() {
		close(ucGate)
		flushBackend()
		t.Fatalf("expected historyPending=true while UndoLastCorner in flight")
	}
	ui.handleEditorKeyDown(key.Event{Name: key.Name("Y"), Modifiers: key.ModShortcut, State: key.Press})
	close(ucGate)
	flushBackend()

	hb.mu.Lock()
	redoAfter := hb.redoCalls
	hb.mu.Unlock()
	if ui.historyPending || ui.cornerCount != 1 || len(ui.selectedCornerPts) != 1 || redoAfter != redoBefore {
		t.Fatalf("UndoLastCorner did not block rapid Ctrl+Y or failed to sync: pending=%v count=%d pts=%d redoDelta=%d",
			ui.historyPending, ui.cornerCount, len(ui.selectedCornerPts), redoAfter-redoBefore)
	}
}

type featherCaptureStubBackend struct {
	*stubBackend
	mu    sync.Mutex
	sizes []int
}

func (s *featherCaptureStubBackend) SetFeatherSize(req FeatherSizeRequest) (*ProcessResult, error) {
	s.mu.Lock()
	s.sizes = append(s.sizes, req.Size)
	s.mu.Unlock()
	return &ProcessResult{Message: fmt.Sprintf("feather=%d", req.Size)}, nil
}

func TestSetFeatherSizeAndApplyNoDataRaceUnderRapidUpdates(t *testing.T) {
	fb := &featherCaptureStubBackend{stubBackend: newStubBackend()}
	ui := NewEditorUI(fb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	ui.imageLoaded = true
	ui.mode = "disc"
	ui.discActive = true
	ui.discRadius = 60

	// Rapidly enqueue feather updates while concurrently mutating ui.featherSize on
	// the UI thread (simulating slider drags / rapid +/- / Shift+Wheel).
	inputs := make([]int, 0, 103)
	want := make([]int, 0, 103)
	for i := 0; i <= 100; i++ {
		inputs = append(inputs, i)
		want = append(want, i)
	}
	inputs = append(inputs, -5, 150)
	want = append(want, 0, 100)

	for _, sz := range inputs {
		ui.setFeatherSizeAndApply(sz)
		// Simulate immediate UI-side slider overwrite before backendWorker reads closure state.
		ui.featherSize = 42
	}

	done := make(chan struct{})
	ui.backendJobs <- func() { close(done) }
	<-done
	ui.drainUIQueue()

	fb.mu.Lock()
	got := append([]int(nil), fb.sizes...)
	fb.mu.Unlock()

	if len(got) != len(want) {
		t.Fatalf("SetFeatherSize call count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SetFeatherSize[%d] = %d, want %d (closure read mutated featherSize?)", i, got[i], want[i])
		}
	}
}

type detectReqCaptureStubBackend struct {
	*stubBackend
	reqs []CornerDetectRequest
}

func (s *detectReqCaptureStubBackend) DetectCorners(req CornerDetectRequest) (*ProcessResult, error) {
	s.reqs = append(s.reqs, req)
	return s.stubBackend.DetectCorners(req)
}

func TestDetectCornersPassesUnscaledQualityLevel(t *testing.T) {
	db := &detectReqCaptureStubBackend{stubBackend: newStubBackend()}
	ui := NewEditorUI(db, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "corner_quality.png", 240, 180)
	ui.LoadFile(scan)

	// Default qualityLevel is 1 (on the 1..100 slider); App.DetectCorners divides by 100.0 itself.
	if len(db.reqs) != 1 {
		t.Fatalf("expected 1 DetectCorners call on Corner mode load, got %d", len(db.reqs))
	}
	if db.reqs[0].QualityLevel != 1.0 {
		t.Fatalf("default QualityLevel = %v, want 1.0 (unscaled 1..100)", db.reqs[0].QualityLevel)
	}
	if ui.cornerEntry == nil || ui.cornerEntry.QualityLevel != 1 {
		t.Fatalf("cornerEntry.QualityLevel = %+v, want 1", ui.cornerEntry)
	}

	for _, qual := range []int{25, 100} {
		ui.qualityLevel = qual
		ui.handleDetectCorners()
		got := db.reqs[len(db.reqs)-1].QualityLevel
		if got != float64(qual) {
			t.Fatalf("qualityLevel=%d: DetectCorners req.QualityLevel = %v, want %v", qual, got, float64(qual))
		}
		if ui.cornerEntry == nil || ui.cornerEntry.QualityLevel != qual {
			t.Fatalf("qualityLevel=%d: cornerEntry.QualityLevel = %+v, want %d", qual, ui.cornerEntry, qual)
		}
	}
}

func TestOptionsPatchMatchGradientBlendToggle(t *testing.T) {
	sb := newStubBackend()
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.SetSyncJobs(true)
	ui.InitOnStartup()

	if !ui.settings.PatchMatchGradientBlend {
		t.Fatal("expected PatchMatchGradientBlend default true")
	}

	ui.optionsState.open(ui)
	ui.optionsState.activeTab = "inpainting"

	layoutFrame := func() {
		var ops op.Ops
		gtx := layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(900, 760)),
			Now:         time.Now(),
		}
		ui.optionsState.layout(gtx, ui)
	}

	// Toggle off under PatchMatch backend.
	ui.optionsState.chkPatchMatchGradBlend.Click()
	layoutFrame()
	if ui.settings.PatchMatchGradientBlend || sb.settings.PatchMatchGradientBlend {
		t.Fatalf("expected PatchMatchGradientBlend=false after click, ui=%v backend=%v",
			ui.settings.PatchMatchGradientBlend, sb.settings.PatchMatchGradientBlend)
	}

	// Switch touch-up backend to IOPaint and confirm gradient blend remains toggleable
	// (it still applies to Perspective Warp PatchMatch outpainting).
	ui.optionsState.radIOPaint.Click()
	layoutFrame()
	if sb.settings.TouchupBackend != "iopaint" {
		t.Fatalf("TouchupBackend = %q, want iopaint", sb.settings.TouchupBackend)
	}
	ui.optionsState.chkPatchMatchGradBlend.Click()
	layoutFrame()
	if !ui.settings.PatchMatchGradientBlend || !sb.settings.PatchMatchGradientBlend {
		t.Fatalf("expected PatchMatchGradientBlend=true after second click under iopaint, ui=%v backend=%v",
			ui.settings.PatchMatchGradientBlend, sb.settings.PatchMatchGradientBlend)
	}
}





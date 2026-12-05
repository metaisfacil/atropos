package ui

import (
	"image"
	"image/color"
	"testing"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
)

func makeSAM3TestObjects(n int) []SAM3Object {
	objs := make([]SAM3Object, n)
	for i := 0; i < n; i++ {
		x0 := float64(20 + i*100)
		x1 := x0 + 70
		thumb := image.NewNRGBA(image.Rect(0, 0, 32, 24))
		thumb.SetNRGBA(0, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
		objs[i] = SAM3Object{
			Index:  i,
			Label:  "photo",
			Labels: []string{"photo"},
			Score:  0.92 - float64(i)*0.05,
			Corners: [4]SAM3Point{
				{X: x0, Y: 20},
				{X: x1, Y: 20},
				{X: x1, Y: 140},
				{X: x0, Y: 140},
			},
			Hull: []SAM3Point{
				{X: x0, Y: 20},
				{X: x1, Y: 20},
				{X: x1, Y: 140},
				{X: x0, Y: 140},
			},
			Width:     70,
			Height:    120,
			Thumbnail: thumb,
		}
	}
	return objs
}

func renderTestFrame(ui *EditorUI, w, h int) {
	var ops op.Ops
	r := new(input.Router)
	gtx := layout.Context{
		Ops:         &ops,
		Source:      r.Source(),
		Constraints: layout.Exact(image.Pt(w, h)),
	}
	ui.layoutRoot(gtx)
}

func TestSAM3SingleObjectAutoCrops(t *testing.T) {
	sb := newStubBackend()
	sb.sam3DetectResult = &SAM3DetectResult{
		Objects: makeSAM3TestObjects(1),
		Message: "Found 1 object",
		Device:  "DirectML",
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "sam3-single.png", 320, 200)
	ui.handleModeSwitch("sam3")
	ui.loadFile(scan, false)
	ui.sam3Margin = 12

	ui.SAM3Detect()
	st := ui.State()
	if st.SAM3PickerOpen {
		t.Fatal("single object should auto-crop without opening picker modal")
	}
	if sb.sam3CropCalls != 1 {
		t.Fatalf("expected 1 SAM3Crop call, got %d", sb.sam3CropCalls)
	}
	if sb.sam3LastCropReq.Index != 0 || sb.sam3LastCropReq.Margin != 12 || sb.sam3LastCropReq.NonRectMarginPct != defaultSAM3NonRectMarginPct {
		t.Fatalf("unexpected crop request: %+v", sb.sam3LastCropReq)
	}
	if !st.CanRecrop || !st.CanSave || !st.UnsavedChanges {
		t.Fatalf("expected post-crop state after auto-crop: %+v", st)
	}
}

func TestSAM3MultipleObjectsPromptsPickerAndKeyboardPick(t *testing.T) {
	sb := newStubBackend()
	sb.sam3DetectResult = &SAM3DetectResult{
		Objects: makeSAM3TestObjects(3),
		Message: "Found 3 objects — pick one to crop",
		Device:  "DirectML",
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "sam3-multi.png", 400, 200)
	ui.handleModeSwitch("sam3")
	ui.loadFile(scan, false)

	ui.SAM3Detect()
	st := ui.State()
	if !st.SAM3PickerOpen {
		t.Fatal("multiple objects must open the object picker modal")
	}
	if !ui.hasOpenModal() {
		t.Fatal("hasOpenModal must be true while picker is open")
	}
	if st.SAM3ObjectCount != 3 {
		t.Fatalf("SAM3ObjectCount = %d, want 3", st.SAM3ObjectCount)
	}
	if sb.sam3CropCalls != 0 {
		t.Fatalf("expected 0 crops before user picks, got %d", sb.sam3CropCalls)
	}

	// Render a full Gio frame with the picker modal open to verify layout.
	renderTestFrame(ui, 1200, 800)

	// Escape closes the picker while leaving objects visible on the canvas.
	ui.handleModalShortcut(key.Event{Name: key.NameEscape, State: key.Press})
	if ui.sam3PickerOpen {
		t.Fatal("Escape should close picker modal")
	}
	if len(ui.sam3Objects) != 3 {
		t.Fatalf("objects should remain on canvas after closing picker, got %d", len(ui.sam3Objects))
	}
	renderTestFrame(ui, 1200, 800)

	// Re-open picker and pick object #2 using digit key '2'.
	ui.sam3PickerOpen = true
	ui.handleModalShortcut(key.Event{Name: "2", State: key.Press})
	if ui.sam3PickerOpen {
		t.Fatal("picker should close after picking object")
	}
	if sb.sam3CropCalls != 1 || sb.sam3LastCropReq.Index != 1 {
		t.Fatalf("expected crop of index 1, got calls=%d req=%+v", sb.sam3CropCalls, sb.sam3LastCropReq)
	}
	if !ui.canSave() {
		t.Fatal("expected canSave=true after picking object")
	}

	// Resetting after crop returns to uncropped scan and restores cached objects.
	ui.handleResetAction()
	if ui.canRecrop || len(ui.sam3Objects) != 3 {
		t.Fatalf("Reset after SAM3 crop should restore cached objects: canRecrop=%v objs=%d", ui.canRecrop, len(ui.sam3Objects))
	}

	// Resetting again while uncropped clears the objects and cache.
	ui.handleResetAction()
	if len(ui.sam3Objects) != 0 || ui.sam3Entry != nil {
		t.Fatalf("second Reset should clear SAM3 objects and cache")
	}
}

func TestSAM3DownloadConfirmationFlow(t *testing.T) {
	sb := newStubBackend()
	sb.sam3Status = SAM3Status{
		Ready:        false,
		Dir:          "/cache/sam3",
		Missing:      []string{"vision encoder"},
		MissingBytes: 890 * 1024 * 1024,
	}
	sb.sam3DetectResult = &SAM3DetectResult{Objects: makeSAM3TestObjects(1)}

	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "sam3-dl.png", 320, 200)
	ui.handleModeSwitch("sam3")
	ui.loadFile(scan, false)

	ui.SAM3Detect()
	if ui.confirmDialog == nil {
		t.Fatal("expected download confirmation modal when SAM3 assets are missing")
	}
	if sb.sam3DetectCalls != 0 {
		t.Fatalf("SAM3Detect must not run before user confirms download")
	}
	ui.confirmDialog.OnYes()
	if sb.sam3DetectCalls != 1 || !sb.sam3LastDetectReq.AllowDownload {
		t.Fatalf("expected SAM3Detect(AllowDownload=true) after confirm, got calls=%d req=%+v", sb.sam3DetectCalls, sb.sam3LastDetectReq)
	}
}

func TestSAM3HitTestAndModeSwitchLifecycle(t *testing.T) {
	sb := newStubBackend()
	sb.sam3DetectResult = &SAM3DetectResult{Objects: makeSAM3TestObjects(2)}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "sam3-switch.png", 400, 200)
	ui.handleModeSwitch("sam3")
	ui.loadFile(scan, false)
	ui.SAM3Detect()
	ui.sam3PickerOpen = false

	// Hit test inside object 0 ([20..90, 20..140]) and object 1 ([120..190, 20..140]).
	if got := hitTestSAM3Object(ui.sam3Objects, image.Pt(50, 80)); got != 0 {
		t.Fatalf("hitTest obj 0 = %d, want 0", got)
	}
	if got := hitTestSAM3Object(ui.sam3Objects, image.Pt(150, 80)); got != 1 {
		t.Fatalf("hitTest obj 1 = %d, want 1", got)
	}
	if got := hitTestSAM3Object(ui.sam3Objects, image.Pt(5, 5)); got != -1 {
		t.Fatalf("hitTest background = %d, want -1", got)
	}

	// Switching away calls ResetSAM3 and clears active overlays, while keeping cache.
	ui.handleModeSwitch("normal")
	if sb.sam3ResetCalls != 1 {
		t.Fatalf("expected ResetSAM3 on mode departure, got %d", sb.sam3ResetCalls)
	}
	if len(ui.sam3Objects) != 0 {
		t.Fatal("expected sam3Objects cleared when leaving SAM3 mode")
	}

	// Returning to SAM3 restores cached detections.
	ui.handleModeSwitch("sam3")
	if len(ui.sam3Objects) != 2 {
		t.Fatalf("expected cached SAM3 objects restored on return, got %d", len(ui.sam3Objects))
	}

	// SkipCrop clears overlays.
	ui.handleSkipCrop()
	if len(ui.sam3Objects) != 0 || ui.sam3PickerOpen {
		t.Fatal("SkipCrop must clear SAM3 overlays and picker")
	}

	// Loading a new scan clears the SAM3 cache.
	scan2 := writeTestScanPNG(t, "sam3-switch-2.png", 400, 200)
	ui.loadFile(scan2, false)
	if ui.sam3Entry != nil || len(ui.sam3Objects) != 0 {
		t.Fatal("loading a new image must clear SAM3 cache")
	}
}

func TestSAM3AutoRotateSettingAndDownloadFlow(t *testing.T) {
	sb := newStubBackend()
	sb.sam3Status = SAM3Status{
		Ready:              true,
		OrientReady:        false,
		Dir:                "/cache/sam3",
		OrientMissingBytes: 22 * 1024 * 1024,
	}
	sb.sam3DetectResult = &SAM3DetectResult{
		Objects: makeSAM3TestObjects(2),
		Message: "Found 2 objects — pick one to crop",
		Device:  "DirectML",
	}

	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "sam3-ar.png", 400, 200)
	ui.handleModeSwitch("sam3")
	ui.loadFile(scan, false)

	// Default Auto-rotate is off: Detect runs without download confirmation.
	if ui.State().SAM3AutoRotate {
		t.Fatal("expected SAM3AutoRotate default false")
	}
	ui.SAM3Detect()
	if ui.confirmDialog != nil || sb.sam3DetectCalls != 1 {
		t.Fatalf("unexpected confirm dialog when AutoRotate is off: dialog=%v calls=%d", ui.confirmDialog != nil, sb.sam3DetectCalls)
	}
	ui.sam3PickerOpen = false

	// Toggle Auto-rotate on after Detect: persists to settings and prompts for orientation download on crop.
	ui.SetSAM3AutoRotate(true)
	if !ui.State().SAM3AutoRotate || !sb.settings.SAM3AutoRotate {
		t.Fatalf("AutoRotate did not persist: ui=%v settings=%v", ui.State().SAM3AutoRotate, sb.settings.SAM3AutoRotate)
	}
	renderTestFrame(ui, 1200, 800)

	// Render Options -> Modes tab too to verify synced checkbox lays out cleanly.
	ui.optionsState.open(ui)
	ui.optionsState.activeTab = "modes"
	renderTestFrame(ui, 1200, 800)
	ui.optionsOpen = false

	// Picking an object while OrientReady=false triggers the ~22 MB confirmation dialog.
	ui.SAM3PickObject(0)
	if ui.confirmDialog == nil {
		t.Fatal("expected confirmation dialog to download orientation models on crop")
	}
	if sb.sam3CropCalls != 0 {
		t.Fatal("SAM3Crop must not run before orientation download confirmation")
	}
	ui.confirmDialog.OnYes()
	if sb.sam3CropCalls != 1 || !sb.sam3LastCropReq.AutoRotate || !sb.sam3LastCropReq.AllowDownload {
		t.Fatalf("expected SAM3Crop(AutoRotate=true, AllowDownload=true), got calls=%d req=%+v", sb.sam3CropCalls, sb.sam3LastCropReq)
	}
}

func TestSAM3AutoDetectOnImageLoadAndDrop(t *testing.T) {
	sb := newStubBackend()
	sb.sam3DetectResult = &SAM3DetectResult{
		Objects: makeSAM3TestObjects(2),
		Message: "Found 2 objects — pick one to crop",
		Device:  "DirectML",
	}

	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.InitOnStartup()

	// Off by default: loading/dropping an image in SAM3 mode does not trigger detection.
	if ui.State().SAM3AutoDetect {
		t.Fatal("expected SAM3AutoDetect default false")
	}
	ui.handleModeSwitch("sam3")
	scan1 := writeTestScanPNG(t, "sam3-ad-1.png", 400, 200)
	ui.loadFile(scan1, false)
	if sb.sam3DetectCalls != 0 {
		t.Fatalf("expected 0 SAM3Detect calls with AutoDetect off, got %d", sb.sam3DetectCalls)
	}

	// Enable Auto-detect: persists to settings and immediately detects on the next dropped/loaded image.
	ui.SetSAM3AutoDetect(true)
	if !ui.State().SAM3AutoDetect || !sb.settings.SAM3AutoDetect {
		t.Fatalf("AutoDetect did not persist: ui=%v settings=%v", ui.State().SAM3AutoDetect, sb.settings.SAM3AutoDetect)
	}
	renderTestFrame(ui, 1200, 800)

	scan2 := writeTestScanPNG(t, "sam3-ad-2.png", 400, 200)
	ui.handleDroppedFiles([]string{scan2})
	if sb.sam3DetectCalls != 1 {
		t.Fatalf("expected 1 SAM3Detect call after dropping image with AutoDetect on, got %d", sb.sam3DetectCalls)
	}
	if !ui.State().SAM3PickerOpen || ui.State().SAM3ObjectCount != 2 {
		t.Fatalf("expected picker open with 2 objects after auto-detect: %+v", ui.State())
	}

	// When assets are missing, Auto-detect still prompts for confirmation rather than silently downloading.
	ui.sam3PickerOpen = false
	sb.sam3Status = SAM3Status{Ready: false, Dir: "/cache/sam3", MissingBytes: 890 * 1024 * 1024}
	scan3 := writeTestScanPNG(t, "sam3-ad-3.png", 400, 200)
	ui.loadFile(scan3, false)
	if sb.sam3DetectCalls != 1 {
		t.Fatalf("AutoDetect must gate on download confirmation when models are missing; calls=%d", sb.sam3DetectCalls)
	}
	if ui.confirmDialog == nil {
		t.Fatal("expected download confirmation modal when AutoDetect runs with missing assets")
	}
}

func TestSAM3SettingsAccordionAutoclose(t *testing.T) {
	sb := newStubBackend()
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "sam3-acc.png", 400, 200)
	ui.handleModeSwitch("sam3")
	ui.loadFile(scan, false)

	// Settings accordion starts open before detection.
	if !ui.State().SAM3SettingsOpen {
		t.Fatal("expected SAM3 settings accordion open initially")
	}
	renderTestFrame(ui, 1200, 800)

	// 0 detections: stays open so the user can adjust prompts/confidence.
	sb.sam3DetectResult = &SAM3DetectResult{Objects: nil, Message: "No objects found"}
	ui.SAM3Detect()
	if !ui.State().SAM3SettingsOpen {
		t.Fatal("expected SAM3 settings accordion to stay open when 0 objects are found")
	}

	// >= 1 detections: autocloses after detection.
	sb.sam3DetectResult = &SAM3DetectResult{Objects: makeSAM3TestObjects(2), Message: "Found 2 objects"}
	ui.SAM3Detect()
	if ui.State().SAM3SettingsOpen {
		t.Fatal("expected SAM3 settings accordion to autoclose after detecting objects")
	}
	ui.sam3PickerOpen = false
	renderTestFrame(ui, 1200, 800)

	// Second reset (clearing detections) re-opens settings for a fresh detect.
	ui.handleResetAction()
	if !ui.State().SAM3SettingsOpen {
		t.Fatal("expected SAM3 settings accordion to re-open after clearing detections")
	}

	// Single-object detection also autocloses settings; loading a new scan re-opens it.
	sb.sam3DetectResult = &SAM3DetectResult{Objects: makeSAM3TestObjects(1), Message: "Found 1 object"}
	ui.SAM3Detect()
	if ui.State().SAM3SettingsOpen {
		t.Fatal("expected SAM3 settings accordion to autoclose after single-object detection")
	}
	scan2 := writeTestScanPNG(t, "sam3-acc-2.png", 400, 200)
	ui.unsavedChanges = false
	ui.loadFile(scan2, false)
	if !ui.State().SAM3SettingsOpen {
		t.Fatal("expected SAM3 settings accordion to re-open on new image load")
	}
}

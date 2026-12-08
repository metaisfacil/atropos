package ui

import (
	"image"
	"sync"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

func TestNonDiscLevelsSlidersPreservedWhenTogglingSelectionWithoutSelectionEdits(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "levels-sel-sync.png", 200, 160)
	ui.handleModeSwitch("normal")
	ui.loadFile(scan, false)
	ui.handleSkipCrop()

	// Apply whole-image Levels (30, 220).
	ui.handleLevelsCommit(30, 220)
	if ui.blackPoint != 30 || ui.whitePoint != 220 {
		t.Fatalf("after whole-image Levels: got (%d,%d), want (30,220)", ui.blackPoint, ui.whitePoint)
	}

	// Toggle Adjustment Selection ON, draw rect, then clear via Ctrl+D WITHOUT editing the selection.
	ui.adjustmentSelectionActive = true
	ui.adjustmentRect = &rectI{X1: 10, Y1: 10, X2: 80, Y2: 80}
	ui.blackPoint = 0
	ui.whitePoint = 255

	ui.handleEditorKeyDown(key.Event{Name: "D", Modifiers: key.ModShortcut, State: key.Press})
	if ui.adjustmentRect != nil {
		t.Fatal("expected Ctrl+D to clear adjustmentRect")
	}
	if ui.blackPoint != 30 || ui.whitePoint != 220 {
		t.Fatalf("clearing unedited selection desynced whole-image sliders: got (%d,%d), want (30,220)", ui.blackPoint, ui.whitePoint)
	}

	// Now draw a selection AND apply Levels inside it; clearing afterwards MUST reset to (0,255).
	ui.adjustmentSelectionActive = true
	ui.adjustmentRect = &rectI{X1: 10, Y1: 10, X2: 80, Y2: 80}
	ui.handleLevelsCommit(50, 200)
	ui.handleEditorKeyDown(key.Event{Name: "D", Modifiers: key.ModShortcut, State: key.Press})
	if ui.blackPoint != 0 || ui.whitePoint != 255 {
		t.Fatalf("clearing selection after selection Levels: got (%d,%d), want (0,255)", ui.blackPoint, ui.whitePoint)
	}
}

func TestClickToClearSelectionAndDiscSelectionOpsResetLevels(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "disc-sel-levels.png", 240, 240)
	ui.handleModeSwitch("disc")
	ui.loadFile(scan, false)
	ui.applyDrawDisc(120, 120, 80)

	// Whole-disc levels (25, 235).
	ui.handleLevelsCommit(25, 235)
	if ui.discBlackPoint != 25 || ui.discWhitePoint != 235 {
		t.Fatalf("disc whole levels = (%d,%d), want (25,235)", ui.discBlackPoint, ui.discWhitePoint)
	}

	// Activate selection rect and click outside image -> must restore whole-disc sliders (25,235).
	ui.adjustmentSelectionActive = true
	ui.adjustmentRect = &rectI{X1: 10, Y1: 10, X2: 60, Y2: 60}
	ui.blackPoint = 0
	ui.whitePoint = 255

	info := viewportLayoutInfo{
		ViewportW:   400,
		ViewportH:   400,
		StageX:      100,
		StageY:      100,
		StageWidth:  160,
		StageHeight: 160,
		StageDims:   ui.realImageDims,
	}
	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(400, 400)),
	}
	ui.handleCanvasPointer(gtx, info, pointer.Event{
		Kind:     pointer.Press,
		Source:   pointer.Mouse,
		Buttons:  pointer.ButtonPrimary,
		Position: f32.Pt(10, 10), // outside stage [100..260]
	})
	if ui.adjustmentRect != nil {
		t.Fatal("expected click outside image to clear adjustmentRect")
	}
	if ui.blackPoint != 25 || ui.whitePoint != 235 {
		t.Fatalf("click outside image failed to restore disc whole levels: got (%d,%d), want (25,235)", ui.blackPoint, ui.whitePoint)
	}

	// Draw selection, apply selection Levels, then run Descreen, DustRemoval, and Touch-up in Disc mode:
	// each must reset selection sliders to (0,255) so next drag does not double-stack.
	ui.adjustmentRect = &rectI{X1: 10, Y1: 10, X2: 60, Y2: 60}
	ui.handleLevelsCommit(40, 210)
	if ui.blackPoint != 40 || ui.whitePoint != 210 {
		t.Fatalf("selection levels = (%d,%d), want (40,210)", ui.blackPoint, ui.whitePoint)
	}
	ui.handleDescreen()
	if ui.blackPoint != 0 || ui.whitePoint != 255 {
		t.Fatalf("disc selection Descreen did not reset selection sliders: got (%d,%d)", ui.blackPoint, ui.whitePoint)
	}

	ui.handleLevelsCommit(45, 205)
	ui.onTouchupDone(touchUpDoneEvent{RequestID: ui.activeTouchupReqID, Preview: ui.preview})
	if ui.blackPoint != 0 || ui.whitePoint != 255 {
		t.Fatalf("disc selection Touch-up did not reset selection sliders: got (%d,%d)", ui.blackPoint, ui.whitePoint)
	}
}

type gatedOpenDialogBackend struct {
	*stubBackend
	mu        sync.Mutex
	openCalls int
	entered   chan struct{}
	release   chan struct{}
	retPath   string
}

func (b *gatedOpenDialogBackend) OpenImageDialog() (string, error) {
	b.mu.Lock()
	b.openCalls++
	entered := b.entered
	release := b.release
	ret := b.retPath
	b.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		<-release
	}
	return ret, nil
}

func TestHandleLoadImageGuardsDuplicateDialogs(t *testing.T) {
	sb := newStubBackend()
	scan := writeTestScanPNG(t, "open-guard.png", 160, 120)
	gb := &gatedOpenDialogBackend{
		stubBackend: sb,
		entered:     make(chan struct{}, 4),
		release:     make(chan struct{}),
		retPath:     scan,
	}
	ui := NewEditorUI(gb, nil, Config{AppVersion: "test"})
	ui.syncJobs = false

	ui.handleLoadImage()
	if !ui.openingLoadDialog || !ui.isBusy() {
		t.Fatalf("expected openingLoadDialog=true and isBusy()=true while OpenImageDialog is open")
	}
	select {
	case <-gb.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OpenImageDialog")
	}

	// Second Ctrl+O / handleLoadImage and direct loadFile must be ignored while busy.
	ui.handleLoadImage()
	ui.loadFile(scan, false)

	close(gb.release)
	barrier := make(chan struct{})
	ui.runBackend(func() { close(barrier) })
	select {
	case <-barrier:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for backend barrier")
	}
	ui.drainUIQueue()

	gb.mu.Lock()
	calls := gb.openCalls
	gb.mu.Unlock()
	if calls != 1 {
		t.Fatalf("OpenImageDialog called %d times, want 1", calls)
	}
	if ui.openingLoadDialog {
		t.Fatal("expected openingLoadDialog cleared after OpenImageDialog returned")
	}
}

type gatedLineBackend struct {
	*stubBackend
	mu        sync.Mutex
	addCalls  int
	gateOn4th bool
	entered4  chan struct{}
	release4  chan struct{}
}

func (b *gatedLineBackend) AddLine(req LineAddRequest) (*ProcessResult, error) {
	b.mu.Lock()
	b.addCalls++
	n := b.addCalls
	gate := b.gateOn4th && n == 4
	entered := b.entered4
	release := b.release4
	b.mu.Unlock()
	if gate {
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		if release != nil {
			<-release
		}
	}
	return b.stubBackend.AddLine(req)
}

func TestApplyAddLineCapsAtFourAndSetsBusyImmediately(t *testing.T) {
	sb := newStubBackend()
	gb := &gatedLineBackend{
		stubBackend: sb,
		gateOn4th:   true,
		entered4:    make(chan struct{}, 1),
		release4:    make(chan struct{}),
	}
	ui := NewEditorUI(gb, nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.handleModeSwitch("line")
	scan := writeTestScanPNG(t, "line-cap.png", 300, 200)
	ui.loadFile(scan, false)

	ui.applyAddLine(image.Pt(10, 10), image.Pt(290, 10))
	ui.applyAddLine(image.Pt(290, 10), image.Pt(290, 190))
	ui.applyAddLine(image.Pt(290, 190), image.Pt(10, 190))

	// Switch to async so line #4 stays in flight while a 5th line is attempted.
	ui.syncJobs = false
	ui.applyAddLine(image.Pt(10, 190), image.Pt(10, 10))
	if !ui.loading || !ui.isBusy() {
		t.Fatal("expected line #4 to set loading=true immediately")
	}
	select {
	case <-gb.entered4:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for 4th AddLine")
	}

	// Attempt 5th line while 4th is in flight -> must be dropped.
	ui.applyAddLine(image.Pt(20, 20), image.Pt(280, 180))
	if len(ui.lines) != 4 {
		t.Fatalf("len(ui.lines) = %d, want 4", len(ui.lines))
	}

	close(gb.release4)
	barrier := make(chan struct{})
	ui.runBackend(func() { close(barrier) })
	select {
	case <-barrier:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for line #4 completion")
	}
	ui.drainUIQueue()
	// Drain ProcessLines queued from AddLine's postUI.
	barrier2 := make(chan struct{})
	ui.runBackend(func() { close(barrier2) })
	select {
	case <-barrier2:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ProcessLines completion")
	}
	ui.drainUIQueue()

	gb.mu.Lock()
	addCalls := gb.addCalls
	gb.mu.Unlock()
	if addCalls != 4 {
		t.Fatalf("AddLine called %d times, want 4", addCalls)
	}
	if !ui.linesProcessed || ui.loading {
		t.Fatalf("expected linesProcessed=true and loading=false, got linesProcessed=%v loading=%v", ui.linesProcessed, ui.loading)
	}
}

type resetSkipStubBackend struct {
	*stubBackend
	resetGate chan struct{}
}

func (b *resetSkipStubBackend) NormalCrop(req NormalCropRequest) (*ProcessResult, error) {
	return &ProcessResult{
		Preview: "/p/cropped",
		Width:   req.X2 - req.X1,
		Height:  req.Y2 - req.Y1,
	}, nil
}

func (b *resetSkipStubBackend) ResetNormal() (*ProcessResult, error) {
	if b.resetGate != nil {
		<-b.resetGate
	}
	return &ProcessResult{Preview: "/p/full", Width: 300, Height: 200}, nil
}

func (b *resetSkipStubBackend) SkipCrop() (*ProcessResult, error) {
	// Mirrors real App.SkipCrop(): returns empty Preview when uncropped.
	return &ProcessResult{Preview: "", Width: 300, Height: 200, Message: "Crop skipped"}, nil
}

func (b *resetSkipStubBackend) GetCleanPreview() (*ProcessResult, error) {
	return &ProcessResult{Preview: "/p/full", Width: 300, Height: 200}, nil
}

func TestResetFollowedImmediatelyBySkipCropUpdatesFullScanPreview(t *testing.T) {
	sb := newStubBackend()
	rb := &resetSkipStubBackend{
		stubBackend: sb,
		resetGate:   make(chan struct{}),
	}
	ui := NewEditorUI(rb, nil, Config{AppVersion: "test"})
	ui.syncJobs = true

	scan := writeTestScanPNG(t, "reset-skip.png", 300, 200)
	ui.handleModeSwitch("normal")
	ui.loadFile(scan, false)

	// Crop down to 100x80.
	ui.normalRect = &rectI{X1: 20, Y1: 20, X2: 120, Y2: 100}
	ui.handleNormalCrop()
	croppedPreview := ui.preview
	if ui.realImageDims != image.Pt(100, 80) || croppedPreview != "/p/cropped" {
		t.Fatalf("cropped state = %v %q, want 100x80 /p/cropped", ui.realImageDims, croppedPreview)
	}

	// Queue Reset asynchronously (blocked on resetGate), then immediately invoke
	// SkipCrop before Reset's postUI lands.
	ui.syncJobs = false
	ui.mainViewport.Zoom = 2.5
	ui.handleResetAction()
	ui.handleSkipCrop()
	close(rb.resetGate)

	barrier := make(chan struct{})
	ui.runBackend(func() { close(barrier) })
	select {
	case <-barrier:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Reset+SkipCrop barrier")
	}
	ui.drainUIQueue()

	if !ui.cropSkipped || ui.realImageDims != image.Pt(300, 200) {
		t.Fatalf("expected cropSkipped=true and full dims 300x200, got skipped=%v dims=%v", ui.cropSkipped, ui.realImageDims)
	}
	if ui.preview != "/p/full" {
		t.Fatalf("SkipCrop preview = %q, want /p/full (not stale %q)", ui.preview, croppedPreview)
	}
	if ui.mainViewport.Zoom != 1 {
		t.Fatalf("expected zoom reset to 1 after post-crop Reset->SkipCrop, got %v", ui.mainViewport.Zoom)
	}
}

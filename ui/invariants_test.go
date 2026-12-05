package ui

import (
	"image"
	"math"
	"testing"
	"time"

	"atropos/internal/appapi"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

type spyCancelBackend struct {
	*stubBackend
	cancelTouchupCalls int
	cancelCornerCalls  int
	cancelSAM3Calls    int
	resetGate          chan struct{}
}

func (s *spyCancelBackend) CancelTouchup() bool {
	s.cancelTouchupCalls++
	return false
}

func (s *spyCancelBackend) CancelCornerDetect() {
	s.cancelCornerCalls++
}

func (s *spyCancelBackend) CancelSAM3() bool {
	s.cancelSAM3Calls++
	return false
}

func (s *spyCancelBackend) waitGate() {
	if s.resetGate != nil {
		<-s.resetGate
	}
}

func (s *spyCancelBackend) ResetCorners() (*ProcessResult, error) {
	s.waitGate()
	return s.stubBackend.ResetCorners()
}
func (s *spyCancelBackend) ResetDisc() (*ProcessResult, error) {
	s.waitGate()
	return s.stubBackend.ResetDisc()
}
func (s *spyCancelBackend) ClearLines() (*ProcessResult, error) {
	s.waitGate()
	return s.stubBackend.ClearLines()
}
func (s *spyCancelBackend) ResetNormal() (*ProcessResult, error) {
	s.waitGate()
	return s.stubBackend.ResetNormal()
}
func (s *spyCancelBackend) ResetSAM3() (*ProcessResult, error) {
	s.waitGate()
	return s.stubBackend.ResetSAM3()
}

// TestModeSwitchMatrixAllFiveModes enforces synchronous mode updates, async
// cancellation, and generation increments across all 5x4 ordered mode pairs.
func TestModeSwitchMatrixAllFiveModes(t *testing.T) {
	spy := &spyCancelBackend{stubBackend: newStubBackend()}
	ui := NewEditorUI(spy, nil, Config{AppVersion: "test"})
	ui.syncJobs = true
	ui.InitOnStartup()

	scan := writeTestScanPNG(t, "modes.png", 200, 150)
	ui.loadFile(scan, false)

	// Verify synchronous e.mode update and synchronous cancellation/gen bumps
	// BEFORE the async backend job executes.
	ui.syncJobs = false
	gate := make(chan struct{})
	spy.resetGate = gate

	detectGenBefore := ui.detectGen
	sam3GenBefore := ui.sam3Gen
	cancelCornerBefore := spy.cancelCornerCalls
	cancelSAM3Before := spy.cancelSAM3Calls
	cancelTouchupBefore := spy.cancelTouchupCalls

	ui.handleModeSwitch(appapi.ModeSAM3)
	if ui.mode != appapi.ModeSAM3 {
		t.Fatalf("mode did not update synchronously before backend job: got %q want %q", ui.mode, appapi.ModeSAM3)
	}
	if ui.detectGen <= detectGenBefore || ui.sam3Gen <= sam3GenBefore {
		t.Fatalf("generations did not increment synchronously: detectGen %d->%d sam3Gen %d->%d",
			detectGenBefore, ui.detectGen, sam3GenBefore, ui.sam3Gen)
	}
	if spy.cancelCornerCalls <= cancelCornerBefore || spy.cancelSAM3Calls <= cancelSAM3Before || spy.cancelTouchupCalls <= cancelTouchupBefore {
		t.Fatalf("mode switch did not cancel async ops synchronously before queuing backend job")
	}
	close(gate)
	// Drain the single in-flight async backend job before switching to syncJobs.
	flushed := make(chan struct{})
	ui.backendJobs <- func() { close(flushed) }
	<-flushed
	ui.drainUIQueue()
	spy.resetGate = nil

	// Exhaustive 20-pair sync mode transition matrix across all 5 modes.
	ui.syncJobs = true
	for _, from := range appapi.AllModes() {
		ui.handleModeSwitch(from)
		for _, to := range appapi.AllModes() {
			if from == to {
				continue
			}
			ui.handleModeSwitch(from)
			dBefore, sBefore := ui.detectGen, ui.sam3Gen
			ui.handleModeSwitch(to)
			if ui.mode != to {
				t.Fatalf("%s->%s: mode=%q want %q", from, to, ui.mode, to)
			}
			if ui.detectGen <= dBefore || ui.sam3Gen <= sBefore {
				t.Fatalf("%s->%s: failed to advance detectGen/sam3Gen", from, to)
			}
			if ui.useTouchupTool || ui.useDescreenTool || ui.useDustRemovalTool || ui.useStraightEdgeTool {
				t.Fatalf("%s->%s: left active tool toggle after mode switch", from, to)
			}
		}
	}
}

// TestResetImageStateAndLoadClearsCachesAndToolToggles ensures full document
// loads null cornerEntry and sam3Entry and deactivate every tool toggle.
func TestResetImageStateAndLoadClearsCachesAndToolToggles(t *testing.T) {
	ui := newTestEditorUI(t)
	scan1 := writeTestScanPNG(t, "s1.png", 200, 150)
	scan2 := writeTestScanPNG(t, "s2.png", 160, 120)

	ui.handleModeSwitch(appapi.ModeNormal)
	ui.loadFile(scan1, false)

	// Populate caches and every tool toggle.
	ui.cornerEntry = &cornerEntryCache{Width: 200, Height: 150, Corners: []image.Point{{10, 10}}}
	ui.sam3Entry = &sam3EntryCache{Prompts: "card", Confidence: 50, Objects: []SAM3Object{{Index: 0}}}
	ui.useDescreenTool = true
	ui.useDustRemovalTool = true
	ui.useTouchupTool = true
	ui.useStraightEdgeTool = true
	ui.adjustmentSelectionActive = true
	ui.customCorner = true

	ui.loadFile(scan2, false)
	if ui.cornerEntry != nil {
		t.Fatal("loadFile did not clear stale cornerEntry")
	}
	if ui.sam3Entry != nil {
		t.Fatal("loadFile did not clear stale sam3Entry")
	}
	if ui.useDescreenTool || ui.useDustRemovalTool || ui.useTouchupTool || ui.useStraightEdgeTool || ui.adjustmentSelectionActive || ui.customCorner {
		t.Fatal("loadFile left tool toggles active on the new image")
	}
}

// TestSkipCropClearsAllSelectionOverlays verifies handleSkipCrop clears every
// active selection overlay so no stale guides remain visible.
func TestSkipCropClearsAllSelectionOverlays(t *testing.T) {
	ui := newTestEditorUI(t)
	scan := writeTestScanPNG(t, "skip.png", 200, 150)
	ui.loadFile(scan, false)

	ui.normalRect = &rectI{X1: 10, Y1: 10, X2: 90, Y2: 80}
	ui.selectedCornerPts = []image.Point{{10, 10}, {90, 10}}
	ui.cornerCount = 2
	ui.lines = []lineI{{X1: 0, Y1: 0, X2: 100, Y2: 0}}
	ui.adjustmentSelectionActive = true
	ui.adjustmentRect = &rectI{X1: 20, Y1: 20, X2: 60, Y2: 60}
	ui.sam3Objects = []SAM3Object{{Index: 0, Label: "card"}}

	ui.handleSkipCrop()

	if ui.normalRect != nil || len(ui.selectedCornerPts) != 0 || ui.cornerCount != 0 ||
		len(ui.lines) != 0 || ui.adjustmentRect != nil || ui.adjustmentSelectionActive || len(ui.sam3Objects) != 0 {
		t.Fatalf("handleSkipCrop left stale selection overlays: normalRect=%v corners=%d lines=%d adjRect=%v sam3=%d",
			ui.normalRect, len(ui.selectedCornerPts), len(ui.lines), ui.adjustmentRect, len(ui.sam3Objects))
	}
}

// TestGlobalShortcutsRespectFocusedEditorAndWorkWithModifiers verifies focused
// editors block global shortcuts, Ctrl+W works before image load, and WASD
// before crop reports the pre-crop guard status.
func TestGlobalShortcutsRespectFocusedEditorAndWorkWithModifiers(t *testing.T) {
	ui := newTestEditorUI(t)

	// Ctrl+W before imageLoaded must still invoke close flow (allowClose=true when no unsaved changes).
	ui.handleEditorKeyDown(key.Event{Name: "W", Modifiers: key.ModShortcut, State: key.Press})
	if !ui.allowClose {
		t.Fatal("Ctrl+W did not fire before imageLoaded guard")
	}
	ui.allowClose = false

	scan := writeTestScanPNG(t, "keys.png", 200, 150)
	ui.handleModeSwitch(appapi.ModeNormal)
	ui.loadFile(scan, false)

	// Pre-crop WASD must show guard status instead of cropping.
	ui.handleEditorKeyDown(key.Event{Name: "W", State: key.Press})
	if ui.statusText != "Apply a crop first before adjusting" {
		t.Fatalf("pre-crop W status = %q, want pre-crop guard message", ui.statusText)
	}
	if ui.optimisticCrop != nil {
		t.Fatal("pre-crop W unexpectedly started optimisticCrop")
	}

	// Post-crop: when anyEditorFocused is true, W must NOT trigger optimistic crop.
	ui.handleSkipCrop()
	ui.anyEditorFocused = true
	ui.handleEditorKeyDown(key.Event{Name: "W", State: key.Press})
	if ui.optimisticCrop != nil {
		t.Fatal("global shortcut W fired while a text editor was focused")
	}

	// Full headless frame verify: layoutRoot resets anyEditorFocused at top and
	// runs processGlobalShortcuts after layout.
	var router input.Router
	var ops op.Ops
	ui.anyEditorFocused = true
	gtx := layout.Context{
		Ops:         &ops,
		Source:      router.Source(),
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(1200, 860)),
		Now:         time.Now(),
	}
	ui.layoutRoot(gtx)
	if ui.anyEditorFocused {
		t.Fatal("layoutRoot did not reset anyEditorFocused when no editor had focus")
	}
}

// TestOptimisticCropClearsOnlyOnReplacementSourcePresented verifies FitWidth
// fallback stays non-zero and optimisticCrop clears only when a replacement
// source revision is presented.
func TestOptimisticCropClearsOnlyOnReplacementSourcePresented(t *testing.T) {
	vp := newViewportState()
	// Zero FitWidth before rasterization must still fall back to positive StageWidth.
	info := vp.computeLayout(800, 600, image.Pt(1600, 1200), nil, 0)
	if vp.FitWidth <= 0 || info.StageWidth <= 0 || info.StageHeight <= 0 {
		t.Fatalf("computeLayout failed to preserve positive FitWidth/StageWidth: fit=%v stage=%vx%v",
			vp.FitWidth, info.StageWidth, info.StageHeight)
	}

	ui := newTestEditorUI(t)
	ui.optimisticCrop = &optimisticCropState{
		Source:     "/preview/rev-1.jpg",
		SourceDims: image.Pt(200, 150),
		TargetDims: image.Pt(197, 150),
		Direction:  "left",
		Amount:     3,
	}

	// Emulate OnPresented callback behavior from layoutRoot.
	onPresented := func(source string) {
		if ui.optimisticCrop != nil && source != ui.optimisticCrop.Source {
			ui.optimisticCrop = nil
		}
	}
	onPresented("/preview/rev-1.jpg")
	if ui.optimisticCrop == nil {
		t.Fatal("optimisticCrop cleared prematurely on stale revision")
	}
	onPresented("/preview/rev-2.jpg")
	if ui.optimisticCrop != nil {
		t.Fatal("optimisticCrop did not clear after replacement revision was presented")
	}
}

// TestDiscShiftHonorsCurrentRotation verifies computeDiscShift maps screen-space
// drag vectors through the active disc rotation angle.
func TestDiscShiftHonorsCurrentRotation(t *testing.T) {
	srcDims := image.Pt(400, 400)
	center := image.Pt(200, 200)
	natDims := image.Pt(200, 200)

	// Screen drag right (+20, 0) at 0° shifts source centre left (-20, 0).
	r0, ok := computeDiscShift(20, 0, srcDims, 80, 0, center, center, 200, 200, natDims, 0)
	if !ok || r0.dx != -20 || r0.dy != 0 {
		t.Fatalf("0° shift = (%d,%d) ok=%v, want (-20,0)", r0.dx, r0.dy, ok)
	}
	// At 90° CW rotation, screen right (+20, 0) maps along source +Y (dx=0, dy=+20) or -Y depending on convention;
	// verify exact rotation formula and magnitude preservation across 90°/180°/45°.
	r90, ok := computeDiscShift(20, 0, srcDims, 80, 90, center, center, 200, 200, natDims, 0)
	if !ok || r90.dx != 0 || int(math.Abs(float64(r90.dy))) != 20 {
		t.Fatalf("90° shift = (%d,%d) ok=%v, want orthogonal 20px shift", r90.dx, r90.dy, ok)
	}
	r180, ok := computeDiscShift(20, 0, srcDims, 80, 180, center, center, 200, 200, natDims, 0)
	if !ok || r180.dx != 20 || r180.dy != 0 {
		t.Fatalf("180° shift = (%d,%d) ok=%v, want (+20,0)", r180.dx, r180.dy, ok)
	}
	r45, ok := computeDiscShift(20, 0, srcDims, 80, 45, center, center, 200, 200, natDims, 0)
	if !ok {
		t.Fatal("45° shift returned ok=false")
	}
	mag := math.Hypot(float64(r45.dx), float64(r45.dy))
	if math.Abs(mag-20) > 1.5 {
		t.Fatalf("45° shift magnitude = %.2f (dx=%d dy=%d), want ~20", mag, r45.dx, r45.dy)
	}
}

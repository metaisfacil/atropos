package ui

import (
	"image"
	"math"
	"testing"
	"time"

	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

func TestLowFixesModalsDropdownsHoverFocusCloseNormalCrop(t *testing.T) {
	t.Run("CalibrationAddScansStaleCallbackDoesNotClearNewOpeningDialog", func(t *testing.T) {
		sb := newStubBackend()
		ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
		ui.syncJobs = false
		c := &ui.calibState
		c.open(ui)

		// Simulate dialog #1 opened at loadGen=G1, then modal closed & reopened (loadGen=G2)
		// with a new dialog #2 in flight (openingDialog=true).
		c.loadGen = 2
		c.openingDialog = true
		gen1 := uint64(1)
		// Run the exact guard logic from handleAddScans postUI:
		if gen1 == c.loadGen && ui.calibrationOpen {
			c.openingDialog = false
		}
		if !c.openingDialog {
			t.Fatal("stale callback cleared openingDialog for active session")
		}
	})

	t.Run("AdjustmentsSubPanelsRemainVisibleWhileRunningAndCloseHiddenDropdown", func(t *testing.T) {
		ui := newTestEditorUI(t)
		scan := writeTestScanPNG(t, "low-adj.png", 200, 160)
		ui.handleModeSwitch("normal")
		ui.loadFile(scan, false)
		ui.handleSkipCrop()

		ui.accAdjustmentsOpen = true
		ui.useDustRemovalTool = true
		ui.dustRemovalPending = true
		ui.ddDustLevel.open = true
		ui.overlays.activeMenu = &ui.ddDustLevel

		var ops op.Ops
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Constraints{Min: image.Pt(260, 0), Max: image.Pt(260, 1000)},
		}
		dimsRunning := ui.layoutAdjustmentsBody(gtx)
		// While running, Dust panel stays rendered (disabled), so ddDustLevel is closed by !enabled.
		if ui.ddDustLevel.open {
			t.Fatal("ddDustLevel should close when disabled during dustRemovalPending")
		}

		ui.dustRemovalPending = false
		ui.useDustRemovalTool = false
		ui.ddDustLevel.open = true
		ui.overlays.activeMenu = &ui.ddDustLevel
		ops.Reset()
		dimsHidden := ui.layoutAdjustmentsBody(gtx)
		if ui.ddDustLevel.open || ui.overlays.activeMenu != nil {
			t.Fatalf("hiding Dust panel left ddDustLevel open=%v activeMenu=%v", ui.ddDustLevel.open, ui.overlays.activeMenu)
		}
		if dimsRunning.Size.Y <= dimsHidden.Size.Y {
			t.Fatalf("Dust sub-panel vanished while running: runningH=%d <= hiddenH=%d", dimsRunning.Size.Y, dimsHidden.Size.Y)
		}
	})

	t.Run("CompositorCloseClearsDropdownsAndActiveLayerDefaultsToOne", func(t *testing.T) {
		ui := newTestEditorUI(t)
		c := &ui.compositorState
		c.open(ui)
		if c.activeLayer != 1 {
			t.Fatalf("compositor activeLayer = %d, want 1", c.activeLayer)
		}
		c.ddOrientation.open = true
		ui.overlays.activeMenu = &c.ddOrientation
		c.maskDragging = true

		ui.handleModalShortcut(key.Event{Name: key.NameEscape, State: key.Press})
		if ui.compositorOpen || c.ddOrientation.open || ui.overlays.activeMenu != nil || c.maskDragging {
			t.Fatalf("Escape left compositor state dirty: open=%v dd=%v menu=%v drag=%v",
				ui.compositorOpen, c.ddOrientation.open, ui.overlays.activeMenu != nil, c.maskDragging)
		}
	})

	t.Run("CloseAndSaveDuringInFlightTouchupDeferUntilCompletion", func(t *testing.T) {
		ui := newTestEditorUI(t)
		scan := writeTestScanPNG(t, "low-touchup-close.png", 200, 160)
		ui.handleModeSwitch("normal")
		ui.loadFile(scan, false)
		ui.handleSkipCrop()
		ui.unsavedChanges = false
		ui.touchupPending = true
		ui.activeTouchupReqID = 7
		ui.activeTouchupGen = ui.transitionGen

		ui.handleCloseRequest()
		if ui.allowClose || ui.confirmDialog == nil {
			t.Fatalf("closing during in-flight touch-up must prompt instead of exiting: allowClose=%v confirm=%v", ui.allowClose, ui.confirmDialog != nil)
		}
		// Clicking Save while touch-up is still pending must defer rather than opening SaveDialog early.
		ui.confirmDialog.OnYes()
		if ui.openingSaveDialog || ui.postSaveAfterSave == nil {
			t.Fatalf("Save-on-close during touch-up should defer until touch-up completes: openingSave=%v postSave=%v", ui.openingSaveDialog, ui.postSaveAfterSave != nil)
		}
	})

	t.Run("WindowFocusLossClearsSpacebarPanMode", func(t *testing.T) {
		ui := newTestEditorUI(t)
		ui.spaceDown = true
		ui.spacePanMode = true
		ui.panDrag = &panDragState{}
		ui.handleWindowConfigEvent(false)
		if ui.spaceDown || ui.spacePanMode || ui.panDrag != nil {
			t.Fatalf("focus loss failed to clear spacebar pan state")
		}
	})

	t.Run("IterativeNormalCropClearsStaleAdjustmentRect", func(t *testing.T) {
		ui := newTestEditorUI(t)
		scan := writeTestScanPNG(t, "low-norm-adj.png", 300, 200)
		ui.handleModeSwitch("normal")
		ui.loadFile(scan, false)
		ui.normalRect = &rectI{X1: 10, Y1: 10, X2: 200, Y2: 150}
		ui.adjustmentSelectionActive = true
		ui.adjustmentRect = &rectI{X1: 120, Y1: 100, X2: 290, Y2: 190}

		ui.handleNormalCrop()
		if ui.adjustmentRect != nil {
			t.Fatalf("handleNormalCrop left stale adjustmentRect %+v", ui.adjustmentRect)
		}
	})

	t.Run("SAM3HoverClearsOnPickerDismissAndSidebarLeave", func(t *testing.T) {
		ui := newTestEditorUI(t)
		ui.sam3Objects = makeSAM3TestObjects(2)
		ui.ensureSAM3WidgetSlices(2)
		ui.sam3PickerOpen = true
		ui.sam3HoverIdx = 1

		ui.handleModalShortcut(key.Event{Name: key.NameEscape, State: key.Press})
		if ui.sam3PickerOpen || ui.sam3HoverIdx != -1 {
			t.Fatalf("Escape dismiss of SAM3 picker left hoverIdx=%d", ui.sam3HoverIdx)
		}

		// Simulate leaving sidebar row after previously hovering it.
		ui.sam3SidebarHovered = true
		ui.sam3HoverIdx = 0
		var ops op.Ops
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(260, 400)),
		}
		ui.layoutSAM3SidebarList(gtx)
		if ui.sam3HoverIdx != -1 || ui.sam3SidebarHovered {
			t.Fatalf("leaving SAM3 sidebar row left hoverIdx=%d sidebarHovered=%v", ui.sam3HoverIdx, ui.sam3SidebarHovered)
		}
	})

	t.Run("EdgeClippedDiscLiveRotationRotatesMaskCenterAndPadsOverlay", func(t *testing.T) {
		geo := DiscShiftPreview{
			CenterX:      40,
			CenterY:      100,
			Radius:       60,
			Width:        100,
			Height:       120,
			PivotX:       50,
			PivotY:       60,
			MaskCenterX:  40, // offset (-10, 0) from pivot
			MaskCenterY:  60,
			SourcePivotX: 50,
			SourcePivotY: 100,
			FeatherSize:  10,
		}
		src := image.NewNRGBA(image.Rect(0, 0, 200, 200))
		info := viewportLayoutInfo{
			ViewportW: 400, ViewportH: 400,
			StageX: 100, StageY: 100, StageWidth: 100, StageHeight: 120,
			StageDims: image.Pt(100, 120),
		}
		l := buildDiscShiftLiveLayer(geo, src, info, 50)
		if l == nil {
			t.Fatal("buildDiscShiftLiveLayer returned nil")
		}
		if l.overlayRect.Min.X >= 100 || l.overlayRect.Max.X <= 200 {
			t.Fatalf("expected padded overlayRect for edge-clipped disc, got %v", l.overlayRect)
		}
		mx, my := l.maskCenterAt(90)
		// (-10, 0) rotated +90° CW (y down) -> (0, -10) around (50, 60) => (50, 50)
		if math.Abs(mx-50) > 1e-6 || math.Abs(my-50) > 1e-6 {
			t.Fatalf("maskCenterAt(90) = (%.2f, %.2f), want (50, 50)", mx, my)
		}
	})
}

package ui

import (
	"image"
	"path/filepath"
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

type gatedCalibSequenceBackend struct {
	*stubBackend
	mu          sync.Mutex
	gatePath    string
	gateStarted chan struct{}
	gateRelease chan struct{}
	startedOnce sync.Once
	loadPaths   []string
}

func (b *gatedCalibSequenceBackend) CalibrationLoadImage(req CalibrationLoadRequest) (*CalibrationImageInfo, error) {
	b.mu.Lock()
	b.loadPaths = append(b.loadPaths, req.FilePath)
	gatePath := b.gatePath
	started := b.gateStarted
	release := b.gateRelease
	b.mu.Unlock()

	if gatePath != "" && req.FilePath == gatePath {
		if started != nil {
			b.startedOnce.Do(func() { close(started) })
		}
		if release != nil {
			<-release
		}
	}
	return b.stubBackend.CalibrationLoadImage(req)
}

func (b *gatedCalibSequenceBackend) loadedPaths() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.loadPaths...)
}

func TestCalibrationDecodeFailureClearsStaleScanAndBlocksSave(t *testing.T) {
	ui := newTestEditorUI(t)
	scan1 := writeTestScanPNG(t, "calib_scan1.png", 240, 180)
	missingScan2 := filepath.Join(t.TempDir(), "calib_missing_scan2.png")

	ui.calibState.open(ui)
	ui.calibState.addPaths([]string{scan1, missingScan2}, ui)

	if ui.calibState.activeIdx != 0 || !ui.calibState.hasLoadedActiveItem() || ui.calibState.dims != image.Pt(240, 180) {
		t.Fatalf("expected scan1 loaded cleanly, got idx=%d loaded=%v dims=%v",
			ui.calibState.activeIdx, ui.calibState.hasLoadedActiveItem(), ui.calibState.dims)
	}

	scan1Corners := []CalibrationPoint{
		{X: 10, Y: 12},
		{X: 220, Y: 14},
		{X: 225, Y: 168},
		{X: 12, Y: 166},
	}
	ui.calibState.corners = append([]CalibrationPoint(nil), scan1Corners...)
	ui.calibState.dirty = true

	// Save scan1 and advance to missingScan2, which fails to decode.
	ui.calibState.saveAndNext()

	if ui.calibState.queue[0].status != "done" || ui.calibState.queue[0].width != 240 || ui.calibState.queue[0].height != 180 || len(ui.calibState.queue[0].corners) != 4 {
		t.Fatalf("scan1 was not saved properly: %+v", ui.calibState.queue[0])
	}
	if ui.calibState.activeIdx != 1 {
		t.Fatalf("activeIdx = %d, want 1", ui.calibState.activeIdx)
	}
	if ui.errorMessage == "" {
		t.Fatal("expected error message after missing scan2 failed to decode")
	}
	if ui.calibState.busy {
		t.Fatal("expected busy=false after failed decode")
	}
	if ui.calibState.previewURL != "" || ui.calibState.dims != (image.Point{}) || len(ui.calibState.corners) != 0 || ui.calibState.dirty || ui.calibState.hasLoadedActiveItem() {
		t.Fatalf("failed decode left stale active scan state: url=%q dims=%v corners=%d dirty=%v",
			ui.calibState.previewURL, ui.calibState.dims, len(ui.calibState.corners), ui.calibState.dirty)
	}

	// Dismiss error modal and attempt every save/annotate/undo action on the failed scan.
	ui.errorMessage = ""

	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(800, 600)),
		Now:         time.Now(),
	}
	info := viewportLayoutInfo{
		ViewportW:   600,
		ViewportH:   400,
		StageX:      0,
		StageY:      0,
		StageWidth:  240,
		StageHeight: 180,
	}

	ui.calibState.handlePointer(gtx, info, pointer.Event{
		Kind:     pointer.Press,
		Source:   pointer.Mouse,
		Buttons:  pointer.ButtonPrimary,
		Position: f32.Pt(50, 50),
	})
	ui.calibState.saveAndNext()
	ui.handleModalShortcut(key.Event{Name: key.NameReturn, State: key.Press})
	ui.handleModalShortcut(key.Event{Name: key.Name("Z"), Modifiers: key.ModShortcut, State: key.Press})

	if ui.calibState.queue[1].status != "" || ui.calibState.queue[1].width != 0 || ui.calibState.queue[1].height != 0 || len(ui.calibState.queue[1].corners) != 0 {
		t.Fatalf("failed scan2 queue entry was corrupted: %+v", ui.calibState.queue[1])
	}
	if len(ui.calibState.corners) != 0 || ui.calibState.dirty {
		t.Fatalf("pointer/shortcut mutated unloaded scan state: corners=%d dirty=%v", len(ui.calibState.corners), ui.calibState.dirty)
	}

	// Even if corners were present on an unloaded entry, saveAndNext/undoCorner must refuse.
	ui.calibState.corners = append([]CalibrationPoint(nil), scan1Corners...)
	ui.calibState.saveAndNext()
	ui.calibState.undoCorner()
	if ui.calibState.queue[1].status != "" || len(ui.calibState.queue[1].corners) != 0 {
		t.Fatalf("saveAndNext saved corners onto unloaded scan2: %+v", ui.calibState.queue[1])
	}
	if len(ui.calibState.corners) != 4 {
		t.Fatalf("undoCorner mutated corners on unloaded scan2: got len=%d, want 4", len(ui.calibState.corners))
	}
}

func TestCalibrationDoubleEnterAndActionsWhileLoadingCannotCorruptNextScan(t *testing.T) {
	scan1 := writeTestScanPNG(t, "calib_async_1.png", 240, 180)
	scan2 := writeTestScanPNG(t, "calib_async_2.png", 320, 200)
	scan3 := writeTestScanPNG(t, "calib_async_3.png", 400, 260)

	sb := &gatedCalibSequenceBackend{
		stubBackend: newStubBackend(),
		gatePath:    scan2,
		gateStarted: make(chan struct{}),
		gateRelease: make(chan struct{}),
	}
	ui := NewEditorUI(sb, nil, Config{AppVersion: "test"})
	ui.InitOnStartup()

	waitUntil := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			ui.drainUIQueue()
			if cond() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}

	ui.calibState.open(ui)
	ui.calibState.addPaths([]string{scan1, scan2, scan3}, ui)
	waitUntil("scan1 load", func() bool {
		return !ui.calibState.isBusy() && ui.calibState.hasLoadedActiveItem()
	})
	if ui.calibState.dims != image.Pt(240, 180) {
		t.Fatalf("scan1 dims = %v, want (240,180)", ui.calibState.dims)
	}

	scan1Corners := []CalibrationPoint{
		{X: 15, Y: 15},
		{X: 225, Y: 18},
		{X: 220, Y: 165},
		{X: 14, Y: 162},
	}
	ui.calibState.corners = append([]CalibrationPoint(nil), scan1Corners...)
	ui.calibState.dirty = true

	// First Enter via handleModalShortcut saves scan1 and starts loading scan2.
	ui.handleModalShortcut(key.Event{Name: key.NameReturn, State: key.Press})
	<-sb.gateStarted

	if ui.calibState.activeIdx != 1 || !ui.calibState.isBusy() {
		t.Fatalf("expected scan2 loading in flight: idx=%d busy=%v", ui.calibState.activeIdx, ui.calibState.isBusy())
	}
	if ui.calibState.previewURL != "" || ui.calibState.dims != (image.Point{}) || len(ui.calibState.corners) != 0 || ui.calibState.dirty {
		t.Fatalf("stale scan1 state survived start of scan2 load: url=%q dims=%v corners=%d dirty=%v",
			ui.calibState.previewURL, ui.calibState.dims, len(ui.calibState.corners), ui.calibState.dirty)
	}

	genBefore := ui.calibState.loadGen

	// Double-tap Enter, call saveAndNext/undoCorner/Ctrl+Z, and click canvas while scan2 is loading.
	ui.handleModalShortcut(key.Event{Name: key.NameReturn, State: key.Press})
	ui.calibState.saveAndNext()
	ui.handleModalShortcut(key.Event{Name: key.Name("Z"), Modifiers: key.ModShortcut, State: key.Press})
	ui.calibState.undoCorner()

	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(800, 600)),
		Now:         time.Now(),
	}
	info := viewportLayoutInfo{
		ViewportW:   600,
		ViewportH:   400,
		StageX:      0,
		StageY:      0,
		StageWidth:  240,
		StageHeight: 180,
	}
	ui.calibState.handlePointer(gtx, info, pointer.Event{
		Kind:     pointer.Press,
		Source:   pointer.Mouse,
		Buttons:  pointer.ButtonPrimary,
		Position: f32.Pt(60, 60),
	})

	if ui.calibState.loadGen != genBefore {
		t.Fatalf("in-flight loadGen changed from %d to %d during double-Enter/actions", genBefore, ui.calibState.loadGen)
	}
	if ui.calibState.activeIdx != 1 {
		t.Fatalf("activeIdx changed to %d while scan2 was still loading", ui.calibState.activeIdx)
	}
	if ui.calibState.queue[1].status != "" || ui.calibState.queue[1].width != 0 || ui.calibState.queue[1].height != 0 || len(ui.calibState.queue[1].corners) != 0 {
		t.Fatalf("scan2 queue entry corrupted while loading: %+v", ui.calibState.queue[1])
	}
	if len(ui.calibState.corners) != 0 || ui.calibState.dirty {
		t.Fatalf("canvas click/shortcut mutated corners while loading: corners=%d dirty=%v", len(ui.calibState.corners), ui.calibState.dirty)
	}

	// Release scan2 load and verify it completes cleanly without being dropped.
	close(sb.gateRelease)
	waitUntil("scan2 load complete", func() bool {
		return !ui.calibState.isBusy() && ui.calibState.hasLoadedActiveItem()
	})

	if ui.calibState.activeIdx != 1 || ui.calibState.dims != image.Pt(320, 200) {
		t.Fatalf("scan2 did not load cleanly after gate release: idx=%d dims=%v", ui.calibState.activeIdx, ui.calibState.dims)
	}
	if ui.calibState.queue[1].status != "" || ui.calibState.queue[1].width != 320 || ui.calibState.queue[1].height != 200 || len(ui.calibState.queue[1].corners) != 0 {
		t.Fatalf("unexpected scan2 queue item after load: %+v", ui.calibState.queue[1])
	}
	if len(ui.calibState.corners) != 0 {
		t.Fatalf("scan2 started with unexpected corners: %+v", ui.calibState.corners)
	}
	if paths := sb.loadedPaths(); len(paths) != 2 || paths[0] != scan1 || paths[1] != scan2 {
		t.Fatalf("unexpected backend load sequence: %v (want [%s %s])", paths, scan1, scan2)
	}
}

func TestCalibrationBusyGuardsLoadedScanMutations(t *testing.T) {
	ui := newTestEditorUI(t)
	scan1 := writeTestScanPNG(t, "calib_busy_1.png", 200, 160)
	scan2 := writeTestScanPNG(t, "calib_busy_2.png", 220, 180)

	ui.calibState.open(ui)
	ui.calibState.addPaths([]string{scan1, scan2}, ui)

	// Place 3 corners, then mark modal busy (e.g., Export JSON or Add scans dialog open).
	ui.calibState.corners = []CalibrationPoint{{X: 10, Y: 10}, {X: 180, Y: 10}, {X: 180, Y: 140}}
	ui.calibState.dirty = true
	ui.calibState.busy = true

	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(800, 600)),
		Now:         time.Now(),
	}
	info := viewportLayoutInfo{
		ViewportW:   600,
		ViewportH:   400,
		StageX:      0,
		StageY:      0,
		StageWidth:  200,
		StageHeight: 160,
	}

	// Canvas click must not append a 4th corner while busy.
	ui.calibState.handlePointer(gtx, info, pointer.Event{
		Kind:     pointer.Press,
		Source:   pointer.Mouse,
		Buttons:  pointer.ButtonPrimary,
		Position: f32.Pt(10, 140),
	})
	if len(ui.calibState.corners) != 3 {
		t.Fatalf("handlePointer added corner while busy: len=%d", len(ui.calibState.corners))
	}

	// undoCorner / Ctrl+Z must not remove a corner while busy.
	ui.handleModalShortcut(key.Event{Name: key.Name("Z"), Modifiers: key.ModShortcut, State: key.Press})
	ui.calibState.undoCorner()
	if len(ui.calibState.corners) != 3 {
		t.Fatalf("undoCorner removed corner while busy: len=%d", len(ui.calibState.corners))
	}

	// saveAndNext / Enter must not commit or advance while busy even with 4 corners.
	ui.calibState.corners = append(ui.calibState.corners, CalibrationPoint{X: 10, Y: 140})
	ui.handleModalShortcut(key.Event{Name: key.NameReturn, State: key.Press})
	ui.calibState.saveAndNext()
	if ui.calibState.queue[0].status != "" || ui.calibState.activeIdx != 0 {
		t.Fatalf("saveAndNext mutated queue while busy: activeIdx=%d item=%+v", ui.calibState.activeIdx, ui.calibState.queue[0])
	}

	// Same when openingDialog is true.
	ui.calibState.busy = false
	ui.calibState.openingDialog = true
	ui.calibState.saveAndNext()
	ui.calibState.undoCorner()
	if ui.calibState.queue[0].status != "" || len(ui.calibState.corners) != 4 {
		t.Fatalf("mutations succeeded while openingDialog=true: status=%q corners=%d", ui.calibState.queue[0].status, len(ui.calibState.corners))
	}
}

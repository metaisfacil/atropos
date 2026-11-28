package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"atropos/internal/raster"
)

func solidTouchupTestImage(value uint8) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 6))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = value
		img.Pix[i+1] = value
		img.Pix[i+2] = value
		img.Pix[i+3] = 255
	}
	return img
}

func registerTouchupTestOperation(a *App) uint64 {
	a.touchupMu.Lock()
	defer a.touchupMu.Unlock()
	a.touchupGen++
	a.touchupCancel = func() {}
	return a.touchupGen
}

func TestTouchupUndoTouchupUndoKeepsHistoryConsistent(t *testing.T) {
	a := NewApp()
	base := solidTouchupTestImage(10)
	a.currentImage = raster.CloneNRGBA(base)
	a.warpedImage = raster.CloneNRGBA(base)

	firstSource := a.workingImage()
	firstGeneration := registerTouchupTestOperation(a)
	if committed, _ := a.commitTouchupResult(context.Background(), firstGeneration, firstSource, solidTouchupTestImage(20)); !committed {
		t.Fatal("first touch-up did not commit")
	}
	if len(a.undoStack) != 1 {
		t.Fatalf("first touch-up undo depth = %d, want 1", len(a.undoStack))
	}
	if _, err := a.Undo(); err != nil {
		t.Fatal(err)
	}
	if got := a.workingImage().NRGBAAt(0, 0).R; got != 10 {
		t.Fatalf("first undo restored pixel %d, want 10", got)
	}

	secondSource := a.workingImage()
	secondGeneration := registerTouchupTestOperation(a)
	if committed, _ := a.commitTouchupResult(context.Background(), secondGeneration, secondSource, solidTouchupTestImage(30)); !committed {
		t.Fatal("second touch-up did not commit")
	}
	if len(a.undoStack) != 1 {
		t.Fatalf("second touch-up undo depth = %d, want 1", len(a.undoStack))
	}
	if _, err := a.Undo(); err != nil {
		t.Fatal(err)
	}
	if got := a.workingImage().NRGBAAt(0, 0).R; got != 10 {
		t.Fatalf("second undo restored pixel %d, want 10", got)
	}
	if len(a.undoStack) != 0 {
		t.Fatalf("final undo depth = %d, want 0", len(a.undoStack))
	}
}

func TestTouchupCommitRejectsStaleSourceWithoutChangingUndo(t *testing.T) {
	a := NewApp()
	oldSource := solidTouchupTestImage(10)
	a.currentImage = raster.CloneNRGBA(oldSource)
	a.warpedImage = oldSource
	generation := registerTouchupTestOperation(a)

	newerImage := solidTouchupTestImage(20)
	a.warpedImage = newerImage
	committed, _ := a.commitTouchupResult(context.Background(), generation, oldSource, solidTouchupTestImage(30))
	if committed {
		t.Fatal("touch-up based on a stale source was committed")
	}
	if a.workingImage() != newerImage {
		t.Fatal("stale touch-up replaced the newer working image")
	}
	if len(a.undoStack) != 0 {
		t.Fatalf("stale touch-up changed undo depth to %d", len(a.undoStack))
	}
}

func TestUndoCancelsInFlightTouchupWithoutPoppingHistory(t *testing.T) {
	a := NewApp()
	a.currentImage = solidTouchupTestImage(10)
	a.warpedImage = solidTouchupTestImage(20)
	a.undoStack = append(a.undoStack, undoEntry{image: snapshotUndoImage(solidTouchupTestImage(5), nil)})
	registerTouchupTestOperation(a)

	res, err := a.Undo()
	if err != nil {
		t.Fatal(err)
	}
	if res.Message != "Touch-up cancelled" {
		t.Fatalf("message = %q, want touch-up cancellation", res.Message)
	}
	if len(a.undoStack) != 1 {
		t.Fatalf("undo depth = %d, want existing entry preserved", len(a.undoStack))
	}
	if got := a.workingImage().NRGBAAt(0, 0).R; got != 20 {
		t.Fatalf("working image changed to %d while cancelling touch-up", got)
	}
}

func TestBuildStrokeMaskUsesBoundedGlobalCoordinates(t *testing.T) {
	mask, err := buildStrokeMask(
		image.Rect(0, 0, 4000, 3000),
		[]TouchUpPoint{{X: 100, Y: 200}, {X: 120, Y: 210}},
		40,
	)
	if err != nil {
		t.Fatalf("buildStrokeMask: %v", err)
	}

	if got, want := mask.Bounds(), image.Rect(79, 179, 141, 231); got != want {
		t.Fatalf("bounds = %v, want %v", got, want)
	}
	if len(mask.Pix) >= 4000*3000 {
		t.Fatalf("mask allocated %d bytes; expected bounded allocation", len(mask.Pix))
	}
	if mask.AlphaAt(110, 205).A != 255 {
		t.Fatal("stroke center was not fully covered")
	}
	if mask.AlphaAt(0, 0).A != 0 {
		t.Fatal("pixel outside bounded mask was covered")
	}
}

func TestBuildStrokeMaskSinglePointAndClipping(t *testing.T) {
	mask, err := buildStrokeMask(
		image.Rect(0, 0, 100, 80),
		[]TouchUpPoint{{X: 1, Y: 1}},
		20,
	)
	if err != nil {
		t.Fatalf("buildStrokeMask: %v", err)
	}

	if mask.Bounds().Min != (image.Point{}) {
		t.Fatalf("mask was not clipped to source bounds: %v", mask.Bounds())
	}
	if mask.AlphaAt(1, 1).A != 255 {
		t.Fatal("single click did not produce a round brush mark")
	}
}

func TestBuildStrokeMaskRejectsInvalidInput(t *testing.T) {
	if _, err := buildStrokeMask(image.Rect(0, 0, 10, 10), nil, 10); err == nil {
		t.Fatal("empty stroke was accepted")
	}
	if _, err := buildStrokeMask(image.Rect(0, 0, 10, 10), []TouchUpPoint{{X: 5, Y: 5}}, 0); err == nil {
		t.Fatal("zero brush size was accepted")
	}
	if _, err := buildStrokeMask(image.Rect(0, 0, 10, 10), []TouchUpPoint{{X: 50, Y: 50}}, 5); err == nil {
		t.Fatal("off-image stroke was accepted")
	}
}

func TestEncodeTouchUpPreviewPatchUsesTransparentPaddedBounds(t *testing.T) {
	out := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	mask := image.NewAlpha(image.Rect(10, 8, 20, 18))
	mask.SetAlpha(12, 11, color.Alpha{A: 255})
	mask.SetAlpha(15, 14, color.Alpha{A: 128})
	out.SetNRGBA(12, 11, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	out.SetNRGBA(15, 14, color.NRGBA{R: 80, G: 90, B: 100, A: 255})

	patch, err := encodeTouchUpPreviewPatch(out, mask)
	if err != nil {
		t.Fatal(err)
	}
	if patch.X != 11 || patch.Y != 10 || patch.Width != 6 || patch.Height != 6 {
		t.Fatalf("patch geometry = (%d,%d %dx%d), want (11,10 6x6)", patch.X, patch.Y, patch.Width, patch.Height)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(patch.DataURL, "data:image/png;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got := color.NRGBAModel.Convert(decoded.At(1, 1)).(color.NRGBA); got != (color.NRGBA{R: 10, G: 20, B: 30, A: 255}) {
		t.Fatalf("first replacement pixel = %v", got)
	}
	if got := color.NRGBAModel.Convert(decoded.At(4, 4)).(color.NRGBA); got != (color.NRGBA{R: 80, G: 90, B: 100, A: 128}) {
		t.Fatalf("soft-mask coverage was not preserved: %v", got)
	}
	if got := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA); got.A != 0 {
		t.Fatalf("padding pixel is not transparent: %v", got)
	}
}

func TestEncodeTouchUpPreviewPatchSkipsOversizedBounds(t *testing.T) {
	out := image.NewNRGBA(image.Rect(0, 0, 1024, 1024))
	mask := image.NewAlpha(out.Bounds())
	mask.SetAlpha(0, 0, color.Alpha{A: 255})
	mask.SetAlpha(1023, 1023, color.Alpha{A: 255})
	patch, err := encodeTouchUpPreviewPatch(out, mask)
	if err != nil {
		t.Fatal(err)
	}
	if patch != nil {
		t.Fatalf("oversized patch was encoded: %+v", patch)
	}
}

func BenchmarkBuildStrokeMask(b *testing.B) {
	points := make([]TouchUpPoint, 0, 168)
	for x := 500.0; x <= 1000; x += 3 {
		points = append(points, TouchUpPoint{X: x, Y: 750 + float64(int(x)%31)})
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := buildStrokeMask(image.Rect(0, 0, 6000, 4000), points, 40); err != nil {
			b.Fatal(err)
		}
	}
}

func TestTouchupConcurrentWithEditsAndSaveHasNoDataRace(t *testing.T) {
	origFill := patchMatchFill
	defer func() { patchMatchFill = origFill }()

	entered := make(chan struct{}, 8)
	patchMatchFill = func(ctx context.Context, src *image.NRGBA, mask *image.Alpha, patchSize, iterations int) (*image.NRGBA, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		time.Sleep(8 * time.Millisecond)
		return raster.CloneNRGBA(src), nil
	}

	a := newTestApp(200, 200)
	a.clipboardWriter = func(img *image.NRGBA, rect image.Rectangle) error { return nil }
	if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 100, CenterY: 100, Radius: 50}); err != nil {
		t.Fatal(err)
	}

	runStroke := func(reqID uint64) {
		if _, err := a.TouchUpApplyStrokes(TouchUpStrokeRequest{
			RequestID:  reqID,
			Points:     []TouchUpPoint{{X: 40, Y: 40}},
			BrushSize:  12,
			PatchSize:  5,
			Iterations: 1,
		}); err != nil {
			t.Fatalf("TouchUpApplyStrokes: %v", err)
		}
	}

	// 1. Concurrent SaveImage, CopySelectionToClipboard, and DiscShiftPreview while touchup commits.
	runStroke(1)
	<-entered
	outPath := filepath.Join(t.TempDir(), "concurrent_save.png")
	if _, err := a.SaveImage(SaveRequest{OutputPath: outPath}); err != nil {
		t.Fatalf("SaveImage: %v", err)
	}
	if _, err := a.CopySelectionToClipboard(AdjustmentSelection{X1: 0, Y1: 0, X2: 20, Y2: 20}); err != nil {
		t.Fatalf("CopySelectionToClipboard: %v", err)
	}
	if _, err := a.DiscShiftPreview(); err != nil {
		t.Fatalf("DiscShiftPreview: %v", err)
	}
	time.Sleep(25 * time.Millisecond)

	// 2. Mutating ops (ShiftDisc, Crop, Undo) cancel in-flight touch-up cleanly without races.
	runStroke(2)
	<-entered
	if _, err := a.ShiftDisc(ShiftDiscRequest{DX: 3, DY: 2}); err != nil {
		t.Fatalf("ShiftDisc: %v", err)
	}
	runStroke(3)
	<-entered
	if _, err := a.Crop(CropRequest{Direction: "left", Amount: 2}); err != nil {
		t.Fatalf("Crop: %v", err)
	}
	runStroke(4)
	<-entered
	if _, err := a.Undo(); err != nil {
		t.Fatalf("Undo: %v", err)
	}
	time.Sleep(25 * time.Millisecond)
}

func TestSaveAllSettingsConcurrentWithIOPaintFillIsRaceFree(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("AppData", cfgDir)
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	t.Setenv("HOME", cfgDir)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	origFill := patchMatchFill
	defer func() { patchMatchFill = origFill }()
	patchMatchFill = func(ctx context.Context, src *image.NRGBA, mask *image.Alpha, patchSize, iterations int) (*image.NRGBA, error) {
		return raster.CloneNRGBA(src), nil
	}

	a := newTestApp(64, 64)
	a.touchupBackend = "iopaint"
	a.iopaintURL = srv.URL

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 12; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = a.SaveAllSettings(AllSettings{
				TouchupBackend: "iopaint",
				IOPaintURL:     srv.URL,
				WarpFillMode:   "clamp",
				WarpFillColor:  "#ffffff",
				CropEdgePixels: 3,
			})
			time.Sleep(time.Millisecond)
		}
	}()

	src := solidTouchupTestImage(120)
	mask := image.NewAlpha(image.Rect(0, 0, 4, 4))
	mask.SetAlpha(1, 1, color.Alpha{A: 255})
	for i := 0; i < 6; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_, _ = a.iopaintFill(ctx, src, mask)
		cancel()
	}
	close(stop)
	wg.Wait()
}

package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"path/filepath"
	"strings"
	"testing"

	"atropos/internal/preview"
)

func TestCornerDetectionOwnership(t *testing.T) {
	a := newTestApp(100, 80)
	first, firstGen, finishFirst := a.beginCornerDetection()
	second, secondGen, finishSecond := a.beginCornerDetection()
	defer finishSecond()
	finishFirst()
	if !errors.Is(first.Err(), context.Canceled) {
		t.Fatal("new detection did not cancel previous one")
	}
	if _, err := a.finishCornerDetection(first, firstGen, a.currentImage, []image.Point{{1, 1}}); !errors.Is(err, context.Canceled) {
		t.Fatal("stale detector published")
	}
	if _, err := a.finishCornerDetection(second, secondGen, a.currentImage, []image.Point{{2, 2}}); err != nil {
		t.Fatal(err)
	}
	a.CancelCornerDetect()
	if !errors.Is(second.Err(), context.Canceled) {
		t.Fatal("old cleanup removed newest cancellation handle")
	}
	if _, err := a.finishCornerDetection(second, secondGen, a.currentImage, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled detector published")
	}
	if len(a.detectedCorners) != 1 || a.detectedCorners[0] != image.Pt(2, 2) {
		t.Fatal("stale detector changed corners")
	}
}

func TestCompositorLoadUsesCompleteReset(t *testing.T) {
	a := newTestApp(100, 80)
	a.compositorResult = solidTouchupTestImage(30)
	compositorBefore, err := a.CompositorRefreshPreview()
	if err != nil {
		t.Fatal(err)
	}
	a.warpedImage, a.levelsBaseImage = a.currentImage, a.currentImage
	a.descreenBaseImage, a.descreenResultImage = a.currentImage, a.currentImage
	a.discBaseImage, a.discWorkingCrop, a.discNoMaskPreview = a.currentImage, a.currentImage, "/old"
	a.undoStack, a.redoStack = []undoEntry{{}}, []undoEntry{{}}
	ctx, _, finish := a.beginCornerDetection()
	defer finish()
	registerTouchupTestOperation(a)
	before, _ := a.imagePreviewURL(a.currentImage)
	res, err := a.CompositorLoadResult(CompositorLoadResultRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if a.descreenBaseImage != nil || a.descreenResultImage != nil || a.levelsBaseImage != nil || a.warpedImage != nil {
		t.Fatal("stale image session survived load")
	}
	if a.discBaseImage != nil || a.discWorkingCrop != nil || a.discNoMaskPreview != "" || len(a.undoStack)+len(a.redoStack) != 0 {
		t.Fatal("stale disc/history survived load")
	}
	if a.touchupCancel != nil || ctx.Err() == nil {
		t.Fatal("load left asynchronous work active")
	}
	if before == res.Preview || a.originalImage == a.currentImage {
		t.Fatal("load reused preview or mutable original")
	}
	if compositorBefore.Preview == "" {
		t.Fatal("expected initial compositor preview")
	}
	if _, ok := a.ResolveCompositorImage(compositorBefore.Preview); !ok {
		t.Fatal("initial compositor preview was not registered in compositorPreviewAssets")
	}
	if _, ok := a.ResolvePreviewImage(compositorBefore.Preview); ok {
		t.Fatal("compositor preview should be isolated from main previewAssets")
	}
	compositorAfter, err := a.CompositorRefreshPreview()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.ResolveCompositorImage(compositorAfter.Preview); !ok {
		t.Fatal("refreshed compositor preview did not resolve via ResolveCompositorImage")
	}
}

func TestCompositorOverlayStrokesDoNotEvictMainPreview(t *testing.T) {
	a := newLoadedTestApp(80, 60)
	mainPreview, err := a.imagePreviewURL(a.currentImage)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < preview.DefaultCacheSize+4; i++ {
		if _, err := a.compositorPreviewURL(solidTouchupTestImage(uint8(i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := a.ResolvePreviewImage(mainPreview); !ok {
		t.Fatal("main document preview was evicted by compositor preview registrations")
	}
}

func TestCropUsesCurrentBoundsThroughUndoAndRedo(t *testing.T) {
	a := newTestApp(8, 5)
	_, _ = a.SkipCrop()
	for _, width := range []int{5, 2, 1} {
		res, err := a.Crop(CropRequest{Direction: "left"})
		if err != nil || res.Width != width {
			t.Fatalf("crop got %v, %v; expected width %d", res, err, width)
		}
	}
	_, _ = a.Undo()
	if _, err := a.Crop(CropRequest{Direction: "invalid"}); err == nil || len(a.redoStack) != 1 {
		t.Fatal("invalid crop modified history")
	}
	_, _ = a.Redo()
	before := len(a.undoStack)
	_, _ = a.Crop(CropRequest{Direction: "left"})
	if len(a.undoStack) != before {
		t.Fatal("one-pixel crop created a no-op undo")
	}
}

func TestCropUsesRequestedPixelAmount(t *testing.T) {
	a := newTestApp(20, 12)
	_, _ = a.SkipCrop()

	res, err := a.Crop(CropRequest{Direction: "left", Amount: 7})
	if err != nil {
		t.Fatal(err)
	}
	if res.Width != 13 || res.Height != 12 {
		t.Fatalf("crop dimensions = %dx%d, want 13x12", res.Width, res.Height)
	}
}

func TestFailedFourthCornerPreservesHistoryAndSelection(t *testing.T) {
	a := newLoadedTestApp(100, 80)
	a.selectedCorners = []image.Point{{1, 1}, {2, 1}, {2, 2}}
	want := append([]byte(nil), a.currentImage.Pix...)
	_, err := a.ClickCorner(ClickCornerRequest{X: 1, Y: 2, Custom: true})
	if err == nil {
		t.Fatal("expected tiny crop error")
	}
	if len(a.undoStack) != 0 || len(a.selectedCorners) != 3 || a.warpedImage != nil || !bytes.Equal(want, a.currentImage.Pix) {
		t.Fatal("failed warp changed image/history or kept phantom fourth pick")
	}
}

func TestUpscaledDiscSubPixelCropDoesNotSaveUndo(t *testing.T) {
	a := newTestApp(200, 200)
	if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 100, CenterY: 100, Radius: 40}); err != nil {
		t.Fatal(err)
	}
	// Resize upscales 4x -> 1 output pixel rounds to 0 source pixels (insetDelta == 0).
	if _, err := a.ResizeImage(ResizeRequest{Width: 320, Height: 320}); err != nil {
		t.Fatal(err)
	}
	beforeDepth := len(a.undoStack)
	beforePreview, err := a.imagePreviewURL(a.warpedImage)
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Crop(CropRequest{Direction: "left", Amount: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed {
		t.Fatal("expected sub-pixel crop on upscaled disc to report Changed=false")
	}
	if res.Preview != beforePreview {
		t.Fatalf("expected sub-pixel no-op crop to return same preview URL: got %q want %q", res.Preview, beforePreview)
	}
	if len(a.undoStack) != beforeDepth {
		t.Fatalf("sub-pixel no-op crop pushed undo entry: before=%d after=%d", beforeDepth, len(a.undoStack))
	}
}

func TestPreWarpLevelsRevertedByModeReset(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reset func(a *App) (*ProcessResult, error)
	}{
		{"ResetCorners", func(a *App) (*ProcessResult, error) { return a.ResetCorners() }},
		{"ResetDisc", func(a *App) (*ProcessResult, error) { return a.ResetDisc() }},
		{"ClearLines", func(a *App) (*ProcessResult, error) { return a.ClearLines() }},
		{"ResetNormal", func(a *App) (*ProcessResult, error) { return a.ResetNormal() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newLoadedTestApp(80, 60)
			origPix := append([]byte(nil), a.originalImage.Pix...)
			if _, err := a.SetLevels(SetLevelsRequest{Black: 50, White: 180}); err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(a.currentImage.Pix, origPix) {
				t.Fatal("SetLevels did not modify pre-warp currentImage")
			}
			if _, err := tc.reset(a); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a.currentImage.Pix, origPix) {
				t.Fatalf("%s left pre-warp SetLevels baked into currentImage", tc.name)
			}
			if a.currentImageAdjusted {
				t.Fatalf("%s did not clear currentImageAdjusted", tc.name)
			}
		})
	}
}

type recordQuitHost struct {
	quitCalls int
}

func (h *recordQuitHost) SetWindowTitle(string) {}
func (h *recordQuitHost) Quit()                 { h.quitCalls++ }
func (h *recordQuitHost) OpenFileDialog(string, string, string, []FileFilter) (string, error) {
	return "", nil
}
func (h *recordQuitHost) OpenMultipleFilesDialog(string, string, []FileFilter) ([]string, error) {
	return nil, nil
}
func (h *recordQuitHost) SaveFileDialog(string, string, string, []FileFilter) (string, error) {
	return "", nil
}
func (h *recordQuitHost) OpenURL(string) error               { return nil }
func (h *recordQuitHost) EmitTouchupDone(touchUpDoneEvent) {}

func TestBuildPostSaveCommandArgsSubstitutesPathAndPercentS(t *testing.T) {
	path := `C:\scans\out file.png`

	exe, args, ok := buildPostSaveCommandArgs(`tool --in="{path}" --alt %s`, path)
	if !ok || exe != "tool" {
		t.Fatalf("unexpected parse result: ok=%v exe=%q args=%v", ok, exe, args)
	}
	wantArgs := []string{`--in=` + path, `--alt`, path}
	if len(args) != len(wantArgs) {
		t.Fatalf("args=%v want %v", args, wantArgs)
	}
	for i := range wantArgs {
		if args[i] != wantArgs[i] {
			t.Fatalf("arg[%d]=%q want %q", i, args[i], wantArgs[i])
		}
	}

	exe, args, ok = buildPostSaveCommandArgs(`"C:\Program Files\viewer.exe"	--view`, path)
	if !ok || exe != `C:\Program Files\viewer.exe` || len(args) != 2 || args[0] != "--view" || args[1] != path {
		t.Fatalf("omitted placeholder should append savedPath: ok=%v exe=%q args=%v", ok, exe, args)
	}

	if _, _, ok := buildPostSaveCommandArgs("   ", path); ok {
		t.Fatal("blank command line should return ok=false")
	}

	pctPath := `C:\scans\100%safe\out.png`
	exe, args, ok = buildPostSaveCommandArgs(`tool --in="{path}" --label %s`, pctPath)
	if !ok || exe != "tool" || args[0] != "--in="+pctPath || args[2] != pctPath {
		t.Fatalf("single-pass replacement failed with %%s in path: exe=%q args=%v", exe, args)
	}
}

func TestSaveImageDoesNotDuplicateCLIPostSaveOrQuit(t *testing.T) {
	a := newLoadedTestApp(80, 60)
	if _, err := a.NormalCrop(NormalCropRequest{X1: 10, Y1: 10, X2: 60, Y2: 50}); err != nil {
		t.Fatal(err)
	}
	qh := &recordQuitHost{}
	a.SetHost(qh)
	// Intentionally set a failing post-save executable + postSaveExit: App.SaveImage
	// must NOT run postSaveCmd or call Quit(); EditorUI owns post-save orchestration.
	a.postSaveCmd = "nonexistent-post-save-exe-should-not-run {path}"
	a.postSaveExit = true

	outPath := filepath.Join(t.TempDir(), "saved.png")
	res, err := a.SaveImage(SaveRequest{OutputPath: outPath})
	if err != nil {
		t.Fatalf("SaveImage failed: %v", err)
	}
	if strings.Contains(res.Message, "post-save failed") {
		t.Fatalf("App.SaveImage executed post-save command itself: %q", res.Message)
	}
	if qh.quitCalls != 0 {
		t.Fatalf("App.SaveImage called host.Quit() %d times, want 0", qh.quitCalls)
	}

	// Verify TrimBorders reports Changed=false for no-op and Changed=true when cropping.
	trimNoOp, err := a.TrimBorders()
	if err != nil {
		t.Fatal(err)
	}
	if trimNoOp.Changed {
		t.Fatal("TrimBorders reported Changed=true when no borders existed")
	}
	// Paint white border strips on top/bottom/left/right and verify TrimBorders reports Changed=true.
	b := a.warpedImage.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if x == b.Min.X || x == b.Max.X-1 || y == b.Min.Y || y == b.Max.Y-1 {
				a.warpedImage.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}
	trimChanged, err := a.TrimBorders()
	if err != nil {
		t.Fatal(err)
	}
	if !trimChanged.Changed {
		t.Fatal("TrimBorders reported Changed=false after removing white border strips")
	}
}

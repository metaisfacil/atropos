package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"atropos/internal/raster"
	"atropos/internal/segment"
)

func newGradientLoadedApp(w, h int) *App {
	a := NewApp()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r := uint8((x*200)/max(1, w) + 20)
			g := uint8((y*180)/max(1, h) + 30)
			b := uint8(((x + y) * 120 / max(1, w+h)) + 40)
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
		}
	}
	// Plant an isolated dark dust speck on a uniform patch so DustRemoval has
	// real pixels to repair when exercised.
	if w >= 60 && h >= 60 {
		for y := 20; y < 40; y++ {
			for x := 20; x < 40; x++ {
				img.SetNRGBA(x, y, color.NRGBA{R: 220, G: 220, B: 220, A: 255})
			}
		}
		img.SetNRGBA(30, 30, color.NRGBA{R: 10, G: 10, B: 10, A: 255})
		img.SetNRGBA(31, 30, color.NRGBA{R: 10, G: 10, B: 10, A: 255})
		img.SetNRGBA(30, 31, color.NRGBA{R: 10, G: 10, B: 10, A: 255})
	}
	a.originalImage = raster.CloneNRGBA(img)
	a.currentImage = img
	a.imageLoaded = true
	return a
}

func makeTestPNGBytes(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func writeTestPNGFile(t *testing.T, name string, w, h int, c color.NRGBA) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, makeTestPNGBytes(t, w, h, c), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	return p
}

func installFakeSAM3(a *App, w, h int) *fakeSAM3Engine {
	rect := segment.RotatedRect{
		Center: segment.Point{X: float64(w) / 2, Y: float64(h) / 2},
		Width:  float64(w) / 2,
		Height: float64(h) / 2,
	}
	eng := &fakeSAM3Engine{
		ready:       true,
		orientReady: true,
		device:      "CPU",
		instances: []segment.Instance{
			{Label: "card", Score: 0.95, Grid: makeRectGrid(32, 32, w, h, rect)},
		},
	}
	a.sam3.engine = eng
	return eng
}

// TestOriginalImageImmutableAcrossAllOperations proves originalImage pixels are
// never mutated by any pre-warp or post-warp mode or adjustment.
func TestOriginalImageImmutableAcrossAllOperations(t *testing.T) {
	a := newGradientLoadedApp(140, 120)
	wantOrig := append([]byte(nil), a.originalImage.Pix...)
	assertImmutable := func(stage string) {
		t.Helper()
		if !bytes.Equal(a.originalImage.Pix, wantOrig) {
			t.Fatalf("originalImage mutated after %s", stage)
		}
	}

	if _, err := a.SetLevels(SetLevelsRequest{Black: 20, White: 220}); err != nil {
		t.Fatal(err)
	}
	assertImmutable("pre-warp SetLevels")

	if _, err := a.AutoContrast(AutoContrastRequest{}); err != nil {
		t.Fatal(err)
	}
	assertImmutable("pre-warp AutoContrast")

	if _, err := a.DustRemoval(DustRemovalRequest{Level: "high", DPI: 300}); err != nil {
		t.Fatal(err)
	}
	assertImmutable("pre-warp DustRemoval")

	if _, err := a.ResetCorners(); err != nil {
		t.Fatal(err)
	}
	clickFourCorners(t, a)
	assertImmutable("4-corner warp")

	if _, err := a.Crop(CropRequest{Direction: "left", Amount: 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Rotate(RotateRequest{FlipCode: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ResizeImage(ResizeRequest{Width: 80, Height: 60}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Descreen(DescreenRequest{Thresh: 93, Radius: 6, Middle: 4, Highlight: 50, Fast: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Undo(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Redo(); err != nil {
		t.Fatal(err)
	}
	assertImmutable("post-warp adjustments & undo/redo")

	if _, err := a.ResetDisc(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 70, CenterY: 60, Radius: 40}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ShiftDisc(ShiftDiscRequest{DX: 3, DY: -2}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RotateDisc(DiscRotateRequest{Angle: 15}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Descreen(DescreenRequest{Thresh: 93, Radius: 6, Middle: 4, Highlight: 50, Fast: true}); err != nil {
		t.Fatal(err)
	}
	assertImmutable("disc edits")

	if _, err := a.ResetSAM3(); err != nil {
		t.Fatal(err)
	}
	installFakeSAM3(a, 140, 120)
	if _, err := a.SAM3Detect(SAM3DetectRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SAM3Crop(SAM3CropRequest{Index: 0}); err != nil {
		t.Fatal(err)
	}
	assertImmutable("SAM3 crop")
}

// TestSaveImageReadsOnlyWarpedImage verifies SaveImage fails before any crop/skip
// (even after pre-warp levels/auto-contrast) and encodes warpedImage pixels only.
func TestSaveImageReadsOnlyWarpedImage(t *testing.T) {
	a := newGradientLoadedApp(80, 60)
	outPath := filepath.Join(t.TempDir(), "out.png")

	if _, err := a.SaveImage(SaveRequest{OutputPath: outPath}); err == nil {
		t.Fatal("SaveImage succeeded when warpedImage was nil")
	}
	if _, err := a.SetLevels(SetLevelsRequest{Black: 10, White: 240}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SaveImage(SaveRequest{OutputPath: outPath}); err == nil {
		t.Fatal("SaveImage succeeded after pre-warp SetLevels while warpedImage was nil")
	}

	// Commit a 20x15 solid red warpedImage distinct from 80x60 currentImage.
	warped := image.NewNRGBA(image.Rect(0, 0, 20, 15))
	red := color.NRGBA{R: 222, G: 33, B: 44, A: 255}
	for y := 0; y < 15; y++ {
		for x := 0; x < 20; x++ {
			warped.SetNRGBA(x, y, red)
		}
	}
	a.warpedImage = warped

	if _, err := a.SaveImage(SaveRequest{OutputPath: outPath}); err != nil {
		t.Fatalf("SaveImage failed: %v", err)
	}
	f, err := os.Open(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	decoded, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Bounds().Dx() != 20 || decoded.Bounds().Dy() != 15 {
		t.Fatalf("saved bounds = %v, want 20x15 (warpedImage)", decoded.Bounds())
	}
	got := color.NRGBAModel.Convert(decoded.At(5, 5)).(color.NRGBA)
	if got != red {
		t.Fatalf("saved pixel = %v, want %v (warpedImage)", got, red)
	}
}

// TestPreWarpOperationsUseWorkingImage verifies pre-warp paths operate on
// currentImage (never crashing on nil warpedImage) and switch to warpedImage once set.
func TestPreWarpOperationsUseWorkingImage(t *testing.T) {
	a := newGradientLoadedApp(100, 80)
	if a.workingImage() != a.currentImage {
		t.Fatal("pre-warp workingImage() did not return currentImage")
	}
	if res, err := a.GetCleanPreview(); err != nil || res.Width != 100 || res.Height != 80 {
		t.Fatalf("pre-warp GetCleanPreview = %v, %v", res, err)
	}
	if res, err := a.ResizeImage(ResizeRequest{Width: 60, Height: 48}); err != nil || res.Width != 60 || res.Height != 48 {
		t.Fatalf("pre-warp ResizeImage = %v, %v", res, err)
	}
	if a.workingImage() != a.warpedImage || a.workingImage().Bounds().Dx() != 60 {
		t.Fatal("post-resize workingImage() did not return warpedImage")
	}
}

// TestAllLoadAndResetPathsCancelAsyncWorkAndClearSessions exercises every load,
// promote, mode-reset, and skip-crop entry point to enforce cancellation and
// session cleanup invariants.
func TestAllLoadAndResetPathsCancelAsyncWorkAndClearSessions(t *testing.T) {
	pngPath := writeTestPNGFile(t, "fresh.png", 64, 48, color.NRGBA{R: 50, G: 100, B: 150, A: 255})
	pngData := makeTestPNGBytes(t, 64, 48, color.NRGBA{R: 50, G: 100, B: 150, A: 255})

	plantDirtyState := func(a *App) (touchupCancelled, cornerCancelled, sam3Cancelled *atomic.Bool) {
		touchupCancelled = &atomic.Bool{}
		cornerCancelled = &atomic.Bool{}
		sam3Cancelled = &atomic.Bool{}

		a.warpedImage = raster.CloneNRGBA(a.currentImage)
		a.levelsBaseImage = raster.CloneNRGBA(a.currentImage)
		a.descreenBaseImage = raster.CloneNRGBA(a.currentImage)
		a.descreenResultImage = a.warpedImage
		a.undoStack = []undoEntry{{}}
		a.redoStack = []undoEntry{{}}
		a.discBaseImage = raster.CloneNRGBA(a.currentImage)
		a.discWorkingCrop = raster.CloneNRGBA(a.currentImage)
		a.discNoMaskPreview = "/stale/disc"
		a.discRadius = 20
		a.rotationAngle = 15
		a.sam3.source = a.currentImage
		a.sam3.objects = []segment.Object{{Label: "stale"}}

		a.touchupMu.Lock()
		a.touchupGen++
		a.touchupCancel = func() { touchupCancelled.Store(true) }
		a.touchupMu.Unlock()

		a.cornerDetectMu.Lock()
		a.cornerDetectGen++
		a.cornerDetectCancel = func() { cornerCancelled.Store(true) }
		a.cornerDetectMu.Unlock()

		a.sam3.mu.Lock()
		a.sam3.gen++
		a.sam3.cancel = func() { sam3Cancelled.Store(true) }
		a.sam3.mu.Unlock()
		return
	}

	type testCase struct {
		name           string
		fullDocReset   bool
		keepsWarped    bool
		keepsUndoStack bool
		run            func(a *App) error
	}
	cases := []testCase{
		{
			name: "LoadImage", fullDocReset: true,
			run: func(a *App) error { _, err := a.LoadImage(LoadImageRequest{FilePath: pngPath}); return err },
		},
		{
			name: "LoadImageBytes", fullDocReset: true,
			run: func(a *App) error { _, err := a.LoadImageBytes(LoadImageBytesRequest{Data: pngData, Name: "drop.png"}); return err },
		},
		{
			name: "LoadImageFromClipboard", fullDocReset: true,
			run: func(a *App) error {
				a.clipboardReader = func() (*image.NRGBA, string, error) {
					return solidTouchupTestImage(80), "PNG", nil
				}
				_, err := a.LoadImageFromClipboard()
				return err
			},
		},
		{
			name: "RecropImage", fullDocReset: true,
			run: func(a *App) error { _, err := a.RecropImage(); return err },
		},
		{
			name: "CompositorLoadResult", fullDocReset: true,
			run: func(a *App) error {
				a.compositorResult = solidTouchupTestImage(90)
				_, err := a.CompositorLoadResult(CompositorLoadResultRequest{})
				return err
			},
		},
		{
			name: "ResetCorners",
			run:  func(a *App) error { _, err := a.ResetCorners(); return err },
		},
		{
			name: "ResetDisc",
			run:  func(a *App) error { _, err := a.ResetDisc(); return err },
		},
		{
			name: "ClearLines",
			run:  func(a *App) error { _, err := a.ClearLines(); return err },
		},
		{
			name: "ResetNormal",
			run:  func(a *App) error { _, err := a.ResetNormal(); return err },
		},
		{
			name: "ResetSAM3",
			run:  func(a *App) error { _, err := a.ResetSAM3(); return err },
		},
		{
			name: "SkipCrop", keepsWarped: true, keepsUndoStack: true,
			run: func(a *App) error { _, err := a.SkipCrop(); return err },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newGradientLoadedApp(80, 60)
			tcFlag, ccFlag, scFlag := plantDirtyState(a)

			if err := tc.run(a); err != nil {
				t.Fatalf("%s returned error: %v", tc.name, err)
			}
			if !tcFlag.Load() {
				t.Errorf("%s did not cancel in-flight touch-up", tc.name)
			}
			if !ccFlag.Load() {
				t.Errorf("%s did not cancel in-flight corner detection", tc.name)
			}
			if !scFlag.Load() {
				t.Errorf("%s did not cancel in-flight SAM3 detection", tc.name)
			}
			if a.descreenBaseImage != nil || a.descreenResultImage != nil {
				t.Errorf("%s left stale descreen session pointers", tc.name)
			}
			if a.levelsBaseImage != nil {
				t.Errorf("%s left stale levelsBaseImage", tc.name)
			}
			if !tc.keepsWarped && a.warpedImage != nil {
				t.Errorf("%s left stale warpedImage", tc.name)
			}
			if !tc.keepsUndoStack && len(a.undoStack) != 0 {
				t.Errorf("%s left non-empty undoStack (%d)", tc.name, len(a.undoStack))
			}
			if len(a.redoStack) != 0 {
				t.Errorf("%s left non-empty redoStack (%d)", tc.name, len(a.redoStack))
			}
			if tc.fullDocReset {
				if a.discBaseImage != nil || a.discWorkingCrop != nil || a.discNoMaskPreview != "" || a.discRadius != 0 || a.rotationAngle != 0 {
					t.Errorf("%s leaked disc state", tc.name)
				}
				if a.sam3.source != nil || len(a.sam3.objects) != 0 {
					t.Errorf("%s leaked SAM3 detection cache", tc.name)
				}
			}
		})
	}
}

// TestDescreenResetPropagatedByAllInvalidatingOps verifies every operation that
// invalidates an active descreen session sets DescreenReset=true and clears
// backend descreen pointers.
func TestDescreenResetPropagatedByAllInvalidatingOps(t *testing.T) {
	setupPostCropDescreen := func(t *testing.T) *App {
		t.Helper()
		a := newGradientLoadedApp(120, 100)
		if _, err := a.SkipCrop(); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Descreen(DescreenRequest{Thresh: 93, Radius: 6, Middle: 4, Highlight: 50, Fast: true}); err != nil {
			t.Fatal(err)
		}
		if a.descreenBaseImage == nil || a.descreenResultImage == nil {
			t.Fatal("descreen session was not established")
		}
		return a
	}
	setupDiscDescreen := func(t *testing.T) *App {
		t.Helper()
		a := newGradientLoadedApp(140, 120)
		if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 70, CenterY: 60, Radius: 40}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Descreen(DescreenRequest{Thresh: 93, Radius: 6, Middle: 4, Highlight: 50, Fast: true}); err != nil {
			t.Fatal(err)
		}
		if a.descreenBaseImage == nil || a.descreenResultImage == nil {
			t.Fatal("disc descreen session was not established")
		}
		return a
	}

	type opCase struct {
		name  string
		setup func(*testing.T) *App
		run   func(*testing.T, *App) (bool, error)
	}
	cases := []opCase{
		{"Crop", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.Crop(CropRequest{Direction: "left", Amount: 5})
			return r != nil && r.DescreenReset, err
		}},
		{"Rotate", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.Rotate(RotateRequest{FlipCode: 1})
			return r != nil && r.DescreenReset, err
		}},
		{"ResizeImage", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.ResizeImage(ResizeRequest{Width: 80, Height: 60})
			return r != nil && r.DescreenReset, err
		}},
		{"AutoContrast", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.AutoContrast(AutoContrastRequest{})
			return r != nil && r.DescreenReset, err
		}},
		{"SetLevels", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.SetLevels(SetLevelsRequest{Black: 10, White: 230})
			return r != nil && r.DescreenReset, err
		}},
		{"NormalCrop", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.NormalCrop(NormalCropRequest{X1: 10, Y1: 10, X2: 90, Y2: 80})
			return r != nil && r.DescreenReset, err
		}},
		{"SkipCrop", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.SkipCrop()
			return r != nil && r.DescreenReset, err
		}},
		{"Undo", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.Undo()
			return r != nil && r.DescreenReset, err
		}},
		{"ResetCorners", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.ResetCorners()
			return r != nil && r.DescreenReset, err
		}},
		{"ResetDisc", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.ResetDisc()
			return r != nil && r.DescreenReset, err
		}},
		{"ClearLines", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.ClearLines()
			return r != nil && r.DescreenReset, err
		}},
		{"ResetNormal", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.ResetNormal()
			return r != nil && r.DescreenReset, err
		}},
		{"ResetSAM3", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.ResetSAM3()
			return r != nil && r.DescreenReset, err
		}},
		{"SAM3Crop", setupPostCropDescreen, func(t *testing.T, a *App) (bool, error) {
			installFakeSAM3(a, 120, 100)
			if _, err := a.SAM3Detect(SAM3DetectRequest{}); err != nil {
				return false, err
			}
			r, err := a.SAM3Crop(SAM3CropRequest{Index: 0})
			return r != nil && r.DescreenReset, err
		}},
		{"ShiftDisc", setupDiscDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.ShiftDisc(ShiftDiscRequest{DX: 2, DY: 0})
			return r != nil && r.DescreenReset, err
		}},
		{"RotateDisc", setupDiscDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.RotateDisc(DiscRotateRequest{Angle: 5})
			return r != nil && r.DescreenReset, err
		}},
		{"StraightEdgeRotate", setupDiscDescreen, func(t *testing.T, a *App) (bool, error) {
			r, err := a.StraightEdgeRotate(StraightEdgeRotateRequest{AngleDeg: 3})
			return r != nil && r.DescreenReset, err
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.setup(t)
			reset, err := tc.run(t, a)
			if err != nil {
				t.Fatalf("%s failed: %v", tc.name, err)
			}
			if !reset {
				t.Errorf("%s did not propagate DescreenReset=true", tc.name)
			}
			if a.descreenBaseImage != nil || a.descreenResultImage != nil {
				t.Errorf("%s did not clear descreen session pointers", tc.name)
			}
		})
	}
}

// TestPostDiscEditsSurviveRedrawDisc enforces that while a disc is live,
// post-disc operations edit discBaseImage or redraw parameters (never writing
// warpedImage directly where the next redrawDisc would wipe them).
func TestPostDiscEditsSurviveRedrawDisc(t *testing.T) {
	t.Run("SelectionLevelsSurvivesShift", func(t *testing.T) {
		a := newGradientLoadedApp(160, 160)
		if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 80, CenterY: 80, Radius: 40}); err != nil {
			t.Fatal(err)
		}
		origBase := append([]byte(nil), a.discBaseImage.Pix...)
		sel := &AdjustmentSelection{X1: 20, Y1: 20, X2: 60, Y2: 60}
		if _, err := a.SetLevels(SetLevelsRequest{Black: 60, White: 180, Selection: sel}); err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(a.discBaseImage.Pix, origBase) {
			t.Fatal("selection-scoped SetLevels did not update discBaseImage")
		}
		editedBase := append([]byte(nil), a.discBaseImage.Pix...)
		if _, err := a.ShiftDisc(ShiftDiscRequest{DX: 1, DY: 0}); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a.discBaseImage.Pix, editedBase) {
			t.Fatal("ShiftDisc/redrawDisc lost discBaseImage selection levels edit")
		}
	})

	t.Run("ResizeAndCropSurviveShift", func(t *testing.T) {
		a := newGradientLoadedApp(160, 160)
		if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 80, CenterY: 80, Radius: 40}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Crop(CropRequest{Direction: "left", Amount: 4}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ResizeImage(ResizeRequest{Width: 152, Height: 160}); err != nil {
			t.Fatal(err)
		}
		res, err := a.ShiftDisc(ShiftDiscRequest{DX: 2, DY: 0})
		if err != nil {
			t.Fatal(err)
		}
		if res.Width != 152 || res.Height != 160 {
			t.Fatalf("after ShiftDisc: dims=%dx%d, want 152x160 (crop+resize must survive redrawDisc)", res.Width, res.Height)
		}
	})
}

// TestApplyWarpFillAlwaysUsesPatchMatchNeverIOPaint verifies warp out-of-bounds
// outpaint always routes through patchMatchFill even when touchupBackend is iopaint.
func TestApplyWarpFillAlwaysUsesPatchMatchNeverIOPaint(t *testing.T) {
	a := newGradientLoadedApp(40, 40)
	a.touchupBackend = "iopaint"
	a.iopaintURL = "http://127.0.0.1:1/must-not-be-called"
	a.warpFillMode = "outpaint"

	called := 0
	origFill := patchMatchFill
	patchMatchFill = func(ctx context.Context, src *image.NRGBA, mask *image.Alpha, patchSize, iterations int) (*image.NRGBA, error) {
		called++
		out := raster.CloneNRGBA(src)
		out.SetNRGBA(0, 0, color.NRGBA{R: 77, G: 88, B: 99, A: 255})
		return out, nil
	}
	t.Cleanup(func() { patchMatchFill = origFill })

	mask := image.NewAlpha(image.Rect(0, 0, 40, 40))
	mask.SetAlpha(0, 0, color.Alpha{A: 255})
	out := a.applyWarpFill(raster.CloneNRGBA(a.currentImage), mask)
	if called != 1 {
		t.Fatalf("patchMatchFill calls = %d, want 1", called)
	}
	if got := out.NRGBAAt(0, 0); got != (color.NRGBA{R: 77, G: 88, B: 99, A: 255}) {
		t.Fatalf("applyWarpFill pixel = %v, want stubbed PatchMatch output", got)
	}
}

// TestIOPaintFillCropsWithMarginAndPreservesUnmaskedPixels proves iopaintFill
// sends only mask bbox + 128px margin (not the full image) and composites only
// masked pixels back onto a full-size clone.
func TestIOPaintFillCropsWithMarginAndPreservesUnmaskedPixels(t *testing.T) {
	var sentW, sentH int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req iopaintRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rawB64 := req.Image[strings.Index(req.Image, ",")+1:]
		rawBytes, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		img, _, err := image.Decode(bytes.NewReader(rawBytes))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sentW, sentH = img.Bounds().Dx(), img.Bounds().Dy()

		// Respond with solid bright green across the ENTIRE cropped patch to verify
		// iopaintFill composites ONLY masked pixels back onto the full source clone.
		respImg := image.NewNRGBA(image.Rect(0, 0, sentW, sentH))
		for i := 0; i < len(respImg.Pix); i += 4 {
			respImg.Pix[i] = 10
			respImg.Pix[i+1] = 250
			respImg.Pix[i+2] = 20
			respImg.Pix[i+3] = 255
		}
		w.Header().Set("Content-Type", "image/png")
		_ = png.Encode(w, respImg)
	}))
	defer srv.Close()

	a := newGradientLoadedApp(600, 600)
	a.iopaintURL = srv.URL

	mask := image.NewAlpha(image.Rect(0, 0, 600, 600))
	for y := 300; y < 310; y++ {
		for x := 300; x < 310; x++ {
			mask.SetAlpha(x, y, color.Alpha{A: 255})
		}
	}

	out, err := a.iopaintFill(context.Background(), a.currentImage, mask)
	if err != nil {
		t.Fatalf("iopaintFill failed: %v", err)
	}
	// 10px mask + 128px margin on each side = 266x266 crop (not 600x600).
	if sentW != 266 || sentH != 266 {
		t.Fatalf("sent crop dims = %dx%d, want 266x266", sentW, sentH)
	}
	if out.Bounds().Dx() != 600 || out.Bounds().Dy() != 600 {
		t.Fatalf("returned dims = %v, want full 600x600", out.Bounds())
	}
	if got := out.NRGBAAt(305, 305); got != (color.NRGBA{R: 10, G: 250, B: 20, A: 255}) {
		t.Fatalf("masked pixel = %v, want green response", got)
	}
	// Pixel inside crop margin (299, 305) is unmasked and MUST retain source value.
	if got, want := out.NRGBAAt(299, 305), a.currentImage.NRGBAAt(299, 305); got != want {
		t.Fatalf("unmasked pixel inside crop margin changed: got %v want %v", got, want)
	}
}

// TestSetLevelsDoesNotFloodUndoAndClearsRedo enforces non-committing levels
// slider behavior on history stacks.
func TestSetLevelsDoesNotFloodUndoAndClearsRedo(t *testing.T) {
	a := newGradientLoadedApp(100, 80)
	if _, err := a.NormalCrop(NormalCropRequest{X1: 10, Y1: 10, X2: 90, Y2: 70}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Crop(CropRequest{Direction: "left", Amount: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Undo(); err != nil {
		t.Fatal(err)
	}
	if len(a.redoStack) != 1 {
		t.Fatalf("expected 1 redo step before SetLevels, got %d", len(a.redoStack))
	}
	undoBefore := len(a.undoStack)
	for i := 1; i <= 10; i++ {
		if _, err := a.SetLevels(SetLevelsRequest{Black: i * 5, White: 255 - i*5}); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.undoStack) != undoBefore {
		t.Fatalf("SetLevels flooded undoStack: before=%d after=%d", undoBefore, len(a.undoStack))
	}
	if len(a.redoStack) != 0 {
		t.Fatalf("SetLevels did not clear redoStack: got %d", len(a.redoStack))
	}
}

// TestLineModeWarpsFromOriginalNotPreWarpCurrent locks in that Line mode
// warps from originalImage while Corner mode warps from currentImage.
func TestLineModeWarpsFromOriginalNotPreWarpCurrent(t *testing.T) {
	a := newGradientLoadedApp(120, 100)
	// Darken currentImage heavily via pre-warp SetLevels so it differs starkly from originalImage.
	if _, err := a.SetLevels(SetLevelsRequest{Black: 200, White: 255}); err != nil {
		t.Fatal(err)
	}
	lines := []LineAddRequest{
		{X1: 20, Y1: 20, X2: 100, Y2: 20},
		{X1: 100, Y1: 20, X2: 100, Y2: 80},
		{X1: 100, Y1: 80, X2: 20, Y2: 80},
		{X1: 20, Y1: 80, X2: 20, Y2: 20},
	}
	for _, ln := range lines {
		if _, err := a.AddLine(ln); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.ProcessLines(); err != nil {
		t.Fatal(err)
	}
	// Sample center of warped output: should reflect unmodified originalImage, not crushed currentImage (0,0,0).
	px := a.warpedImage.NRGBAAt(40, 30)
	if px.R == 0 && px.G == 0 && px.B == 0 {
		t.Fatalf("ProcessLines warped from pre-warp adjusted currentImage instead of originalImage: center=%v", px)
	}
}

// TestCommittingOpsPreserveUndoRedoRoundTrip verifies every committing
// operation records an undo entry, clears redo, and cleanly round-trips Undo -> Redo.
func TestCommittingOpsPreserveUndoRedoRoundTrip(t *testing.T) {
	type op struct {
		name  string
		setup func(*testing.T) *App
		apply func(*testing.T, *App) error
	}
	setupCropped := func(t *testing.T) *App {
		t.Helper()
		a := newGradientLoadedApp(120, 100)
		if _, err := a.SkipCrop(); err != nil {
			t.Fatal(err)
		}
		return a
	}
	ops := []op{
		{"NormalCrop", func(t *testing.T) *App { return newGradientLoadedApp(120, 100) }, func(t *testing.T, a *App) error {
			_, err := a.NormalCrop(NormalCropRequest{X1: 10, Y1: 10, X2: 90, Y2: 80})
			return err
		}},
		{"DrawDisc", func(t *testing.T) *App { return newGradientLoadedApp(120, 100) }, func(t *testing.T, a *App) error {
			_, err := a.DrawDisc(DiscDrawRequest{CenterX: 60, CenterY: 50, Radius: 30})
			return err
		}},
		{"SAM3Crop", func(t *testing.T) *App {
			a := newGradientLoadedApp(120, 100)
			installFakeSAM3(a, 120, 100)
			if _, err := a.SAM3Detect(SAM3DetectRequest{}); err != nil {
				t.Fatal(err)
			}
			return a
		}, func(t *testing.T, a *App) error {
			_, err := a.SAM3Crop(SAM3CropRequest{Index: 0})
			return err
		}},
		{"Crop", setupCropped, func(t *testing.T, a *App) error {
			_, err := a.Crop(CropRequest{Direction: "top", Amount: 5})
			return err
		}},
		{"Rotate", setupCropped, func(t *testing.T, a *App) error {
			_, err := a.Rotate(RotateRequest{FlipCode: 1})
			return err
		}},
		{"ResizeImage", setupCropped, func(t *testing.T, a *App) error {
			_, err := a.ResizeImage(ResizeRequest{Width: 60, Height: 50})
			return err
		}},
		{"AutoContrast", setupCropped, func(t *testing.T, a *App) error {
			_, err := a.AutoContrast(AutoContrastRequest{})
			return err
		}},
		{"Descreen", setupCropped, func(t *testing.T, a *App) error {
			_, err := a.Descreen(DescreenRequest{Thresh: 93, Radius: 6, Middle: 4, Highlight: 50, Fast: true})
			return err
		}},
		{"DustRemoval", setupCropped, func(t *testing.T, a *App) error {
			_, err := a.DustRemoval(DustRemovalRequest{Level: "high", DPI: 300})
			return err
		}},
	}

	for _, tc := range ops {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.setup(t)
			beforeBounds := a.workingImage().Bounds()
			beforePix := append([]byte(nil), a.workingImage().Pix...)
			a.redoStack = []undoEntry{{}}

			if err := tc.apply(t, a); err != nil {
				t.Fatalf("%s failed: %v", tc.name, err)
			}
			if len(a.undoStack) == 0 {
				t.Fatalf("%s did not push an undo entry", tc.name)
			}
			if len(a.redoStack) != 0 {
				t.Fatalf("%s did not clear redoStack", tc.name)
			}
			afterBounds := a.workingImage().Bounds()
			afterPix := append([]byte(nil), a.workingImage().Pix...)

			if _, err := a.Undo(); err != nil {
				t.Fatalf("Undo after %s failed: %v", tc.name, err)
			}
			if a.workingImage().Bounds() != beforeBounds || !bytes.Equal(a.workingImage().Pix, beforePix) {
				t.Fatalf("Undo after %s did not restore pre-op pixels", tc.name)
			}
			if _, err := a.Redo(); err != nil {
				t.Fatalf("Redo after %s failed: %v", tc.name, err)
			}
			if a.workingImage().Bounds() != afterBounds || !bytes.Equal(a.workingImage().Pix, afterPix) {
				t.Fatalf("Redo after %s did not restore post-op pixels", tc.name)
			}
		})
	}
}

// TestBakePostDiscLevelsPreservesAlphaAndClearsLevels verifies both
// bakePostDiscLevelsIntoSource and discSelectionAutoContrast bake pending
// post-disc levels via the shared helper, preserve bgColor.A, and reset
// postDiscBlack/postDiscWhite to (0, 255).
func TestBakePostDiscLevelsPreservesAlphaAndClearsLevels(t *testing.T) {
	t.Run("bakePostDiscLevelsIntoSource", func(t *testing.T) {
		a := newGradientLoadedApp(160, 160)
		if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 80, CenterY: 80, Radius: 50}); err != nil {
			t.Fatal(err)
		}
		a.bgColor = color.NRGBA{R: 120, G: 130, B: 140, A: 180}
		if _, err := a.SetLevels(SetLevelsRequest{Black: 30, White: 210}); err != nil {
			t.Fatal(err)
		}
		if a.postDiscBlack != 30 || a.postDiscWhite != 210 {
			t.Fatalf("expected pending post-disc levels (30,210), got (%d,%d)", a.postDiscBlack, a.postDiscWhite)
		}

		a.bakePostDiscLevelsIntoSource()
		if a.postDiscBlack != 0 || a.postDiscWhite != 255 {
			t.Fatalf("post-disc levels not cleared after bake: (%d,%d)", a.postDiscBlack, a.postDiscWhite)
		}
		if a.bgColor.A != 180 {
			t.Fatalf("bgColor.A = %d, want preserved alpha 180", a.bgColor.A)
		}
	})

	t.Run("discSelectionAutoContrast", func(t *testing.T) {
		a := newGradientLoadedApp(160, 160)
		if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 80, CenterY: 80, Radius: 50}); err != nil {
			t.Fatal(err)
		}
		a.bgColor = color.NRGBA{R: 100, G: 110, B: 120, A: 165}
		if _, err := a.SetLevels(SetLevelsRequest{Black: 25, White: 220}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.AutoContrast(AutoContrastRequest{
			Selection: &AdjustmentSelection{X1: 20, Y1: 20, X2: 80, Y2: 80},
		}); err != nil {
			t.Fatal(err)
		}
		if a.postDiscBlack != 0 || a.postDiscWhite != 255 {
			t.Fatalf("discSelectionAutoContrast did not clear post-disc levels: (%d,%d)", a.postDiscBlack, a.postDiscWhite)
		}
		if a.bgColor.A != 165 {
			t.Fatalf("discSelectionAutoContrast clobbered bgColor.A: got %d want 165", a.bgColor.A)
		}
	})
}

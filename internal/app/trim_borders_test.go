package app

import (
	"bytes"
	"image"
	"image/color"
	"path/filepath"
	"testing"

	"atropos/internal/raster"
)

func fillSolidNRGBA(img *image.NRGBA, c color.NRGBA) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
}

func TestTrimBordersEmptyTrimIsNoOpNonDisc(t *testing.T) {
	cases := []struct {
		name  string
		setup func(img *image.NRGBA)
	}{
		{
			name:  "AllWhite",
			setup: func(img *image.NRGBA) { fillSolidNRGBA(img, color.NRGBA{R: 255, G: 255, B: 255, A: 255}) },
		},
		{
			name:  "NearWhiteThreshold",
			setup: func(img *image.NRGBA) { fillSolidNRGBA(img, color.NRGBA{R: 240, G: 240, B: 240, A: 255}) },
		},
		{
			name:  "AllBlack",
			setup: func(img *image.NRGBA) { fillSolidNRGBA(img, color.NRGBA{R: 0, G: 0, B: 0, A: 255}) },
		},
		{
			name:  "NearBlackThreshold",
			setup: func(img *image.NRGBA) { fillSolidNRGBA(img, color.NRGBA{R: 15, G: 15, B: 15, A: 255}) },
		},
		{
			// Single 1px-tall gray row on a 200x200 white image: top < bottom (100 < 101),
			// but every column is 99.5% white so left == right == 200.
			name: "SingleRowLeavesEmptyCols",
			setup: func(img *image.NRGBA) {
				fillSolidNRGBA(img, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
				for x := 0; x < img.Bounds().Dx(); x++ {
					img.SetNRGBA(x, 100, color.NRGBA{R: 120, G: 120, B: 120, A: 255})
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(200, 200)
			tc.setup(a.currentImage)
			a.originalImage = raster.CloneNRGBA(a.currentImage)
			if _, err := a.SkipCrop(); err != nil {
				t.Fatal(err)
			}
			a.redoStack = []undoEntry{{}}
			undoBefore := len(a.undoStack)
			redoBefore := len(a.redoStack)
			wantBounds := a.warpedImage.Bounds()
			wantPix := append([]byte(nil), a.warpedImage.Pix...)
			beforePreview, err := a.imagePreviewURL(a.warpedImage)
			if err != nil {
				t.Fatal(err)
			}

			res, err := a.TrimBorders()
			if err != nil {
				t.Fatalf("TrimBorders returned unexpected error: %v", err)
			}
			if res.Changed {
				t.Fatalf("TrimBorders reported Changed=true for empty-trim %s image", tc.name)
			}
			if res.Width != wantBounds.Dx() || res.Height != wantBounds.Dy() {
				t.Fatalf("TrimBorders dims = %dx%d, want %dx%d", res.Width, res.Height, wantBounds.Dx(), wantBounds.Dy())
			}
			if res.Preview != beforePreview {
				t.Fatalf("TrimBorders preview changed on no-op: got %q want %q", res.Preview, beforePreview)
			}
			if a.warpedImage == nil || a.warpedImage.Bounds() != wantBounds {
				t.Fatalf("warpedImage corrupted: bounds=%v want %v", a.warpedImage.Bounds(), wantBounds)
			}
			if !bytes.Equal(a.warpedImage.Pix, wantPix) {
				t.Fatal("warpedImage pixels mutated on empty trim")
			}
			if len(a.undoStack) != undoBefore {
				t.Fatalf("empty trim pushed undo entry: before=%d after=%d", undoBefore, len(a.undoStack))
			}
			if len(a.redoStack) != redoBefore {
				t.Fatalf("empty trim cleared redo stack: before=%d after=%d", redoBefore, len(a.redoStack))
			}

			// Verify SaveImage still succeeds (warpedImage is not 0x0).
			outPath := filepath.Join(t.TempDir(), "out.png")
			if _, err := a.SaveImage(SaveRequest{OutputPath: outPath}); err != nil {
				t.Fatalf("SaveImage failed after no-op TrimBorders: %v", err)
			}
		})
	}
}

func TestTrimBordersEmptyTrimIsNoOpDisc(t *testing.T) {
	cases := []struct {
		name string
		fill color.NRGBA
		bg   color.NRGBA
	}{
		{
			name: "AllWhiteDisc",
			fill: color.NRGBA{R: 255, G: 255, B: 255, A: 255},
			bg:   color.NRGBA{R: 255, G: 255, B: 255, A: 255},
		},
		{
			name: "AllBlackDisc",
			fill: color.NRGBA{R: 0, G: 0, B: 0, A: 255},
			bg:   color.NRGBA{R: 0, G: 0, B: 0, A: 255},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(200, 200)
			fillSolidNRGBA(a.currentImage, tc.fill)
			a.originalImage = raster.CloneNRGBA(a.currentImage)
			a.bgColor = tc.bg
			a.discCenterCutout = false
			if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 100, CenterY: 100, Radius: 50}); err != nil {
				t.Fatal(err)
			}
			a.redoStack = []undoEntry{{}}
			undoBefore := len(a.undoStack)
			redoBefore := len(a.redoStack)
			insetsBefore := a.discCropInsets
			wantBounds := a.warpedImage.Bounds()
			wantPix := append([]byte(nil), a.warpedImage.Pix...)

			res, err := a.TrimBorders()
			if err != nil {
				t.Fatalf("TrimBorders on %s failed: %v", tc.name, err)
			}
			if res.Changed {
				t.Fatalf("TrimBorders on %s reported Changed=true", tc.name)
			}
			if res.Width != wantBounds.Dx() || res.Height != wantBounds.Dy() {
				t.Fatalf("TrimBorders on %s dims = %dx%d, want %dx%d (must not collapse to 1x1)", tc.name, res.Width, res.Height, wantBounds.Dx(), wantBounds.Dy())
			}
			if a.warpedImage.Bounds() != wantBounds || !bytes.Equal(a.warpedImage.Pix, wantPix) {
				t.Fatalf("TrimBorders on %s mutated warpedImage: bounds=%v want %v", tc.name, a.warpedImage.Bounds(), wantBounds)
			}
			if a.discCropInsets != insetsBefore {
				t.Fatalf("TrimBorders on %s mutated discCropInsets: got %+v want %+v", tc.name, a.discCropInsets, insetsBefore)
			}
			if len(a.undoStack) != undoBefore {
				t.Fatalf("TrimBorders on %s pushed undo entry: before=%d after=%d", tc.name, undoBefore, len(a.undoStack))
			}
			if len(a.redoStack) != redoBefore {
				t.Fatalf("TrimBorders on %s cleared redo stack: before=%d after=%d", tc.name, redoBefore, len(a.redoStack))
			}
		})
	}
}

func TestTrimBordersUpscaledDiscSubSourcePixelBorderIsNoOp(t *testing.T) {
	a := newTestApp(200, 200)
	fillSolidNRGBA(a.currentImage, color.NRGBA{R: 120, G: 130, B: 140, A: 255})
	a.originalImage = raster.CloneNRGBA(a.currentImage)
	a.bgColor = color.NRGBA{R: 120, G: 130, B: 140, A: 255}
	a.discCenterCutout = false
	if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 100, CenterY: 100, Radius: 40}); err != nil {
		t.Fatal(err)
	}
	// 4x upscale: 1 output pixel rounds to 0 source pixels via discScaledLength.
	if _, err := a.ResizeImage(ResizeRequest{Width: 320, Height: 320}); err != nil {
		t.Fatal(err)
	}
	// Paint a 1px white border strip along every edge of warpedImage so TrimBorders
	// detects a 1px border on all four sides, each scaling to 0 source pixels.
	b := a.warpedImage.Bounds()
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	for x := b.Min.X; x < b.Max.X; x++ {
		a.warpedImage.SetNRGBA(x, b.Min.Y, white)
		a.warpedImage.SetNRGBA(x, b.Max.Y-1, white)
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		a.warpedImage.SetNRGBA(b.Min.X, y, white)
		a.warpedImage.SetNRGBA(b.Max.X-1, y, white)
	}

	a.redoStack = []undoEntry{{}}
	undoBefore := len(a.undoStack)
	redoBefore := len(a.redoStack)
	insetsBefore := a.discCropInsets
	beforePreview, err := a.imagePreviewURL(a.warpedImage)
	if err != nil {
		t.Fatal(err)
	}

	res, err := a.TrimBorders()
	if err != nil {
		t.Fatalf("TrimBorders failed: %v", err)
	}
	if res.Changed {
		t.Fatal("sub-source-pixel TrimBorders on upscaled disc reported Changed=true")
	}
	if res.Width != 320 || res.Height != 320 {
		t.Fatalf("dims = %dx%d, want 320x320", res.Width, res.Height)
	}
	if res.Preview != beforePreview {
		t.Fatalf("preview changed on sub-source-pixel no-op: got %q want %q", res.Preview, beforePreview)
	}
	if a.discCropInsets != insetsBefore {
		t.Fatalf("discCropInsets mutated: got %+v want %+v", a.discCropInsets, insetsBefore)
	}
	if len(a.undoStack) != undoBefore {
		t.Fatalf("sub-source-pixel TrimBorders pushed undo entry: before=%d after=%d", undoBefore, len(a.undoStack))
	}
	if len(a.redoStack) != redoBefore {
		t.Fatalf("sub-source-pixel TrimBorders cleared redo stack: before=%d after=%d", redoBefore, len(a.redoStack))
	}
}

func TestTrimBordersUpscaledDiscAtMinimumSourcePixelIsNoOp(t *testing.T) {
	a := newTestApp(200, 200)
	fillSolidNRGBA(a.currentImage, color.NRGBA{R: 120, G: 130, B: 140, A: 255})
	a.originalImage = raster.CloneNRGBA(a.currentImage)
	a.bgColor = color.NRGBA{R: 120, G: 130, B: 140, A: 255}
	a.discCenterCutout = false
	if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 100, CenterY: 100, Radius: 40}); err != nil {
		t.Fatal(err)
	}
	// Leave only 1 unscaled source column (curKeep.Dx() == 1), then upscale 3x -> 3x240.
	if _, err := a.Crop(CropRequest{Direction: "left", Amount: 79}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ResizeImage(ResizeRequest{Width: 3, Height: 240}); err != nil {
		t.Fatal(err)
	}
	// Paint the left 2 of 3 columns white so left=2, right=3 (non-empty in output pixels),
	// which rounds to insetLeft=1 >= curKeep.Dx() (1) and would collapse the remaining source column.
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 0; y < 240; y++ {
		a.warpedImage.SetNRGBA(0, y, white)
		a.warpedImage.SetNRGBA(1, y, white)
	}

	undoBefore := len(a.undoStack)
	insetsBefore := a.discCropInsets
	res, err := a.TrimBorders()
	if err != nil {
		t.Fatalf("TrimBorders failed: %v", err)
	}
	if res.Changed {
		t.Fatal("TrimBorders that would collapse 1px disc source reported Changed=true")
	}
	if a.discCropInsets != insetsBefore {
		t.Fatalf("discCropInsets mutated: got %+v want %+v", a.discCropInsets, insetsBefore)
	}
	if len(a.undoStack) != undoBefore {
		t.Fatalf("collapsing disc TrimBorders pushed undo entry: before=%d after=%d", undoBefore, len(a.undoStack))
	}
}

func TestTrimBordersNormalBehaviorNonDiscAndDisc(t *testing.T) {
	t.Run("NonDisc", func(t *testing.T) {
		a := newTestApp(80, 60)
		fillSolidNRGBA(a.currentImage, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		interior := color.NRGBA{R: 90, G: 140, B: 200, A: 255}
		// Leave borders: top=4, bottom=6 (y in [4,54)), left=5, right=7 (x in [5,73)).
		for y := 4; y < 54; y++ {
			for x := 5; x < 73; x++ {
				a.currentImage.SetNRGBA(x, y, interior)
			}
		}
		a.originalImage = raster.CloneNRGBA(a.currentImage)
		if _, err := a.SkipCrop(); err != nil {
			t.Fatal(err)
		}
		undoBefore := len(a.undoStack)

		res, err := a.TrimBorders()
		if err != nil {
			t.Fatalf("TrimBorders failed: %v", err)
		}
		if !res.Changed {
			t.Fatal("expected Changed=true for bordered image")
		}
		if res.Width != 68 || res.Height != 50 {
			t.Fatalf("trimmed dims = %dx%d, want 68x50", res.Width, res.Height)
		}
		if a.warpedImage.Bounds() != image.Rect(0, 0, 68, 50) {
			t.Fatalf("warpedImage bounds = %v, want 68x50", a.warpedImage.Bounds())
		}
		if got := a.warpedImage.NRGBAAt(0, 0); got != interior {
			t.Fatalf("trimmed pixel (0,0) = %+v, want %+v", got, interior)
		}
		if len(a.undoStack) != undoBefore+1 {
			t.Fatalf("undo depth = %d, want %d", len(a.undoStack), undoBefore+1)
		}

		// Undo restores original 80x60; Redo restores 68x50.
		if _, err := a.Undo(); err != nil {
			t.Fatal(err)
		}
		if a.warpedImage.Bounds() != image.Rect(0, 0, 80, 60) {
			t.Fatalf("after Undo bounds = %v, want 80x60", a.warpedImage.Bounds())
		}
		if _, err := a.Redo(); err != nil {
			t.Fatal(err)
		}
		if a.warpedImage.Bounds() != image.Rect(0, 0, 68, 50) {
			t.Fatalf("after Redo bounds = %v, want 68x50", a.warpedImage.Bounds())
		}
	})

	t.Run("Disc", func(t *testing.T) {
		a := newTestApp(240, 240)
		// Fill interior with medium color and white background around disc so white corner
		// strips outside the circular mask (top/bottom/left/right) get trimmed cleanly.
		fillSolidNRGBA(a.currentImage, color.NRGBA{R: 110, G: 120, B: 130, A: 255})
		a.originalImage = raster.CloneNRGBA(a.currentImage)
		a.bgColor = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
		a.featherSize = 20
		a.discCenterCutout = false
		if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 120, CenterY: 120, Radius: 80}); err != nil {
			t.Fatal(err)
		}
		beforeBounds := a.warpedImage.Bounds()
		undoBefore := len(a.undoStack)

		res, err := a.TrimBorders()
		if err != nil {
			t.Fatalf("disc TrimBorders failed: %v", err)
		}
		if !res.Changed {
			t.Fatal("expected Changed=true for bordered disc")
		}
		trimmedBounds := a.warpedImage.Bounds()
		if trimmedBounds.Dx() >= beforeBounds.Dx() && trimmedBounds.Dy() >= beforeBounds.Dy() {
			t.Fatalf("disc TrimBorders did not shrink image: before=%v after=%v", beforeBounds, trimmedBounds)
		}
		if res.Width != trimmedBounds.Dx() || res.Height != trimmedBounds.Dy() {
			t.Fatalf("result dims %dx%d != warpedImage %v", res.Width, res.Height, trimmedBounds)
		}
		if len(a.undoStack) != undoBefore+1 {
			t.Fatalf("undo depth = %d, want %d", len(a.undoStack), undoBefore+1)
		}
		// Disc stays live and preserves trimmed dimensions on ShiftDisc.
		if _, err := a.ShiftDisc(ShiftDiscRequest{DX: 5, DY: -3}); err != nil {
			t.Fatal(err)
		}
		if a.warpedImage.Bounds() != trimmedBounds {
			t.Fatalf("ShiftDisc after TrimBorders changed dims: got %v want %v", a.warpedImage.Bounds(), trimmedBounds)
		}
		// Undo ShiftDisc then Undo TrimBorders restores original disc dims and zero insets.
		if _, err := a.Undo(); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Undo(); err != nil {
			t.Fatal(err)
		}
		if a.warpedImage.Bounds() != beforeBounds || a.discCropInsets != (discCropInsets{}) {
			t.Fatalf("Undo did not restore pre-trim disc: bounds=%v insets=%+v", a.warpedImage.Bounds(), a.discCropInsets)
		}
	})
}

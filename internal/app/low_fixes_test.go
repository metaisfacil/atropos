package app

import (
	"image"
	"testing"

	"atropos/internal/appapi"
)

func TestLowFixesAppValidationRedoAndUpscaledDiscCrop(t *testing.T) {
	t.Run("UpscaledDiscEdgeCropAtOneSourcePixelIsNoOp", func(t *testing.T) {
		a := newTestApp(120, 120)
		if _, err := a.DrawDisc(DiscDrawRequest{CenterX: 60, CenterY: 60, Radius: 20}); err != nil {
			t.Fatal(err)
		}
		// Upscale 3x (40x40 -> 120x120) and set insets so only 1 unscaled column remains (dx=1).
		if _, err := a.ResizeImage(ResizeRequest{Width: 120, Height: 120}); err != nil {
			t.Fatal(err)
		}
		a.discCropInsets.left = 39
		if _, err := a.redrawDisc(); err != nil {
			t.Fatal(err)
		}
		undoBefore := len(a.undoStack)
		insetsBefore := a.discCropInsets

		res, err := a.Crop(CropRequest{Direction: "left", Amount: 3})
		if err != nil {
			t.Fatalf("Crop error: %v", err)
		}
		if res.Changed {
			t.Fatal("expected Changed=false at 1 unscaled source pixel")
		}
		if len(a.undoStack) != undoBefore || a.discCropInsets != insetsBefore {
			t.Fatalf("no-op crop mutated undo (%d->%d) or insets (%+v->%+v)", undoBefore, len(a.undoStack), insetsBefore, a.discCropInsets)
		}
	})

	t.Run("SkipCropAndClickCornerPreserveRedoOnInvalidCalls", func(t *testing.T) {
		a := NewApp()
		a.redoStack = []undoEntry{{}}
		if _, err := a.SkipCrop(); err == nil {
			t.Fatal("expected error on unloaded SkipCrop")
		}
		if len(a.redoStack) != 1 {
			t.Fatal("unloaded SkipCrop wiped redoStack")
		}
		if _, err := a.ClickCorner(ClickCornerRequest{X: 10, Y: 10}); err == nil {
			t.Fatal("expected error on unloaded ClickCorner")
		}
		if len(a.redoStack) != 1 {
			t.Fatal("unloaded ClickCorner wiped redoStack")
		}

		// Tiny (<10x10) 4th corner click must reject warp without wiping redoStack.
		a2 := newTestApp(200, 200)
		a2.imageLoaded = true
		a2.selectedCorners = []image.Point{{50, 50}, {52, 50}, {52, 52}}
		a2.redoStack = []undoEntry{{}}
		if _, err := a2.ClickCorner(ClickCornerRequest{X: 50, Y: 52, Custom: true}); err == nil {
			t.Fatal("expected tiny 4th click to fail warp")
		}
		if len(a2.redoStack) != 1 {
			t.Fatal("rejected 4th ClickCorner wiped redoStack")
		}
	})

	t.Run("ProcessLinesNilOriginalAndInvalidDrawDisc", func(t *testing.T) {
		a := NewApp()
		a.lines = [][]image.Point{
			{{0, 0}, {10, 0}},
			{{10, 0}, {10, 10}},
			{{10, 10}, {0, 10}},
			{{0, 10}, {0, 0}},
		}
		if _, err := a.ProcessLines(); err == nil {
			t.Fatal("expected error when originalImage is nil")
		}

		a2 := newTestApp(100, 100)
		undoBefore := len(a2.undoStack)
		if _, err := a2.DrawDisc(DiscDrawRequest{CenterX: 50, CenterY: 50, Radius: 0}); err == nil {
			t.Fatal("expected error for non-positive disc radius")
		}
		if _, err := a2.DrawDisc(DiscDrawRequest{CenterX: 500, CenterY: 500, Radius: 10}); err == nil {
			t.Fatal("expected error for out-of-bounds disc")
		}
		if len(a2.undoStack) != undoBefore || a2.discRadius != 0 {
			t.Fatalf("invalid DrawDisc mutated state: undo=%d radius=%d", len(a2.undoStack), a2.discRadius)
		}
	})

	t.Run("ParseHexColorRejectsMalformedInputs", func(t *testing.T) {
		for _, bad := range []string{"#12345z", "# 1 2 3", "#12345g", "zzzzzz", "#12", "#1234567"} {
			if _, err := appapi.ParseHexColor(bad); err == nil {
				t.Fatalf("ParseHexColor(%q) succeeded, want error", bad)
			}
		}
		c, err := appapi.ParseHexColor("#1a2B3c")
		if err != nil || c.R != 0x1a || c.G != 0x2b || c.B != 0x3c || c.A != 255 {
			t.Fatalf("ParseHexColor(#1a2B3c) = %v, %v", c, err)
		}
	})
}

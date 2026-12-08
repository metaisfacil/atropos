package raster

import (
	"image"
	"image/color"
	"testing"
)

func TestResizeNRGBASubImageAndEmptyGuards(t *testing.T) {
	parent := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 40; x++ {
			parent.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 5), G: uint8(y * 5), B: 100, A: 255})
		}
	}
	subRect := image.Rect(10, 12, 30, 32)
	sub := parent.SubImage(subRect).(*image.NRGBA)
	tight := CropNRGBA(parent, subRect)

	got := ResizeNRGBA(sub, 10, 10)
	want := ResizeNRGBA(tight, 10, 10)
	for y := 0; y < 10; y++ {
		for x := 0; x < 10; x++ {
			if got.NRGBAAt(x, y) != want.NRGBAAt(x, y) {
				t.Fatalf("pixel (%d,%d) got %v want %v (sub-image offset bug)", x, y, got.NRGBAAt(x, y), want.NRGBAAt(x, y))
			}
		}
	}

	// Empty sources must not panic.
	empty := image.NewNRGBA(image.Rect(0, 0, 0, 0))
	out := ResizeNRGBA(empty, 8, 8)
	if out.Bounds() != image.Rect(0, 0, 8, 8) {
		t.Fatalf("empty ResizeNRGBA bounds = %v", out.Bounds())
	}
	g, rg := ResizeNRGBAToGrayPair(empty, 8, 8, 0)
	if g.Bounds() != image.Rect(0, 0, 8, 8) || rg.Bounds() != image.Rect(0, 0, 8, 8) {
		t.Fatalf("empty ResizeNRGBAToGrayPair bounds = %v, %v", g.Bounds(), rg.Bounds())
	}
}

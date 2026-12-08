package patchmatch

import (
	"context"
	"image"
	"image/color"
	"testing"
)

func TestFillPreservesAlphaOfUnmaskedPixels(t *testing.T) {
	const w, h = 64, 64
	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if x < 16 {
				a = 0 // fully transparent unmasked strip
			} else if y < 16 {
				a = 128 // semi-transparent unmasked strip
			}
			src.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x*3 + 40) % 256),
				G: uint8((y*4 + 60) % 256),
				B: 120,
				A: a,
			})
		}
	}

	mask := image.NewAlpha(image.Rect(0, 0, w, h))
	for y := 26; y < 38; y++ {
		for x := 26; x < 38; x++ {
			mask.SetAlpha(x, y, color.Alpha{A: 255})
		}
	}

	out, err := Fill(context.Background(), src, mask, 7, 3)
	if err != nil {
		t.Fatalf("Fill error: %v", err)
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if mask.AlphaAt(x, y).A != 0 {
				continue
			}
			got := out.NRGBAAt(x, y)
			want := src.NRGBAAt(x, y)
			if got != want {
				t.Fatalf("unmasked pixel (%d,%d) changed from %v to %v", x, y, want, got)
			}
		}
	}
}

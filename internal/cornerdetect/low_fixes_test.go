package cornerdetect

import (
	"context"
	"image"
	"image/color"
	"math"
	"testing"
)

func TestResizeGrayUpsampleSubImage(t *testing.T) {
	parent := image.NewGray(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			parent.SetGray(x, y, color.Gray{Y: uint8((x*7 + y*11) % 256)})
		}
	}
	subRect := image.Rect(8, 10, 18, 20)
	sub := parent.SubImage(subRect).(*image.Gray)
	tight := image.NewGray(image.Rect(0, 0, 10, 10))
	for y := 0; y < 10; y++ {
		for x := 0; x < 10; x++ {
			tight.SetGray(x, y, parent.GrayAt(8+x, 10+y))
		}
	}

	got := ResizeGray(sub, 20, 20)
	want := ResizeGray(tight, 20, 20)
	for y := 0; y < 20; y++ {
		for x := 0; x < 20; x++ {
			if got.GrayAt(x, y) != want.GrayAt(x, y) {
				t.Fatalf("pixel (%d,%d) got %v want %v", x, y, got.GrayAt(x, y), want.GrayAt(x, y))
			}
		}
	}
}

func TestHoughVerticalWrapDeduplicatesAcrossSignFlip(t *testing.T) {
	// Vertical line at x=200 votes into (theta=0°, rho=+200) and (theta=179°, rho=-200).
	l1 := boundaryLine{theta: 0, rho: 200, score: 100}
	l2 := boundaryLine{theta: 179 * math.Pi / 180, rho: -200, score: 80}
	if !houghLinesClose(l1.theta, l1.rho, l2.theta, l2.rho, 3*math.Pi/180, 9) {
		t.Fatal("expected near-vertical 0°/179° lines with opposite-sign rho to deduplicate")
	}
	merged := mergeBoundaryLine([]boundaryLine{l1}, l2)
	if len(merged) != 1 {
		t.Fatalf("mergeBoundaryLine kept %d lines, want 1", len(merged))
	}
}

func TestLineDerivedCornerProposalsLeadingNilEntryDoesNotPanic(t *testing.T) {
	// Build a crisp rectangle so >= 2 boundary lines are detected in the second image.
	img := image.NewGray(image.Rect(0, 0, 200, 200))
	for y := 40; y < 160; y++ {
		for x := 40; x < 160; x++ {
			img.SetGray(x, y, color.Gray{Y: 240})
		}
	}
	if _, err := LineDerivedCornerProposals(context.Background(), []*image.Gray{nil, img}, 20, 10); err != nil {
		t.Fatalf("LineDerivedCornerProposals with leading nil failed: %v", err)
	}
}

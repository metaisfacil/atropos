package imageops

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"math"
	"testing"

	"atropos/internal/raster"

	"atropos/internal/cornerdetect"
)

// ---- clamp / clampByte ----

func TestClamp_InRange(t *testing.T) {
	if v := clamp(5, 0, 10); v != 5 {
		t.Fatalf("expected 5, got %d", v)
	}
}

func TestClamp_BelowMin(t *testing.T) {
	if v := clamp(-3, 0, 10); v != 0 {
		t.Fatalf("expected 0, got %d", v)
	}
}

func TestResizeNRGBAToGrayPairMatchesIndependentResults(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 17, 13))
	for y := 0; y < 13; y++ {
		for x := 0; x < 17; x++ {
			src.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x*29 + y*7) % 256),
				G: uint8((x*11 + y*31) % 256),
				B: uint8((x*17 + y*19) % 256),
				A: 255,
			})
		}
	}
	accented, raw := raster.ResizeNRGBAToGrayPair(src, 7, 5, 20)
	wantAccented := raster.ResizeNRGBAToGray(src, 7, 5, 20)
	wantRaw := raster.ResizeNRGBAToGray(src, 7, 5, 0)
	if accented.Bounds() != wantAccented.Bounds() || !bytes.Equal(accented.Pix, wantAccented.Pix) {
		t.Fatal("paired accented output differs from independent conversion")
	}
	if raw.Bounds() != wantRaw.Bounds() || !bytes.Equal(raw.Pix, wantRaw.Pix) {
		t.Fatal("paired raw output differs from independent conversion")
	}
}

func TestClamp_AboveMax(t *testing.T) {
	if v := clamp(15, 0, 10); v != 10 {
		t.Fatalf("expected 10, got %d", v)
	}
}

func TestClamp_AtBoundaries(t *testing.T) {
	if v := clamp(0, 0, 10); v != 0 {
		t.Fatalf("expected 0, got %d", v)
	}
	if v := clamp(10, 0, 10); v != 10 {
		t.Fatalf("expected 10, got %d", v)
	}
}

func TestClampByte_Normal(t *testing.T) {
	if v := raster.ClampByte(128); v != 128 {
		t.Fatalf("expected 128, got %d", v)
	}
}

func TestClampByte_Negative(t *testing.T) {
	if v := raster.ClampByte(-50); v != 0 {
		t.Fatalf("expected 0, got %d", v)
	}
}

func TestClampByte_Over255(t *testing.T) {
	if v := raster.ClampByte(300); v != 255 {
		t.Fatalf("expected 255, got %d", v)
	}
}

func TestClampByte_Boundaries(t *testing.T) {
	if v := raster.ClampByte(0); v != 0 {
		t.Fatalf("expected 0, got %d", v)
	}
	if v := raster.ClampByte(255); v != 255 {
		t.Fatalf("expected 255, got %d", v)
	}
}

// ---- toNRGBA ----

func TestToNRGBA_Passthrough(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	src.SetNRGBA(1, 1, color.NRGBA{R: 200, G: 100, B: 50, A: 255})

	dst := raster.ToNRGBA(src)
	c := dst.NRGBAAt(1, 1)
	if c.R != 200 || c.G != 100 || c.B != 50 || c.A != 255 {
		t.Fatalf("expected (200,100,50,255), got %v", c)
	}
}

func TestToNRGBA_FromRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2, 2))
	src.SetRGBA(0, 0, color.RGBA{R: 128, G: 64, B: 32, A: 255})

	dst := raster.ToNRGBA(src)
	if dst.Bounds().Dx() != 2 || dst.Bounds().Dy() != 2 {
		t.Fatal("bounds mismatch")
	}
	c := dst.NRGBAAt(0, 0)
	if c.R != 128 || c.G != 64 || c.B != 32 {
		t.Fatalf("pixel mismatch: %v", c)
	}
}

// ---- raster.CloneNRGBA ----

func TestCloneImage_DeepCopy(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3, 3))
	src.SetNRGBA(1, 1, color.NRGBA{R: 255, G: 0, B: 0, A: 255})

	dst := raster.CloneNRGBA(src)

	// Modify original
	src.SetNRGBA(1, 1, color.NRGBA{R: 0, G: 255, B: 0, A: 255})

	// Clone should be unaffected
	c := dst.NRGBAAt(1, 1)
	if c.R != 255 || c.G != 0 {
		t.Fatal("raster.CloneNRGBA did not make a deep copy")
	}
}

func TestCloneImage_SameBounds(t *testing.T) {
	src := image.NewNRGBA(image.Rect(5, 10, 15, 20))
	dst := raster.CloneNRGBA(src)
	if dst.Bounds() != src.Bounds() {
		t.Fatalf("bounds differ: %v vs %v", src.Bounds(), dst.Bounds())
	}
}

// ---- raster.CropNRGBA ----

func TestSubImage_CorrectExtract(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	// Fill pixel (5,5) with a known colour
	src.SetNRGBA(5, 5, color.NRGBA{R: 42, G: 84, B: 126, A: 255})

	sub := raster.CropNRGBA(src, image.Rect(3, 3, 8, 8))
	if sub.Bounds().Dx() != 5 || sub.Bounds().Dy() != 5 {
		t.Fatalf("expected 5x5, got %dx%d", sub.Bounds().Dx(), sub.Bounds().Dy())
	}

	// Pixel (5,5) in src → (2,2) in sub
	c := sub.NRGBAAt(2, 2)
	if c.R != 42 || c.G != 84 || c.B != 126 {
		t.Fatalf("expected (42,84,126), got %v", c)
	}
}

func TestSubImage_ClampsToBounds(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 5, 5))
	sub := raster.CropNRGBA(src, image.Rect(-10, -10, 100, 100))
	// Should clamp to source bounds
	if sub.Bounds().Dx() != 5 || sub.Bounds().Dy() != 5 {
		t.Fatalf("expected 5x5, got %dx%d", sub.Bounds().Dx(), sub.Bounds().Dy())
	}
}

// ---- toGrayscale ----

func TestToGrayscale_White(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	gray := raster.ToGrayscale(src)
	if gray.GrayAt(0, 0).Y != 255 {
		t.Fatalf("white should become gray 255, got %d", gray.GrayAt(0, 0).Y)
	}
}

func TestToGrayscale_Black(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	// Default is all zeros (black, transparent) — set alpha
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
		}
	}
	gray := raster.ToGrayscale(src)
	if gray.GrayAt(0, 0).Y != 0 {
		t.Fatalf("black should become gray 0, got %d", gray.GrayAt(0, 0).Y)
	}
}

func TestToGrayscale_Dimensions(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 7, 13))
	gray := raster.ToGrayscale(src)
	if gray.Bounds().Dx() != 7 || gray.Bounds().Dy() != 13 {
		t.Fatalf("expected 7x13, got %dx%d", gray.Bounds().Dx(), gray.Bounds().Dy())
	}
}

// ---- applyAccentAdjustment ----

func TestApplyAccentAdjustment_Zero(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	src.SetNRGBA(0, 0, color.NRGBA{R: 100, G: 100, B: 100, A: 255})

	dst := applyAccentAdjustment(src, 0)
	c := dst.NRGBAAt(0, 0)
	if c.R != 100 || c.G != 100 || c.B != 100 {
		t.Fatalf("zero accent should be identity, got %v", c)
	}
}

func TestApplyAccentAdjustment_Positive(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	src.SetNRGBA(0, 0, color.NRGBA{R: 100, G: 100, B: 100, A: 255})

	dst := applyAccentAdjustment(src, 50)
	c := dst.NRGBAAt(0, 0)
	if c.R != 150 || c.G != 150 || c.B != 150 {
		t.Fatalf("expected (150,150,150), got %v", c)
	}
}

func TestApplyAccentAdjustment_ClampHigh(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	src.SetNRGBA(0, 0, color.NRGBA{R: 200, G: 200, B: 200, A: 255})

	dst := applyAccentAdjustment(src, 100)
	c := dst.NRGBAAt(0, 0)
	if c.R != 255 || c.G != 255 || c.B != 255 {
		t.Fatalf("should clamp to 255, got %v", c)
	}
}

func TestApplyAccentAdjustment_Negative(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	src.SetNRGBA(0, 0, color.NRGBA{R: 30, G: 30, B: 30, A: 255})

	dst := applyAccentAdjustment(src, -50)
	c := dst.NRGBAAt(0, 0)
	if c.R != 0 || c.G != 0 || c.B != 0 {
		t.Fatalf("should clamp to 0, got %v", c)
	}
}

func TestApplyAccentAdjustment_PreservesAlpha(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	src.SetNRGBA(0, 0, color.NRGBA{R: 100, G: 100, B: 100, A: 128})

	dst := applyAccentAdjustment(src, 20)
	if dst.NRGBAAt(0, 0).A != 128 {
		t.Fatal("accent adjustment should not change alpha")
	}
}

// ---- ApplyCLAHE ----

func TestApplyCLAHE_OutputRange(t *testing.T) {
	// Create a grayscale image with known values
	src := image.NewGray(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			src.SetGray(x, y, color.Gray{Y: uint8((x + y) * 4 % 256)})
		}
	}

	dst := ApplyCLAHE(src, 2.0, 8)

	if dst.Bounds().Dx() != 32 || dst.Bounds().Dy() != 32 {
		t.Fatal("CLAHE should preserve dimensions")
	}
}

func TestApplyCLAHE_UniformImage(t *testing.T) {
	// Uniform image: CLAHE should return all same value (or close to it)
	src := image.NewGray(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			src.SetGray(x, y, color.Gray{Y: 128})
		}
	}

	dst := ApplyCLAHE(src, 2.0, 8)

	// All pixels should still be close to the same value
	first := dst.GrayAt(0, 0).Y
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			diff := int(dst.GrayAt(x, y).Y) - int(first)
			if diff < -5 || diff > 5 {
				t.Fatalf("uniform input should produce near-uniform output; pixel (%d,%d) differs by %d", x, y, diff)
			}
		}
	}
}

// ---- goodFeaturesToTrack ----

func TestGoodFeaturesToTrack_BlackImage(t *testing.T) {
	// All black → no gradients → no corners
	gray := image.NewGray(image.Rect(0, 0, 64, 64))
	pts, _ := cornerdetect.Detect(context.Background(), gray, cornerdetect.Options{MaxCorners: 10, QualityLevel: 0.01, MinDistance: 10, BlockSize: 3})
	if len(pts) != 0 {
		t.Fatalf("expected 0 corners on blank image, got %d", len(pts))
	}
}

func TestGoodFeaturesToTrack_SingleCorner(t *testing.T) {
	// Draw a white square on black background — should detect corners
	gray := image.NewGray(image.Rect(0, 0, 64, 64))
	for y := 20; y < 44; y++ {
		for x := 20; x < 44; x++ {
			gray.SetGray(x, y, color.Gray{Y: 255})
		}
	}

	pts, _ := cornerdetect.Detect(context.Background(), gray, cornerdetect.Options{MaxCorners: 20, QualityLevel: 0.01, MinDistance: 5, BlockSize: 3})
	if len(pts) == 0 {
		t.Fatal("expected at least one corner on a white square")
	}
}

func TestGoodFeaturesToTrack_RespectsMaxCorners(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 64, 64))
	for y := 20; y < 44; y++ {
		for x := 20; x < 44; x++ {
			gray.SetGray(x, y, color.Gray{Y: 255})
		}
	}

	pts, _ := cornerdetect.Detect(context.Background(), gray, cornerdetect.Options{MaxCorners: 2, QualityLevel: 0.01, MinDistance: 5, BlockSize: 3})
	if len(pts) > 2 {
		t.Fatalf("expected at most 2 corners, got %d", len(pts))
	}
}

// ---- PerspectiveTransform ----

func TestPerspectiveTransform_IdentityMapping(t *testing.T) {
	// 10×10 image with a known pixel
	src := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for y := 0; y < 10; y++ {
		for x := 0; x < 10; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 25), G: uint8(y * 25), B: 128, A: 255})
		}
	}

	corners := [4]image.Point{{0, 0}, {9, 0}, {9, 9}, {0, 9}}
	dst := PerspectiveTransform(src, corners, corners, 10, 10)

	if dst.Bounds().Dx() != 10 || dst.Bounds().Dy() != 10 {
		t.Fatal("output size mismatch")
	}

	// Interior pixels should be approximately preserved (bilinear may shift by 1)
	c := dst.NRGBAAt(5, 5)
	// Expected: R≈125, G≈125, B=128
	if math.Abs(float64(c.R)-125) > 30 || math.Abs(float64(c.G)-125) > 30 {
		t.Fatalf("interior pixel (5,5) too far off: %v", c)
	}
}

func TestPerspectiveTransform_OutputDimensions(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 100, 100))
	srcPts := [4]image.Point{{10, 10}, {90, 10}, {90, 90}, {10, 90}}
	dstPts := [4]image.Point{{0, 0}, {50, 0}, {50, 80}, {0, 80}}

	out := PerspectiveTransform(src, srcPts, dstPts, 50, 80)
	if out.Bounds().Dx() != 50 || out.Bounds().Dy() != 80 {
		t.Fatalf("expected 50×80, got %d×%d", out.Bounds().Dx(), out.Bounds().Dy())
	}
}

// ---- Rotate90 ----

func TestRotate90_CW_Dimensions(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	dst := Rotate90(src, 1)
	// 4×2 rotated CW → 2×4
	if dst.Bounds().Dx() != 2 || dst.Bounds().Dy() != 4 {
		t.Fatalf("expected 2×4, got %d×%d", dst.Bounds().Dx(), dst.Bounds().Dy())
	}
}

func TestRotate90_CCW_Dimensions(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	dst := Rotate90(src, 0)
	if dst.Bounds().Dx() != 2 || dst.Bounds().Dy() != 4 {
		t.Fatalf("expected 2×4, got %d×%d", dst.Bounds().Dx(), dst.Bounds().Dy())
	}
}

func TestRotate90_CW_PixelPlacement(t *testing.T) {
	// 3×2 image: mark top-left red
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	src.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})

	dst := Rotate90(src, 1) // CW: (0,0) → (h-1-0, 0) = (1, 0) in 2×3 output
	c := dst.NRGBAAt(1, 0)
	if c.R != 255 {
		t.Fatalf("CW rotation: expected red at (1,0), got %v", c)
	}
}

func TestRotate90_FourRotationsIdentity(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	src.SetNRGBA(1, 0, color.NRGBA{R: 42, G: 84, B: 126, A: 255})

	r := src
	for i := 0; i < 4; i++ {
		r = Rotate90(r, 1)
	}

	// After 4 CW rotations, should be back to original
	c := r.NRGBAAt(1, 0)
	if c.R != 42 || c.G != 84 || c.B != 126 {
		t.Fatalf("4 CW rotations should be identity; pixel (1,0): %v", c)
	}
}

// ---- Rotate ----

func TestRotateArbitrary_ZeroDegrees(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	src.SetNRGBA(5, 5, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
	bg := color.NRGBA{R: 0, G: 0, B: 0, A: 255}

	dst := Rotate(src, 0, bg)
	c := dst.NRGBAAt(5, 5)
	if c.R != 200 || c.G != 100 || c.B != 50 {
		t.Fatalf("0° rotation should preserve pixels, got %v", c)
	}
}

func TestRotateArbitrary_PreservesDimensions(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 20, 30))
	bg := color.NRGBA{A: 255}
	dst := Rotate(src, 45, bg)
	if dst.Bounds().Dx() != 20 || dst.Bounds().Dy() != 30 {
		t.Fatalf("expected 20×30, got %d×%d", dst.Bounds().Dx(), dst.Bounds().Dy())
	}
}

func TestRotateArbitrary_360Degrees(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	src.SetNRGBA(5, 5, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
	bg := color.NRGBA{R: 0, G: 0, B: 0, A: 255}

	dst := Rotate(src, 360, bg)
	c := dst.NRGBAAt(5, 5)
	// Should be approximately the same (tiny floating point differences possible)
	if math.Abs(float64(c.R)-200) > 2 || math.Abs(float64(c.G)-100) > 2 {
		t.Fatalf("360° rotation should ≈ identity, got %v", c)
	}
}

// ---- ApplyCircularMask ----

func TestApplyCircularMask_CenterPixel(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 50, 50))
	for y := 0; y < 50; y++ {
		for x := 0; x < 50; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	bg := color.NRGBA{R: 0, G: 0, B: 0, A: 255}
	center := image.Pt(25, 25)

	dst := ApplyCircularMask(src, center, 20, 5, 0, bg)

	// Center should be unchanged (inside inner radius)
	c := dst.NRGBAAt(25, 25)
	if c.R != 200 || c.G != 100 || c.B != 50 {
		t.Fatalf("center pixel should be source colour, got %v", c)
	}
}

func TestApplyCircularMask_FarPixel(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 50, 50))
	for y := 0; y < 50; y++ {
		for x := 0; x < 50; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	bg := color.NRGBA{R: 0, G: 0, B: 0, A: 255}
	center := image.Pt(25, 25)

	dst := ApplyCircularMask(src, center, 10, 3, 0, bg)

	// Corner pixel (0,0) is far outside the fixed radius → should be bg
	c := dst.NRGBAAt(0, 0)
	if c.R != 0 || c.G != 0 || c.B != 0 {
		t.Fatalf("far pixel should be background, got %v", c)
	}
}

func TestApplyCircularMask_FeathersInwardFromFixedRadius(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 50, 50))
	for y := 0; y < 50; y++ {
		for x := 0; x < 50; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	bg := color.NRGBA{A: 255}
	center := image.Pt(25, 25)
	dst := ApplyCircularMask(src, center, 10, 4, 0, bg)

	// The image remains opaque through radius-featherSize.
	if got := dst.NRGBAAt(31, 25); got.R != 200 {
		t.Fatalf("pixel at inner feather edge should remain source colour, got %v", got)
	}
	// A point inside the fixed radius is partially blended.
	if got := dst.NRGBAAt(33, 25); got.R <= 0 || got.R >= 200 {
		t.Fatalf("pixel within feather should be blended, got %v", got)
	}
	// The fixed radius is the outer boundary regardless of feather size.
	if got := dst.NRGBAAt(35, 25); got.R != 0 || got.G != 0 || got.B != 0 {
		t.Fatalf("pixel at fixed radius should be background, got %v", got)
	}
}

func TestApplyCircularMask_FeatherWiderThanRadiusUsesAvailableRadius(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 30, 30))
	for y := 0; y < 30; y++ {
		for x := 0; x < 30; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: 200, A: 255})
		}
	}
	bg := color.NRGBA{A: 255}
	dst := ApplyCircularMask(src, image.Pt(15, 15), 5, 100, 0, bg)

	if got := dst.NRGBAAt(17, 15); got.R <= 0 || got.R >= 200 {
		t.Fatalf("oversized feather should transition across the available radius, got %v", got)
	}
	if got := dst.NRGBAAt(20, 15); got.R != 0 {
		t.Fatalf("oversized feather must not extend beyond the fixed radius, got %v", got)
	}
}

func TestApplyCircularMask_Dimensions(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 30, 40))
	bg := color.NRGBA{A: 255}
	dst := ApplyCircularMask(src, image.Pt(15, 20), 10, 5, 0, bg)
	if dst.Bounds().Dx() != 30 || dst.Bounds().Dy() != 40 {
		t.Fatal("dimensions should match source")
	}
}

func TestCircularMaskAlphaOverlappingOuterAndCutoutFeather(t *testing.T) {
	// Case 1: outer feather reaches inside center cutout (innerR=50 < cutoutR=60).
	m1 := NewCircularMask(150, 100, 60)
	for d := 0.0; d <= 60.0; d += 5.0 {
		if got := m1.Alpha(d * d); got != 0 {
			t.Fatalf("m1.Alpha(d=%.1f) = %v, want 0 strictly inside center cutout", d, got)
		}
	}
	// Smoothly rises after cutoutR then falls back to 0 at outerR, never jumping.
	if got := m1.Alpha(150 * 150); got != 0 {
		t.Fatalf("m1.Alpha(outerR) = %v, want 0", got)
	}

	// Case 2: cutout feather and outer feather overlap (cutoutR=100, innerR=140, cutoutFeatherR=160).
	m2 := NewCircularMask(200, 60, 100)
	prev := m2.Alpha(100 * 100)
	if prev != 0 {
		t.Fatalf("m2.Alpha(cutoutR) = %v, want 0", prev)
	}
	for d := 101; d <= 200; d++ {
		cur := m2.Alpha(float64(d * d))
		if cur < 0 || cur > 1 {
			t.Fatalf("m2.Alpha(%d) = %v out of [0,1]", d, cur)
		}
		if math.Abs(cur-prev) > 0.05 {
			t.Fatalf("discontinuity in m2.Alpha between d=%d (%v) and d=%d (%v)", d-1, prev, d, cur)
		}
		prev = cur
	}
}

// ---- DrawFilledCircle ----

func TestDrawFilledCircle_CenterColoured(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 20, 20))
	c := color.NRGBA{R: 255, G: 0, B: 0, A: 255}
	DrawFilledCircle(img, image.Pt(10, 10), 5, c)

	// Centre should be red
	got := img.NRGBAAt(10, 10)
	if got.R != 255 {
		t.Fatalf("center should be red, got %v", got)
	}
}

func TestDrawFilledCircle_OutsideUnchanged(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 20, 20))
	c := color.NRGBA{R: 255, G: 0, B: 0, A: 255}
	DrawFilledCircle(img, image.Pt(10, 10), 3, c)

	// Far corner should be untouched (transparent black)
	got := img.NRGBAAt(0, 0)
	if got.R != 0 || got.G != 0 || got.B != 0 {
		t.Fatalf("outside pixel should be unchanged, got %v", got)
	}
}

func TestDrawFilledCircle_EdgePixels(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 20, 20))
	c := color.NRGBA{R: 255, G: 0, B: 0, A: 255}
	DrawFilledCircle(img, image.Pt(10, 10), 5, c)

	// Pixel exactly at radius (5,0 offset) should be included (5²+0²=25 ≤ 25)
	got := img.NRGBAAt(15, 10)
	if got.R != 255 {
		t.Fatalf("pixel at exact radius should be filled, got %v", got)
	}
}

// ---- resizeGray ----

func TestResizeGray_Dimensions(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 100, 80))
	dst := cornerdetect.ResizeGray(src, 50, 40)
	if dst.Bounds().Dx() != 50 || dst.Bounds().Dy() != 40 {
		t.Fatalf("expected 50×40, got %d×%d", dst.Bounds().Dx(), dst.Bounds().Dy())
	}
}

func TestResizeGray_Upscale(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 2, 2))
	src.SetGray(0, 0, color.Gray{Y: 100})
	src.SetGray(1, 0, color.Gray{Y: 200})
	src.SetGray(0, 1, color.Gray{Y: 50})
	src.SetGray(1, 1, color.Gray{Y: 150})

	dst := cornerdetect.ResizeGray(src, 4, 4)
	if dst.Bounds().Dx() != 4 || dst.Bounds().Dy() != 4 {
		t.Fatal("upscale dimensions wrong")
	}

	// Top-left quadrant should map to (0,0) = 100
	if dst.GrayAt(0, 0).Y != 100 {
		t.Fatalf("expected 100, got %d", dst.GrayAt(0, 0).Y)
	}
}

func TestResizeGray_ZeroSize(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 10, 10))
	dst := cornerdetect.ResizeGray(src, 0, 0)
	// Should return src unchanged
	if dst.Bounds().Dx() != 10 {
		t.Fatal("zero-size resize should return original")
	}
}

func TestResizeGray_PreservesContent(t *testing.T) {
	// 4×4 all white → resize to 2×2 → should still be white
	src := image.NewGray(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			src.SetGray(x, y, color.Gray{Y: 255})
		}
	}
	dst := cornerdetect.ResizeGray(src, 2, 2)
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			if dst.GrayAt(x, y).Y != 255 {
				t.Fatalf("pixel (%d,%d) should be 255", x, y)
			}
		}
	}
}

// ---- resizeNRGBA ----

func TestResizeNRGBA_Dimensions(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 100, 200))
	dst := raster.ResizeNRGBA(src, 50, 100)
	if dst.Bounds().Dx() != 50 || dst.Bounds().Dy() != 100 {
		t.Fatalf("expected 50x100, got %dx%d", dst.Bounds().Dx(), dst.Bounds().Dy())
	}
}

func TestResizeNRGBA_ZeroSize(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	dst := raster.ResizeNRGBA(src, 0, 0)
	if dst.Bounds().Dx() != 10 {
		t.Fatal("zero-size resize should return original")
	}
}

func TestResizeNRGBA_PreservesColor(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	red := color.NRGBA{R: 255, G: 0, B: 0, A: 255}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			src.SetNRGBA(x, y, red)
		}
	}
	dst := raster.ResizeNRGBA(src, 2, 2)
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			c := dst.NRGBAAt(x, y)
			if c.R != 255 || c.G != 0 || c.B != 0 || c.A != 255 {
				t.Fatalf("pixel (%d,%d) = %v, want red", x, y, c)
			}
		}
	}
}

func TestRotateQuarterTurnsAndRotate180(t *testing.T) {
	const w, h = 7, 5
	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 30), G: uint8(y * 40), B: uint8(x + y), A: 255})
		}
	}

	got180 := Rotate180(src)
	want180 := Rotate90(Rotate90(src, 1), 1)
	if got180.Bounds() != want180.Bounds() || !bytes.Equal(got180.Pix, want180.Pix) {
		t.Fatal("Rotate180 differs from two clockwise Rotate90 passes")
	}

	if RotateQuarterTurns(nil, 1) != nil {
		t.Fatal("RotateQuarterTurns(nil, 1) != nil")
	}
	for _, s := range []int{0, 4, -4} {
		if got := RotateQuarterTurns(src, s); got != src {
			t.Fatalf("RotateQuarterTurns(src, %d) should return src unchanged", s)
		}
	}
	for _, s := range []int{1, 5, -3} {
		got := RotateQuarterTurns(src, s)
		want := Rotate90(src, 1)
		if got.Bounds() != want.Bounds() || !bytes.Equal(got.Pix, want.Pix) {
			t.Fatalf("RotateQuarterTurns(src, %d) differs from 90° CW", s)
		}
	}
	for _, s := range []int{2, -2} {
		got := RotateQuarterTurns(src, s)
		if got.Bounds() != want180.Bounds() || !bytes.Equal(got.Pix, want180.Pix) {
			t.Fatalf("RotateQuarterTurns(src, %d) differs from 180°", s)
		}
	}
	for _, s := range []int{3, -1} {
		got := RotateQuarterTurns(src, s)
		want := Rotate90(src, -1)
		if got.Bounds() != want.Bounds() || !bytes.Equal(got.Pix, want.Pix) {
			t.Fatalf("RotateQuarterTurns(src, %d) differs from 270° CW", s)
		}
	}
}

// TestImageOpsNonZeroRectOriginSafety verifies every imageops pixel transform
// handles strided sub-images with non-zero Rect.Min identically to tightly
// packed zero-origin images (guarding against raw y*Stride or unshifted
// coordinate bugs).
func TestImageOpsNonZeroRectOriginSafety(t *testing.T) {
	parent := image.NewNRGBA(image.Rect(0, 0, 64, 52))
	for y := 0; y < 52; y++ {
		for x := 0; x < 64; x++ {
			parent.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x*7 + y*3 + 19) % 256),
				G: uint8((x*5 + y*11 + 41) % 256),
				B: uint8((x*13 + y*2 + 73) % 256),
				A: uint8(100 + ((x + y) % 156)),
			})
		}
	}
	subRect := image.Rect(7, 9, 47, 39)
	sub := parent.SubImage(subRect).(*image.NRGBA)
	tight := raster.CropNRGBA(parent, subRect)

	assertNRGBAMatch := func(name string, got, want *image.NRGBA) {
		t.Helper()
		gb, wb := got.Bounds(), want.Bounds()
		if gb.Dx() != wb.Dx() || gb.Dy() != wb.Dy() {
			t.Fatalf("%s: size %v != %v", name, gb.Size(), wb.Size())
		}
		for y := 0; y < wb.Dy(); y++ {
			for x := 0; x < wb.Dx(); x++ {
				gc := got.NRGBAAt(gb.Min.X+x, gb.Min.Y+y)
				wc := want.NRGBAAt(wb.Min.X+x, wb.Min.Y+y)
				if gc != wc {
					t.Fatalf("%s: pixel (%d,%d) got %v want %v", name, x, y, gc, wc)
				}
			}
		}
	}

	assertNRGBAMatch("CloneNRGBA", raster.CloneNRGBA(sub), tight)
	assertNRGBAMatch("ApplyLevels", ApplyLevels(sub, 20, 220), ApplyLevels(tight, 20, 220))

	subBp, subWp := AutoContrastPoints(sub)
	tightBp, tightWp := AutoContrastPoints(tight)
	if subBp != tightBp || subWp != tightWp {
		t.Fatalf("AutoContrastPoints: sub=(%d,%d) tight=(%d,%d)", subBp, subWp, tightBp, tightWp)
	}

	assertNRGBAMatch("Rotate90(CW)", Rotate90(sub, 1), Rotate90(tight, 1))
	assertNRGBAMatch("Rotate90(CCW)", Rotate90(sub, 0), Rotate90(tight, 0))
	assertNRGBAMatch("Rotate180", Rotate180(sub), Rotate180(tight))
	bg := color.NRGBA{R: 12, G: 34, B: 56, A: 255}
	assertNRGBAMatch("Rotate(17.5)", Rotate(sub, 17.5, bg), Rotate(tight, 17.5, bg))
	assertNRGBAMatch("ApplyCircularMask", ApplyCircularMask(sub, image.Pt(20, 15), 14, 3, 4, bg), ApplyCircularMask(tight, image.Pt(20, 15), 14, 3, 4, bg))

	grayParent := image.NewGray(image.Rect(0, 0, 64, 52))
	for y := 0; y < 52; y++ {
		for x := 0; x < 64; x++ {
			grayParent.SetGray(x, y, color.Gray{Y: uint8((x*9 + y*5 + 31) % 256)})
		}
	}
	graySub := grayParent.SubImage(subRect).(*image.Gray)
	grayTight := image.NewGray(image.Rect(0, 0, subRect.Dx(), subRect.Dy()))
	for y := 0; y < subRect.Dy(); y++ {
		for x := 0; x < subRect.Dx(); x++ {
			grayTight.SetGray(x, y, grayParent.GrayAt(subRect.Min.X+x, subRect.Min.Y+y))
		}
	}
	assertGrayMatch := func(name string, got, want *image.Gray) {
		t.Helper()
		if got.Bounds() != want.Bounds() || !bytes.Equal(got.Pix, want.Pix) {
			t.Fatalf("%s: gray output mismatch on non-zero-origin sub-image", name)
		}
	}
	assertGrayMatch("StretchGrayPercentiles", StretchGrayPercentiles(graySub, 0.05, 0.95), StretchGrayPercentiles(grayTight, 0.05, 0.95))
	assertGrayMatch("ApplyCLAHE", ApplyCLAHE(graySub, 2.0, 8), ApplyCLAHE(grayTight, 2.0, 8))
}

func TestPerspectiveTransformClampsOOBWithoutSawtoothAndHandles1pxSource(t *testing.T) {
	// 1. OOB clamping must replicate edge pixels cleanly without repeating 1px sawtooth blends.
	src := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		src.SetNRGBA(0, y, color.NRGBA{R: 10, G: 0, B: 0, A: 255})
		src.SetNRGBA(1, y, color.NRGBA{R: 100, G: 0, B: 0, A: 255})
		src.SetNRGBA(2, y, color.NRGBA{R: 180, G: 0, B: 0, A: 255})
		src.SetNRGBA(3, y, color.NRGBA{R: 250, G: 0, B: 0, A: 255})
	}
	// Map dst [0..12] x [0..4] onto src [-4..8] x [0..4] so left margin is sx < 0 and right margin is sx >= 3.
	srcPts := [4]image.Point{{-4, 0}, {8, 0}, {8, 4}, {-4, 4}}
	dstPts := [4]image.Point{{0, 0}, {12, 0}, {12, 4}, {0, 4}}
	dst := PerspectiveTransform(src, srcPts, dstPts, 12, 4)

	for x := 0; x < 4; x++ {
		if got := dst.NRGBAAt(x, 2).R; got != 10 {
			t.Fatalf("left OOB pixel x=%d got R=%d, want constant edge 10 (sawtooth artifact)", x, got)
		}
	}
	for x := 8; x < 12; x++ {
		if got := dst.NRGBAAt(x, 2).R; got != 250 {
			t.Fatalf("right OOB pixel x=%d got R=%d, want constant edge 250 (sawtooth/mis-sampled rightmost column)", x, got)
		}
	}

	// 2. 1px-wide and 1px-tall sources must not panic.
	oneCol := image.NewNRGBA(image.Rect(0, 0, 1, 5))
	for y := 0; y < 5; y++ {
		oneCol.SetNRGBA(0, y, color.NRGBA{R: 77, G: 88, B: 99, A: 255})
	}
	outCol := PerspectiveTransform(oneCol, [4]image.Point{{0, 0}, {1, 0}, {1, 5}, {0, 5}}, [4]image.Point{{0, 0}, {4, 0}, {4, 5}, {0, 5}}, 4, 5)
	if got := outCol.NRGBAAt(2, 2); got != (color.NRGBA{R: 77, G: 88, B: 99, A: 255}) {
		t.Fatalf("1px-wide warp got %v, want {77 88 99 255}", got)
	}

	oneRow := image.NewNRGBA(image.Rect(0, 0, 5, 1))
	for x := 0; x < 5; x++ {
		oneRow.SetNRGBA(x, 0, color.NRGBA{R: 11, G: 22, B: 33, A: 255})
	}
	outRow := PerspectiveTransform(oneRow, [4]image.Point{{0, 0}, {5, 0}, {5, 1}, {0, 1}}, [4]image.Point{{0, 0}, {5, 0}, {5, 4}, {0, 4}}, 5, 4)
	if got := outRow.NRGBAAt(2, 2); got != (color.NRGBA{R: 11, G: 22, B: 33, A: 255}) {
		t.Fatalf("1px-tall warp got %v, want {11 22 33 255}", got)
	}
}

// TestPerspectiveTransformWithMaskFlagsOnlyTrueOOB guards the warp
// out-of-bounds fill: an in-image quadrilateral must flag nothing (previously
// the last source column/row was always flagged, painting a fill-colour strip
// along the right and bottom edges), true OOB margins must be flagged
// symmetrically, and both warp variants must sample pixel centres exactly
// (previously every pixel was shifted/blurred by half a pixel).
func TestPerspectiveTransformWithMaskFlagsOnlyTrueOOB(t *testing.T) {
	const w, h = 8, 6
	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 30), G: uint8(y * 40), B: 7, A: 255})
		}
	}

	full := [4]image.Point{{0, 0}, {w, 0}, {0, h}, {w, h}}
	out, mask := PerspectiveTransformWithMask(src, full, full, w, h)
	clamped := PerspectiveTransform(src, full, full, w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if mask.AlphaAt(x, y).A != 0 {
				t.Fatalf("identity warp flagged (%d,%d) as out of bounds", x, y)
			}
			want := src.NRGBAAt(x, y)
			if got := out.NRGBAAt(x, y); got != want {
				t.Fatalf("masked identity warp (%d,%d) = %v, want %v", x, y, got, want)
			}
			if got := clamped.NRGBAAt(x, y); got != want {
				t.Fatalf("clamped identity warp (%d,%d) = %v, want %v", x, y, got, want)
			}
		}
	}

	// Extend the quad 2px past the left and right edges and 1px past the
	// top and bottom: exactly those margins must be flagged.
	srcPts := [4]image.Point{{-2, -1}, {w + 2, -1}, {-2, h + 1}, {w + 2, h + 1}}
	dstPts := [4]image.Point{{0, 0}, {w + 4, 0}, {0, h + 2}, {w + 4, h + 2}}
	out2, mask2 := PerspectiveTransformWithMask(src, srcPts, dstPts, w+4, h+2)
	clamped2 := PerspectiveTransform(src, srcPts, dstPts, w+4, h+2)
	for y := 0; y < h+2; y++ {
		for x := 0; x < w+4; x++ {
			wantOOB := x < 2 || x >= w+2 || y < 1 || y >= h+1
			if gotOOB := mask2.AlphaAt(x, y).A != 0; gotOOB != wantOOB {
				t.Fatalf("partial warp (%d,%d) OOB=%v, want %v", x, y, gotOOB, wantOOB)
			}
			// Flagged pixels carry the edge-clamped sample, so an unfilled
			// mask degrades to edge clamp rather than transparent holes.
			if got, want := out2.NRGBAAt(x, y), clamped2.NRGBAAt(x, y); got != want {
				t.Fatalf("partial warp (%d,%d) masked=%v clamped=%v, want equal", x, y, got, want)
			}
		}
	}
}

package segment

import (
	"image"
	"image/color"
	"math"
	"testing"
)

// gridFromShape samples inside(x, y) (source coordinates) at every grid cell
// centre of a gw×gh grid covering a srcW×srcH source, producing logits of +4
// inside and -4 outside.
func gridFromShape(gw, gh, srcW, srcH int, inside func(x, y float64) bool) Grid {
	g := Grid{W: gw, H: gh, Logits: make([]float32, gw*gh)}
	for y := 0; y < gh; y++ {
		for x := 0; x < gw; x++ {
			sx := (float64(x) + 0.5) * float64(srcW) / float64(gw)
			sy := (float64(y) + 0.5) * float64(srcH) / float64(gh)
			if inside(sx, sy) {
				g.Logits[y*gw+x] = 4
			} else {
				g.Logits[y*gw+x] = -4
			}
		}
	}
	return g
}

func rotatedRectShape(r RotatedRect) func(x, y float64) bool {
	return func(x, y float64) bool { return r.Contains(Point{x, y}) }
}

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func TestExtractRecoversTiltedRectangle(t *testing.T) {
	const srcW, srcH = 2400, 1800
	want := RotatedRect{Center: Point{1100, 850}, Width: 1000, Height: 640, Angle: 12}
	g := gridFromShape(288, 288, srcW, srcH, rotatedRectShape(want))
	objs := Extract([]Instance{{Label: "photo", Score: 0.9, Grid: g}}, srcW, srcH, Options{})
	if len(objs) != 1 {
		t.Fatalf("got %d objects, want 1", len(objs))
	}
	got := objs[0].Rect
	if !near(got.Angle, want.Angle, 1.5) {
		t.Errorf("angle = %.2f, want ≈ %.2f", got.Angle, want.Angle)
	}
	if !near(got.Width, want.Width, 30) || !near(got.Height, want.Height, 30) {
		t.Errorf("size = %.1f×%.1f, want ≈ %.0f×%.0f", got.Width, got.Height, want.Width, want.Height)
	}
	if !near(got.Center.X, want.Center.X, 15) || !near(got.Center.Y, want.Center.Y, 15) {
		t.Errorf("center = (%.1f,%.1f), want ≈ (%.0f,%.0f)", got.Center.X, got.Center.Y, want.Center.X, want.Center.Y)
	}
	if objs[0].Label != "photo" || objs[0].Score != 0.9 {
		t.Errorf("label/score = %q/%v", objs[0].Label, objs[0].Score)
	}
	if objs[0].Rectangularity < 0.9 {
		t.Errorf("rectangularity = %.3f, want >= 0.9", objs[0].Rectangularity)
	}
}

func TestExtractNormalizesSteepTiltToSmallestRotation(t *testing.T) {
	const srcW, srcH = 2000, 2000
	// A portrait card tilted by 80° is the same rectangle as a landscape
	// card tilted by -10°; deskewing should rotate by the smaller angle.
	shape := RotatedRect{Center: Point{1000, 1000}, Width: 900, Height: 500, Angle: 80}
	g := gridFromShape(288, 288, srcW, srcH, rotatedRectShape(shape))
	objs := Extract([]Instance{{Label: "card", Score: 0.8, Grid: g}}, srcW, srcH, Options{})
	if len(objs) != 1 {
		t.Fatalf("got %d objects, want 1", len(objs))
	}
	got := objs[0].Rect
	if !near(got.Angle, -10, 1.5) {
		t.Fatalf("angle = %.2f, want ≈ -10", got.Angle)
	}
	if !near(got.Width, 500, 30) || !near(got.Height, 900, 30) {
		t.Fatalf("size = %.1f×%.1f, want ≈ 500×900", got.Width, got.Height)
	}
}

func TestExtractMergesOverlappingPromptsAndKeepsDistinctObjects(t *testing.T) {
	const srcW, srcH = 3000, 2000
	a := RotatedRect{Center: Point{700, 1000}, Width: 900, Height: 1200}
	b := RotatedRect{Center: Point{2200, 900}, Width: 1000, Height: 700, Angle: -7}
	instances := []Instance{
		{Label: "photo", Score: 0.7, Grid: gridFromShape(288, 288, srcW, srcH, rotatedRectShape(a))},
		{Label: "document", Score: 0.95, Grid: gridFromShape(288, 288, srcW, srcH, rotatedRectShape(a.Expand(-20)))},
		{Label: "card", Score: 0.6, Grid: gridFromShape(288, 288, srcW, srcH, rotatedRectShape(b))},
	}
	objs := Extract(instances, srcW, srcH, Options{})
	if len(objs) != 2 {
		t.Fatalf("got %d objects, want 2", len(objs))
	}
	// Reading order: the left object first.
	if objs[0].Rect.Center.X > objs[1].Rect.Center.X {
		t.Fatalf("objects not in reading order: %+v", objs)
	}
	if objs[0].Label != "document" || objs[0].Score != 0.95 {
		t.Errorf("merged object label/score = %q/%v, want document/0.95", objs[0].Label, objs[0].Score)
	}
	if len(objs[0].Labels) != 2 {
		t.Errorf("merged labels = %v, want 2 entries", objs[0].Labels)
	}
	if objs[1].Label != "card" {
		t.Errorf("second object label = %q, want card", objs[1].Label)
	}
}

func TestExtractDropsSpecksAndStrayFragments(t *testing.T) {
	const srcW, srcH = 2000, 2000
	main := RotatedRect{Center: Point{1000, 1000}, Width: 800, Height: 800}
	speck := RotatedRect{Center: Point{150, 150}, Width: 60, Height: 60}
	instances := []Instance{
		// Speck alone: longer side 60 px < 10% of 2000.
		{Label: "photo", Score: 0.9, Grid: gridFromShape(288, 288, srcW, srcH, rotatedRectShape(speck))},
		// Main object carrying a stray fragment far away.
		{Label: "photo", Score: 0.9, Grid: gridFromShape(288, 288, srcW, srcH, func(x, y float64) bool {
			return main.Contains(Point{x, y}) || RotatedRect{Center: Point{1850, 150}, Width: 40, Height: 40}.Contains(Point{x, y})
		})},
	}
	objs := Extract(instances, srcW, srcH, Options{})
	if len(objs) != 1 {
		t.Fatalf("got %d objects, want 1", len(objs))
	}
	if r := objs[0].Rect; !near(r.Width, 800, 30) || !near(r.Height, 800, 30) {
		t.Fatalf("stray fragment inflated the rect: %+v", r)
	}
}

func TestExtractKeepsDiscsAxisAligned(t *testing.T) {
	const srcW, srcH = 2000, 2000
	g := gridFromShape(288, 288, srcW, srcH, func(x, y float64) bool {
		return math.Hypot(x-1000, y-1000) <= 600
	})
	objs := Extract([]Instance{{Label: "disc", Score: 0.9, Grid: g}}, srcW, srcH, Options{})
	if len(objs) != 1 {
		t.Fatalf("got %d objects, want 1", len(objs))
	}
	if objs[0].Rect.Angle != 0 {
		t.Fatalf("disc angle = %.2f, want 0", objs[0].Rect.Angle)
	}
	if !objs[0].IsNonRectangular {
		t.Fatalf("disc should be flagged IsNonRectangular")
	}
	if !near(objs[0].Rect.Width, 1200, 30) {
		t.Fatalf("disc width = %.1f, want ≈ 1200", objs[0].Rect.Width)
	}
}

func TestObjectMaskCutoutOnWhiteAndClippedSides(t *testing.T) {
	const srcW, srcH = 400, 400
	src := image.NewNRGBA(image.Rect(0, 0, srcW, srcH))
	for y := 0; y < srcH; y++ {
		for x := 0; x < srcW; x++ {
			// Dark blue background, red circle in center.
			if math.Hypot(float64(x)-200, float64(y)-200) <= 100 {
				src.SetNRGBA(x, y, color.NRGBA{R: 220, G: 30, B: 30, A: 255})
			} else {
				src.SetNRGBA(x, y, color.NRGBA{R: 10, G: 20, B: 180, A: 255})
			}
		}
	}
	g := gridFromShape(200, 200, srcW, srcH, func(x, y float64) bool {
		return math.Hypot(x-200, y-200) <= 100
	})
	objs := Extract([]Instance{{Label: "disc", Score: 0.95, Grid: g}}, srcW, srcH, Options{})
	if len(objs) != 1 {
		t.Fatalf("got %d objects, want 1", len(objs))
	}
	obj := objs[0]
	if obj.ClippedSides != 0 {
		t.Fatalf("centered disc ClippedSides = %d, want 0", obj.ClippedSides)
	}
	cutout := obj.Mask.CutoutOnWhite(src, obj.Bounds, 200)
	// Corner pixel of disc bbox is outside the circle -> must be white, not blue background.
	corner := cutout.NRGBAAt(2, 2)
	if corner.R < 250 || corner.G < 250 || corner.B < 250 {
		t.Fatalf("cutout corner = %+v, want solid white", corner)
	}
	// Center pixel is inside the circle -> must preserve red disc color.
	mid := cutout.NRGBAAt(cutout.Bounds().Dx()/2, cutout.Bounds().Dy()/2)
	if mid.R < 200 || mid.B > 60 {
		t.Fatalf("cutout center = %+v, want red disc pixel", mid)
	}

	// Object touching top and left borders reports ClippedSides == 2.
	gClip := gridFromShape(200, 200, srcW, srcH, func(x, y float64) bool {
		return x < 180 && y < 180
	})
	clipped := Extract([]Instance{{Label: "card", Score: 0.9, Grid: gClip}}, srcW, srcH, Options{})
	if len(clipped) != 1 || clipped[0].ClippedSides != 2 {
		t.Fatalf("clipped object ClippedSides = %+v, want 2", clipped)
	}
}

func TestExpandPercentAndEnclosedHoles(t *testing.T) {
	r := RotatedRect{Center: Point{500, 500}, Width: 1000, Height: 500}
	got := r.ExpandPercent(2.0)
	if !near(got.Width, 1040, 1e-6) || !near(got.Height, 520, 1e-6) {
		t.Fatalf("ExpandPercent(2) = %.2f×%.2f, want 1040×520", got.Width, got.Height)
	}

	// Rectangular cassette with two enclosed reel holes reports HoleCount == 2.
	const srcW, srcH = 400, 400
	g := gridFromShape(200, 200, srcW, srcH, func(x, y float64) bool {
		if x < 60 || x > 340 || y < 110 || y > 290 {
			return false
		}
		if math.Hypot(x-145, y-200) < 22 || math.Hypot(x-255, y-200) < 22 {
			return false
		}
		return true
	})
	objs := Extract([]Instance{{Label: "cassette", Score: 0.9, Grid: g}}, srcW, srcH, Options{})
	if len(objs) != 1 {
		t.Fatalf("got %d objects, want 1", len(objs))
	}
	if objs[0].HoleCount != 2 {
		t.Fatalf("cassette HoleCount = %d, want 2", objs[0].HoleCount)
	}
}

func TestMinAreaRectOfRotatedSquare(t *testing.T) {
	sq := RotatedRect{Center: Point{50, 50}, Width: 40, Height: 40, Angle: 30}
	c := sq.Corners()
	r := MinAreaRect(ConvexHull(c[:]))
	if !near(r.Angle, 30, 1e-6) && !near(r.Angle, -60+90, 1e-6) {
		t.Fatalf("angle = %v, want 30", r.Angle)
	}
	if !near(r.Width, 40, 1e-6) || !near(r.Height, 40, 1e-6) {
		t.Fatalf("size = %v×%v, want 40×40", r.Width, r.Height)
	}
}

func TestCropRotatedAxisAlignedIsExactCopy(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 50, 40))
	for i := range src.Pix {
		src.Pix[i] = uint8(i * 7)
	}
	r := RotatedRect{Center: Point{20, 15}, Width: 10, Height: 6}
	out, oob := CropRotated(src, r)
	if out.Bounds().Dx() != 10 || out.Bounds().Dy() != 6 {
		t.Fatalf("size = %v", out.Bounds())
	}
	for y := 0; y < 6; y++ {
		for x := 0; x < 10; x++ {
			if out.NRGBAAt(x, y) != src.NRGBAAt(15+x, 12+y) {
				t.Fatalf("pixel (%d,%d) mismatch", x, y)
			}
			if oob.AlphaAt(x, y).A != 0 {
				t.Fatalf("pixel (%d,%d) flagged out of bounds", x, y)
			}
		}
	}
}

func TestCropRotatedDeskewsAndFlagsOutOfBounds(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 400, 400))
	red := color.NRGBA{R: 255, A: 255}
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	shape := RotatedRect{Center: Point{200, 200}, Width: 200, Height: 120, Angle: 20}
	for y := 0; y < 400; y++ {
		for x := 0; x < 400; x++ {
			if shape.Contains(Point{float64(x) + 0.5, float64(y) + 0.5}) {
				src.SetNRGBA(x, y, red)
			} else {
				src.SetNRGBA(x, y, white)
			}
		}
	}
	out, _ := CropRotated(src, shape.Expand(-3))
	b := out.Bounds()
	if b.Dx() != 194 || b.Dy() != 114 {
		t.Fatalf("size = %v", b)
	}
	nonRed := 0
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			if c := out.NRGBAAt(x, y); c.G > 40 {
				nonRed++
			}
		}
	}
	if nonRed > 0 {
		t.Fatalf("%d non-red pixels inside the deskewed crop", nonRed)
	}

	// A rectangle hanging off the left edge flags the outside part.
	edge := RotatedRect{Center: Point{10, 200}, Width: 60, Height: 20, Angle: 5}
	_, oob := CropRotated(src, edge)
	if oob.AlphaAt(0, 10).A == 0 || oob.AlphaAt(59, 10).A != 0 {
		t.Fatalf("out-of-bounds mask wrong: left=%d right=%d", oob.AlphaAt(0, 10).A, oob.AlphaAt(59, 10).A)
	}
}

func TestPointInPolygon(t *testing.T) {
	sq := []Point{{0, 0}, {10, 0}, {10, 10}, {0, 10}}
	if !PointInPolygon(Point{5, 5}, sq) || PointInPolygon(Point{15, 5}, sq) {
		t.Fatal("PointInPolygon wrong")
	}
}

func TestThumbnailBoundsLongSide(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1000, 500))
	th := Thumbnail(src, 200)
	if th.Bounds().Dx() != 200 || th.Bounds().Dy() != 100 {
		t.Fatalf("thumbnail size = %v", th.Bounds())
	}
	small := image.NewNRGBA(image.Rect(0, 0, 50, 20))
	if got := Thumbnail(small, 200).Bounds(); got.Dx() != 50 || got.Dy() != 20 {
		t.Fatalf("small thumbnail size = %v", got)
	}
}

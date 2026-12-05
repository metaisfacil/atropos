package sam3

import (
	"context"
	"image"
	"image/color"
	"math"
	"os"
	"strings"
	"testing"

	"atropos/internal/imageops"
)

func rotPt(p orientPoint, deg float64) orientPoint {
	rad := deg * math.Pi / 180.0
	s, c := math.Sin(rad), math.Cos(rad)
	return orientPoint{X: p.X*c - p.Y*s, Y: p.X*s + p.Y*c}
}

func TestUnclipExpandsAndPreservesAngle(t *testing.T) {
	// 40×10 rectangle: offset distance = area * ratio / perimeter = 400*1.4/100 = 5.6,
	// so each side grows by 2*5.6 = 11.2 -> 51.2 × 21.2.
	rect := []orientPoint{{0, 0}, {40, 0}, {40, 10}, {0, 10}}
	expanded := unclipPolygon(rect, 1.4)
	r, ok := fitMinAreaRect(expanded)
	if !ok {
		t.Fatal("fitMinAreaRect failed")
	}
	long := math.Max(r.w, r.h)
	short := math.Min(r.w, r.h)
	if math.Abs(long-51.2) > 1e-6 || math.Abs(short-21.2) > 1e-6 {
		t.Fatalf("expanded size = %.4f×%.4f, want 51.2×21.2", long, short)
	}

	for _, deg := range []float64{0, 12.5, 33, -20, 80} {
		rotated := make([]orientPoint, len(rect))
		for i, p := range rect {
			rotated[i] = rotPt(p, deg)
		}
		before, ok := fitMinAreaRect(rotated)
		if !ok {
			t.Fatalf("before rect failed at %v°", deg)
		}
		after, ok := fitMinAreaRect(unclipPolygon(rotated, 1.4))
		if !ok {
			t.Fatalf("after rect failed at %v°", deg)
		}
		if d := orientationDist(before.longAxisDeg(), after.longAxisDeg()); d > 1e-6 {
			t.Fatalf("unclip shifted angle at %v°: before=%.4f after=%.4f", deg, before.longAxisDeg(), after.longAxisDeg())
		}
	}
}

func TestRobustTextAngleRejectsOutliers(t *testing.T) {
	boxes := []TextBox{
		{Angle: 24.0, Length: 200},  // anchor (longest)
		{Angle: 26.0, Length: 150},  // inlier
		{Angle: 25.0, Length: 120},  // inlier
		{Angle: -60.0, Length: 100}, // outlier (vertical logo)
	}
	est, ok := RobustTextAngle(boxes, 10.0)
	if !ok {
		t.Fatal("RobustTextAngle returned !ok")
	}
	if est.Inliers != 3 || est.Total != 4 {
		t.Fatalf("inliers/total = %d/%d, want 3/4", est.Inliers, est.Total)
	}
	if math.Abs(est.Degrees-24.83) > 0.2 {
		t.Fatalf("consensus angle = %.2f°, want ≈ 24.8°", est.Degrees)
	}
	if math.Abs(est.Agreement-(470.0/570.0)) > 1e-6 {
		t.Fatalf("agreement = %.4f, want %.4f", est.Agreement, 470.0/570.0)
	}
}

func TestDBPostProcessExtractsTiltedTextBox(t *testing.T) {
	const pw, ph = 128, 128
	const cropW, cropH = 256, 128 // anisotropic 2:1 scale
	prob := make([]float32, pw*ph)

	// Draw a strong tilted text bar (~26.57° in prob-map space: slope dy/dx = 1/2).
	// When rescaled by sx=2, sy=1 into crop space, slope becomes 1/4 (~14.04°).
	cx, cy := 64.0, 64.0
	ang := math.Atan2(1.0, 2.0)
	ca, sa := math.Cos(ang), math.Sin(ang)
	for y := 0; y < ph; y++ {
		for x := 0; x < pw; x++ {
			dx, dy := float64(x)-cx, float64(y)-cy
			u := dx*ca + dy*sa
			v := -dx*sa + dy*ca
			if math.Abs(u) <= 24 && math.Abs(v) <= 4 {
				prob[y*pw+x] = 0.9
			}
		}
	}
	// Low-score blob (above dbThresh=0.2, below dbBoxThresh=0.45): must be dropped.
	for y := 8; y < 20; y++ {
		for x := 8; x < 32; x++ {
			prob[y*pw+x] = 0.3
		}
	}
	// Tiny speck (min side < 3): must be dropped.
	prob[110*pw+10] = 0.95
	prob[110*pw+11] = 0.95
	prob[111*pw+10] = 0.95

	boxes := dbPostProcess(prob, pw, ph, cropW, cropH)
	if len(boxes) != 1 {
		t.Fatalf("got %d boxes, want 1", len(boxes))
	}
	wantDeg := math.Atan2(1.0, 4.0) * 180.0 / math.Pi // ~14.04°
	if d := orientationDist(boxes[0].Angle, wantDeg); d > 2.0 {
		t.Fatalf("box angle = %.2f°, want ≈ %.2f° (anisotropic rescale)", boxes[0].Angle, wantDeg)
	}
	if boxes[0].Score < 0.8 {
		t.Fatalf("box score = %.3f, want >= 0.8", boxes[0].Score)
	}
}

func TestRotateAboutCenterNoCropWhiteDeskewsTiltedBar(t *testing.T) {
	// Horizontal black bar tilted +35° CW, then deskewed by angleDeg=+35°.
	measure := func(im *image.NRGBA) float64 {
		b := im.Bounds()
		var pts []orientPoint
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				if im.NRGBAAt(x, y).R < 128 {
					pts = append(pts, orientPoint{float64(x), float64(y)})
				}
			}
		}
		r, ok := fitMinAreaRect(pts)
		if !ok {
			t.Fatal("fitMinAreaRect failed")
		}
		return r.longAxisDeg()
	}

	bar := image.NewNRGBA(image.Rect(0, 0, 180, 110))
	for i := 0; i < len(bar.Pix); i += 4 {
		bar.Pix[i], bar.Pix[i+1], bar.Pix[i+2], bar.Pix[i+3] = 255, 255, 255, 255
	}
	for y := 51; y < 59; y++ {
		for x := 20; x < 160; x++ {
			bar.SetNRGBA(x, y, color.NRGBA{A: 255})
		}
	}
	// Passing -35 rotates the horizontal bar +35° CW.
	skewed := rotateAboutCenterNoCropWhite(bar, -35)
	est := measure(skewed)
	if orientationDist(est, 35) > 2.0 {
		t.Fatalf("skewed bar angle = %.2f°, want ≈ +35°", est)
	}
	deskewed := rotateAboutCenterNoCropWhite(skewed, est)
	after := measure(deskewed)
	if orientationDist(after, 0) > 2.0 {
		t.Fatalf("after deskew angle = %.2f°, want ≈ 0°", after)
	}
}

func TestSampleTextBoxIndices(t *testing.T) {
	boxes := make([]TextBox, 8)
	for i := range boxes {
		boxes[i] = TextBox{Length: float64((i + 1) * 10)}
	}
	picks := sampleTextBoxIndices(boxes)
	if len(picks) != textlineMaxSamples {
		t.Fatalf("got %d picks, want %d", len(picks), textlineMaxSamples)
	}
	// Longest two (indices 7, 6), median (3), shortest two (1, 0).
	want := []int{7, 6, 3, 1, 0}
	for i := range want {
		if picks[i] != want[i] {
			t.Fatalf("picks = %v, want %v", picks, want)
		}
	}
}

// Simple 5×7 uppercase bitmap font for synthetic E2E orientation tests.
var bitmapFont5x7 = map[rune][7]string{
	'A': {"..#..", ".#.#.", "#...#", "#####", "#...#", "#...#", "#...#"},
	'B': {"####.", "#...#", "#...#", "####.", "#...#", "#...#", "####."},
	'C': {".####", "#....", "#....", "#....", "#....", "#....", ".####"},
	'D': {"####.", "#...#", "#...#", "#...#", "#...#", "#...#", "####."},
	'E': {"#####", "#....", "#....", "####.", "#....", "#....", "#####"},
	'F': {"#####", "#....", "#....", "####.", "#....", "#....", "#...."},
	'G': {".####", "#....", "#....", "#..##", "#...#", "#...#", ".####"},
	'H': {"#...#", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"},
	'I': {".####", "..#..", "..#..", "..#..", "..#..", "..#..", ".####"},
	'K': {"#...#", "#..#.", "#.#..", "##...", "#.#..", "#..#.", "#...#"},
	'L': {"#....", "#....", "#....", "#....", "#....", "#....", "#####"},
	'M': {"#...#", "##.##", "#.#.#", "#...#", "#...#", "#...#", "#...#"},
	'N': {"#...#", "##..#", "#.#.#", "#..##", "#...#", "#...#", "#...#"},
	'O': {".###.", "#...#", "#...#", "#...#", "#...#", "#...#", ".###."},
	'P': {"####.", "#...#", "#...#", "####.", "#....", "#....", "#...."},
	'R': {"####.", "#...#", "#...#", "####.", "#.#..", "#..#.", "#...#"},
	'S': {".####", "#....", "#....", ".###.", "....#", "....#", "####."},
	'T': {"#####", "..#..", "..#..", "..#..", "..#..", "..#..", "..#.."},
	'U': {"#...#", "#...#", "#...#", "#...#", "#...#", "#...#", ".###."},
	'V': {"#...#", "#...#", "#...#", "#...#", ".#.#.", ".#.#.", "..#.."},
	'W': {"#...#", "#...#", "#...#", "#...#", "#.#.#", "##.##", "#...#"},
	'0': {".###.", "#..##", "#.#.#", "#.#.#", "##..#", "#...#", ".###."},
	'1': {"..#..", ".##..", "..#..", "..#..", "..#..", "..#..", ".###."},
	'2': {".###.", "#...#", "....#", "..##.", ".#...", "#....", "#####"},
	'4': {"...#.", "..##.", ".#.#.", "#..#.", "#####", "...#.", "...#."},
	' ': {".....", ".....", ".....", ".....", ".....", ".....", "....."},
}

func drawBitmapText(img *image.NRGBA, text string, x0, y0, scale int, col color.NRGBA) {
	b := img.Bounds()
	cx := x0
	for _, ch := range strings.ToUpper(text) {
		glyph, ok := bitmapFont5x7[ch]
		if !ok {
			glyph = bitmapFont5x7[' ']
		}
		for gy, row := range glyph {
			for gx, c := range row {
				if c != '#' {
					continue
				}
				for sy := 0; sy < scale; sy++ {
					for sx := 0; sx < scale; sx++ {
						px, py := cx+gx*scale+sx, y0+gy*scale+sy
						if px >= b.Min.X && px < b.Max.X && py >= b.Min.Y && py < b.Max.Y {
							img.SetNRGBA(px, py, col)
						}
					}
				}
			}
		}
		cx += 6 * scale
	}
}

func makeSyntheticDiscLabel() *image.NRGBA {
	const sz = 640
	img := image.NewNRGBA(image.Rect(0, 0, sz, sz))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 255, 255, 255, 255
	}
	cx, cy := float64(sz)/2, float64(sz)/2
	for y := 0; y < sz; y++ {
		for x := 0; x < sz; x++ {
			d := math.Hypot(float64(x)-cx, float64(y)-cy)
			if d <= 290 && d >= 52 {
				img.SetNRGBA(x, y, color.NRGBA{R: 235, G: 235, B: 230, A: 255})
			}
		}
	}
	ink := color.NRGBA{R: 20, G: 20, B: 25, A: 255}
	drawBitmapText(img, "COMPACT DISC", 150, 145, 5, ink)
	drawBitmapText(img, "DIGITAL AUDIO", 145, 200, 5, ink)
	drawBitmapText(img, "STEREO ALBUM", 155, 420, 5, ink)
	drawBitmapText(img, "TRACK LISTING", 145, 475, 5, ink)
	return img
}

// TestOrientE2E exercises the real PP-OCRv6 text detector, PP-LCNet textline
// 0°/180° classifier, and PP-LCNet document 0°/90°/180°/270° classifier on
// synthetic rotated disc and document images. Opt-in via ATROPOS_SAM3_E2E=1.
func TestOrientE2E(t *testing.T) {
	if os.Getenv("ATROPOS_SAM3_E2E") != "1" {
		t.Skip("set ATROPOS_SAM3_E2E=1 to run live orientation ONNX inference test")
	}
	cfg := DefaultConfig()
	if dev := strings.TrimSpace(os.Getenv("ATROPOS_SAM3_TEST_DEVICE")); dev != "" {
		cfg.Device = dev
	}

	ctx := context.Background()
	if err := EnsureOrientAssets(ctx, cfg, func(p Progress) {
		if p.Stage != "" {
			t.Logf("orient asset: %s (%d/%d)", p.Stage, p.Done, p.Total)
		}
	}); err != nil {
		t.Fatalf("EnsureOrientAssets: %v", err)
	}
	if st := CheckOrientAssets(cfg); !st.Ready {
		t.Fatalf("CheckOrientAssets not ready after EnsureOrientAssets: %+v", st)
	}

	ori, err := NewOrienter(cfg)
	if err != nil {
		t.Fatalf("NewOrienter: %v", err)
	}
	defer ori.Close()

	disc := makeSyntheticDiscLabel()
	// Rotate disc +24° CW (passing -24 to rotateAboutCenterNoCropWhite).
	tilted := rotateAboutCenterNoCropWhite(disc, -24)
	res, err := ori.Orient(ctx, OrientInput{Cutout: tilted, UseText: true}, nil)
	if err != nil {
		t.Fatalf("Orient(tilted disc): %v", err)
	}
	t.Logf("tilted disc (+24°): textDriven=%v angle=%.2f° turns=%d boxes=%d inliers=%d conf=%.2f",
		res.TextDriven, res.Angle, res.QuarterTurns, res.TextBoxes, res.TextInliers, res.Confidence)
	if !res.TextDriven {
		t.Fatalf("expected text-driven orientation on disc with text")
	}
	if orientationDist(res.Angle, 24.0) > 6.0 {
		t.Fatalf("tilted disc angle = %.2f°, want ≈ +24°", res.Angle)
	}
	if res.QuarterTurns != 0 {
		t.Fatalf("upright tilted disc got quarterTurns=%d, want 0", res.QuarterTurns)
	}

	// Rotate disc +204° CW (upside-down + 24° tilt).
	upsideDown := rotateAboutCenterNoCropWhite(disc, -204)
	resFlip, err := ori.Orient(ctx, OrientInput{Cutout: upsideDown, UseText: true}, nil)
	if err != nil {
		t.Fatalf("Orient(upside-down disc): %v", err)
	}
	t.Logf("upside-down disc (+204°): textDriven=%v angle=%.2f° turns=%d boxes=%d inliers=%d conf=%.2f",
		resFlip.TextDriven, resFlip.Angle, resFlip.QuarterTurns, resFlip.TextBoxes, resFlip.TextInliers, resFlip.Confidence)
	if !resFlip.TextDriven {
		t.Fatalf("expected text-driven orientation on upside-down disc")
	}
	if orientationDist(resFlip.Angle, 24.0) > 6.0 {
		t.Fatalf("upside-down disc angle = %.2f°, want ≈ +24°", resFlip.Angle)
	}
	if resFlip.QuarterTurns != 2 {
		t.Fatalf("upside-down disc got quarterTurns=%d, want 2 (180° flip)", resFlip.QuarterTurns)
	}

	// Rectangular document test (90° CW -> needs 3 CW turns / 270° CW to upright).
	doc := image.NewNRGBA(image.Rect(0, 0, 520, 680))
	for i := 0; i < len(doc.Pix); i += 4 {
		doc.Pix[i], doc.Pix[i+1], doc.Pix[i+2], doc.Pix[i+3] = 250, 250, 248, 255
	}
	ink := color.NRGBA{R: 25, G: 25, B: 25, A: 255}
	for i, line := range []string{
		"ALBUM BOOKLET",
		"TRACK 01 SONG",
		"TRACK 02 MUSIC",
		"RECORDED LIVE",
		"STEREO MASTER",
		"COMPACT DISC",
	} {
		drawBitmapText(doc, line, 40, 60+i*90, 5, ink)
	}
	docRes, err := ori.Orient(ctx, OrientInput{Cutout: doc, MaskAngle: 0, UseText: false}, nil)
	if err != nil {
		t.Fatalf("Orient(upright doc): %v", err)
	}
	t.Logf("upright doc: turns=%d conf=%.2f", docRes.QuarterTurns, docRes.Confidence)
	if docRes.QuarterTurns != 0 {
		t.Fatalf("upright doc got quarterTurns=%d, want 0", docRes.QuarterTurns)
	}

	doc180 := imageops.RotateQuarterTurns(doc, 2)
	doc180Res, err := ori.Orient(ctx, OrientInput{Cutout: doc180, MaskAngle: 0, UseText: false}, nil)
	if err != nil {
		t.Fatalf("Orient(180° doc): %v", err)
	}
	t.Logf("180° doc: turns=%d conf=%.2f", doc180Res.QuarterTurns, doc180Res.Confidence)
	if doc180Res.QuarterTurns != 2 {
		t.Fatalf("180° doc got quarterTurns=%d, want 2", doc180Res.QuarterTurns)
	}

	doc90CW := imageops.RotateQuarterTurns(doc, 1)
	doc90Res, err := ori.Orient(ctx, OrientInput{Cutout: doc90CW, MaskAngle: 0, UseText: false}, nil)
	if err != nil {
		t.Fatalf("Orient(90° CW doc): %v", err)
	}
	t.Logf("90° CW doc: turns=%d conf=%.2f", doc90Res.QuarterTurns, doc90Res.Confidence)
	if doc90Res.QuarterTurns != 3 {
		t.Fatalf("90° CW doc got quarterTurns=%d, want 3 (270° CW to upright)", doc90Res.QuarterTurns)
	}

	doc270CW := imageops.RotateQuarterTurns(doc, 3)
	doc270Res, err := ori.Orient(ctx, OrientInput{Cutout: doc270CW, MaskAngle: 0, UseText: false}, nil)
	if err != nil {
		t.Fatalf("Orient(270° CW doc): %v", err)
	}
	t.Logf("270° CW doc: turns=%d conf=%.2f", doc270Res.QuarterTurns, doc270Res.Confidence)
	if doc270Res.QuarterTurns != 1 {
		t.Fatalf("270° CW doc got quarterTurns=%d, want 1 (90° CW to upright)", doc270Res.QuarterTurns)
	}
}

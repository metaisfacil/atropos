package patchmatch

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

type gradientFixture struct {
	name     string
	original *image.NRGBA
	src      *image.NRGBA
	mask     *image.Alpha
}

func makeDiscRainbowFixture() gradientFixture {
	const w, h = 320, 260
	// Disc center sits off the bottom-left so the crop shows a curved quadrant
	// of the reflective data underside with a radial diffraction rainbow fan
	// plus subtle flatbed scanner sensor grain.
	cx, cy := -80.0, 340.0
	original := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx, dy := float64(x)-cx, float64(y)-cy
			r := math.Hypot(dx, dy)
			theta := math.Atan2(dy, dx) // roughly -1.35 .. -0.2 rad
			// Smooth metallic base with radial + angular specular falloff.
			base := 155.0 + 38.0*math.Sin((r-260.0)/95.0) + 28.0*math.Cos((theta+0.82)*3.2)
			// Diffraction rainbow bands sweeping radially across angle + subtle radius curve.
			phase := (theta+0.85)*9.5 + (r-260.0)*0.012
			rf := base + 52.0*math.Sin(phase)
			gf := base + 48.0*math.Sin(phase+2.094)
			bf := base + 56.0*math.Sin(phase+4.189)
			// Subtle flatbed scanner noise (+/- 2 code values).
			grain := float64(int(pmTestHash(uint32(x), uint32(y), 0x12345678)%5) - 2)
			original.SetNRGBA(x, y, color.NRGBA{
				R: byte(clampInt(int(math.Round(rf+grain)), 0, 255)),
				G: byte(clampInt(int(math.Round(gf+grain)), 0, 255)),
				B: byte(clampInt(int(math.Round(bf+grain)), 0, 255)),
				A: 255,
			})
		}
	}
	src := cloneNRGBA(original)
	mask := image.NewAlpha(src.Bounds())
	// Diagonal scratch stroke crossing the rainbow bands.
	paintCapsuleMask(mask, src, 115, 95, 205, 165, 11, color.NRGBA{R: 245, G: 245, B: 248, A: 255})
	return gradientFixture{name: "disc-rainbow-scratch", original: original, src: src, mask: mask}
}

func makeDiscSpecularDabFixture() gradientFixture {
	const w, h = 280, 240
	original := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// Curved glossy specular highlight (non-zero 2nd derivative / peak curvature)
			// with cool-silver to warm-magenta iridescent shift.
			nx := (float64(x) - 140.0) / 105.0
			ny := (float64(y) - 115.0) / 85.0
			gauss := math.Exp(-0.5 * (nx*nx + ny*ny))
			ramp := (float64(x) / float64(w)) * 55.0
			rf := 95.0 + 115.0*gauss + ramp*0.8
			gf := 102.0 + 108.0*gauss + ramp*0.35
			bf := 118.0 + 100.0*gauss + (55.0-ramp)*0.6
			grain := float64(int(pmTestHash(uint32(x), uint32(y), 0x87654321)%5) - 2)
			original.SetNRGBA(x, y, color.NRGBA{
				R: byte(clampInt(int(math.Round(rf+grain)), 0, 255)),
				G: byte(clampInt(int(math.Round(gf+grain)), 0, 255)),
				B: byte(clampInt(int(math.Round(bf+grain)), 0, 255)),
				A: 255,
			})
		}
	}
	src := cloneNRGBA(original)
	mask := image.NewAlpha(src.Bounds())
	// 36px circular smudge/dust dab on the curved highlight shoulder.
	paintCapsuleMask(mask, src, 152, 122, 152, 122, 18, color.NRGBA{R: 50, G: 48, B: 52, A: 255})
	return gradientFixture{name: "disc-specular-dab", original: original, src: src, mask: mask}
}

func makeDiscHubEdgeFixture() gradientFixture {
	const w, h = 300, 240
	// Sharp concentric hub boundary separating dark plastic clamping ring
	// from bright curved iridescent data surface, with a scratch crossing both.
	cx, cy := 150.0, 420.0
	const ringR = 300.0
	original := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx, dy := float64(x)-cx, float64(y)-cy
			r := math.Hypot(dx, dy)
			theta := math.Atan2(dy, dx)
			grain := float64(int(pmTestHash(uint32(x), uint32(y), 0x2468ace0)%5) - 2)
			if r < ringR {
				// Dark inner clamping hub with mild radial shading.
				v := 44.0 + 18.0*(r/ringR) + 12.0*math.Cos((theta+1.57)*4.0)
				original.SetNRGBA(x, y, color.NRGBA{
					R: byte(clampInt(int(math.Round(v+grain)), 0, 255)),
					G: byte(clampInt(int(math.Round(v+2+grain)), 0, 255)),
					B: byte(clampInt(int(math.Round(v+6+grain)), 0, 255)),
					A: 255,
				})
			} else {
				// Bright iridescent data zone.
				phase := (theta+1.57)*12.0 + (r-ringR)*0.015
				base := 175.0 + 25.0*math.Sin((r-ringR)/45.0)
				original.SetNRGBA(x, y, color.NRGBA{
					R: byte(clampInt(int(math.Round(base+42.0*math.Sin(phase)+grain)), 0, 255)),
					G: byte(clampInt(int(math.Round(base+38.0*math.Sin(phase+2.1)+grain)), 0, 255)),
					B: byte(clampInt(int(math.Round(base+44.0*math.Sin(phase+4.2)+grain)), 0, 255)),
					A: 255,
				})
			}
		}
	}
	src := cloneNRGBA(original)
	mask := image.NewAlpha(src.Bounds())
	// Scratch crossing the sharp hub ring into the rainbow data zone.
	paintCapsuleMask(mask, src, 130, 88, 172, 152, 10, color.NRGBA{R: 240, G: 240, B: 240, A: 255})
	return gradientFixture{name: "disc-hub-edge", original: original, src: src, mask: mask}
}

func makeLinearGradientFixture() gradientFixture {
	const w, h = 360, 300
	original := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// Matches synthetic-04-gradient style smooth ramp with subtle wave & micro-variation.
			v := 30.0 + 200.0*float64(x)/float64(w-1) + 12.0*math.Sin(float64(y)/18.0)
			grain := float64(int(pmTestHash(uint32(x), uint32(y), 0x13579bdf)%5) - 2)
			original.SetNRGBA(x, y, color.NRGBA{
				R: byte(clampInt(int(math.Round(v+grain)), 0, 255)),
				G: byte(clampInt(int(math.Round(v+float64(y)/12.0-10.0+grain)), 0, 255)),
				B: byte(clampInt(int(math.Round(v-float64(y)/15.0+12.0+grain)), 0, 255)),
				A: 255,
			})
		}
	}
	src := cloneNRGBA(original)
	mask := image.NewAlpha(src.Bounds())
	paintCapsuleMask(mask, src, 150, 130, 210, 172, 18, color.NRGBA{R: 25, G: 25, B: 25, A: 255})
	return gradientFixture{name: "linear-gradient-stroke", original: original, src: src, mask: mask}
}

func makeGradientWithGrainFixture() gradientFixture {
	const w, h = 280, 220
	// Steep gradient + strong paper-like grain (+/- 12) to ensure texture energy
	// is preserved while gradient seams disappear.
	original := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			base := 55.0 + 140.0*float64(x)/float64(w-1) + 30.0*float64(y)/float64(h-1)
			grain := float64(int(pmTestHash(uint32(x), uint32(y), 0xfeedface)%25) - 12)
			original.SetNRGBA(x, y, color.NRGBA{
				R: byte(clampInt(int(math.Round(base+grain)), 0, 255)),
				G: byte(clampInt(int(math.Round(base*0.96+grain)), 0, 255)),
				B: byte(clampInt(int(math.Round(base*0.90+grain)), 0, 255)),
				A: 255,
			})
		}
	}
	src := cloneNRGBA(original)
	mask := image.NewAlpha(src.Bounds())
	paintCapsuleMask(mask, src, 115, 95, 165, 125, 14, color.NRGBA{R: 240, G: 10, B: 240, A: 255})
	return gradientFixture{name: "gradient-with-grain", original: original, src: src, mask: mask}
}

func paintCapsuleMask(mask *image.Alpha, src *image.NRGBA, x0, y0, x1, y1, radius float64, defect color.NRGBA) {
	b := mask.Bounds()
	dx, dy := x1-x0, y1-y0
	lenSq := dx*dx + dy*dy
	rSq := radius * radius
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			t := 0.0
			if lenSq > 0 {
				t = ((float64(x)-x0)*dx + (float64(y)-y0)*dy) / lenSq
				if t < 0 {
					t = 0
				} else if t > 1 {
					t = 1
				}
			}
			qx, qy := x0+t*dx, y0+t*dy
			ex, ey := float64(x)-qx, float64(y)-qy
			if ex*ex+ey*ey <= rSq {
				mask.SetAlpha(x, y, color.Alpha{A: 255})
				src.SetNRGBA(x, y, defect)
			}
		}
	}
}

type gradientMetrics struct {
	mae          float64
	maxErr       float64
	seam         float64
	interiorSeam float64
	hfRatio      float64
}

func measureGradientFixture(original, out *image.NRGBA, mask *image.Alpha) gradientMetrics {
	b := mask.Bounds()
	var sumErr, maxErr float64
	var count int
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if mask.AlphaAt(x, y).A == 0 {
				continue
			}
			a, o := out.NRGBAAt(x, y), original.NRGBAAt(x, y)
			for _, d := range []int{int(a.R) - int(o.R), int(a.G) - int(o.G), int(a.B) - int(o.B)} {
				ad := math.Abs(float64(d))
				sumErr += ad
				if ad > maxErr {
					maxErr = ad
				}
				count++
			}
		}
	}
	mae := sumErr / float64(maxInt(1, count))

	// Seam ratio: mean RGB step across mask boundary divided by exterior 4px ring step.
	dirs := [2]image.Point{{X: 1}, {Y: 1}}
	var crossSum, surrSum, intOutSum, intOrigSum float64
	var crossN, surrN, intN int
	colorStep := func(img *image.NRGBA, x, y, nx, ny int) float64 {
		a, c := img.NRGBAAt(x, y), img.NRGBAAt(nx, ny)
		return (math.Abs(float64(a.R)-float64(c.R)) + math.Abs(float64(a.G)-float64(c.G)) + math.Abs(float64(a.B)-float64(c.B))) / 3.0
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			in := mask.AlphaAt(x, y).A > 0
			for _, d := range dirs {
				nx, ny := x+d.X, y+d.Y
				if nx >= b.Max.X || ny >= b.Max.Y {
					continue
				}
				inN := mask.AlphaAt(nx, ny).A > 0
				if in != inN {
					crossSum += colorStep(out, x, y, nx, ny)
					crossN++
				} else if in && inN {
					intOutSum += colorStep(out, x, y, nx, ny)
					intOrigSum += colorStep(original, x, y, nx, ny)
					intN++
				}
			}
		}
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if mask.AlphaAt(x, y).A > 0 || !nearMask4(mask, x, y, 4) {
				continue
			}
			for _, d := range dirs {
				nx, ny := x+d.X, y+d.Y
				if nx >= b.Max.X || ny >= b.Max.Y || mask.AlphaAt(nx, ny).A > 0 {
					continue
				}
				surrSum += colorStep(original, x, y, nx, ny)
				surrN++
			}
		}
	}
	base := math.Max(0.25, surrSum/float64(maxInt(1, surrN)))
	seam := (crossSum / float64(maxInt(1, crossN))) / base
	intBase := math.Max(0.25, intOrigSum/float64(maxInt(1, intN)))
	interiorSeam := (intOutSum / float64(maxInt(1, intN))) / intBase

	mb := maskBounds(mask)
	wantHF := pmTestHighFrequencyEnergy(original, mb)
	gotHF := pmTestHighFrequencyEnergy(out, mb)
	hfRatio := 1.0
	if wantHF > 1e-6 {
		hfRatio = gotHF / wantHF
	}
	return gradientMetrics{mae: mae, maxErr: maxErr, seam: seam, interiorSeam: interiorSeam, hfRatio: hfRatio}
}

func nearMask4(mask *image.Alpha, x, y, r int) bool {
	b := mask.Bounds()
	for yy := maxInt(b.Min.Y, y-r); yy <= minInt(b.Max.Y-1, y+r); yy++ {
		for xx := maxInt(b.Min.X, x-r); xx <= minInt(b.Max.X-1, x+r); xx++ {
			if mask.AlphaAt(xx, yy).A > 0 {
				return true
			}
		}
	}
	return false
}

func writeGradientContact(path string, original, src, out *image.NRGBA, mask *image.Alpha) error {
	w, h := original.Bounds().Dx(), original.Bounds().Dy()
	sheet := image.NewNRGBA(image.Rect(0, 0, w*4, h))
	draw.Draw(sheet, image.Rect(0, 0, w, h), original, image.Point{}, draw.Src)
	draw.Draw(sheet, image.Rect(w, 0, 2*w, h), src, image.Point{}, draw.Src)
	draw.Draw(sheet, image.Rect(2*w, 0, 3*w, h), out, image.Point{}, draw.Src)
	diff := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a, o := out.NRGBAAt(x, y), original.NRGBAAt(x, y)
			diff.SetNRGBA(x, y, color.NRGBA{
				R: byte(minInt(255, absInt(int(a.R)-int(o.R))*6)),
				G: byte(minInt(255, absInt(int(a.G)-int(o.G))*6)),
				B: byte(minInt(255, absInt(int(a.B)-int(o.B))*6)),
				A: 255,
			})
		}
	}
	draw.Draw(sheet, image.Rect(3*w, 0, 4*w, h), diff, image.Point{}, draw.Src)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, sheet)
}

func TestGradientAndDiscFixtures(t *testing.T) {
	outDir := os.Getenv("ATROPOS_PM_GRADIENT_OUT")
	cases := []struct {
		fx      gradientFixture
		maxMAE  float64
		maxSeam float64
		minHF   float64
	}{
		{makeDiscRainbowFixture(), 2.5, 1.0, 0.80},
		{makeDiscSpecularDabFixture(), 2.2, 1.0, 0.75},
		{makeDiscHubEdgeFixture(), 3.5, 1.0, 0.85},
		{makeLinearGradientFixture(), 3.5, 1.0, 0.80},
		{makeGradientWithGrainFixture(), 9.5, 1.0, 0.90},
	}
	for _, tc := range cases {
		fx := tc.fx
		t.Run(fx.name, func(t *testing.T) {
			out, err := Fill(context.Background(), fx.src, fx.mask, 7, 4)
			if err != nil {
				t.Fatal(err)
			}
			m := measureGradientFixture(fx.original, out, fx.mask)
			t.Logf("%-22s MAE=%5.2f maxErr=%5.1f seam=%5.3f intStep=%5.3f hfRatio=%5.3f",
				fx.name, m.mae, m.maxErr, m.seam, m.interiorSeam, m.hfRatio)
			if outDir != "" {
				p := filepath.Join(outDir, fmt.Sprintf("%s.png", fx.name))
				if err := writeGradientContact(p, fx.original, fx.src, out, fx.mask); err != nil {
					t.Fatal(err)
				}
			}
			if m.mae > tc.maxMAE {
				t.Fatalf("%s MAE %.2f exceeded %.2f", fx.name, m.mae, tc.maxMAE)
			}
			if m.seam > tc.maxSeam {
				t.Fatalf("%s seam %.3f exceeded %.3f", fx.name, m.seam, tc.maxSeam)
			}
			if m.hfRatio < tc.minHF {
				t.Fatalf("%s high-frequency retention %.3f fell below %.3f", fx.name, m.hfRatio, tc.minHF)
			}
		})
	}
}

func TestPoissonFillHoleIndependence(t *testing.T) {
	fx := makeDiscRainbowFixture()
	alt := cloneNRGBA(fx.src)
	b := alt.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if fx.mask.AlphaAt(x, y).A == 0 {
				continue
			}
			h := pmTestHash(uint32(x), uint32(y), 0xdeadbeef)
			alt.SetNRGBA(x, y, color.NRGBA{
				R: byte(h),
				G: byte(h >> 8),
				B: byte(h >> 16),
				A: 255,
			})
		}
	}
	a, err := Fill(context.Background(), fx.src, fx.mask, 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Fill(context.Background(), alt, fx.mask, 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	for i := range a.Pix {
		if a.Pix[i] != c.Pix[i] {
			t.Fatalf("output depended on masked hole content at byte %d: %d != %d", i, a.Pix[i], c.Pix[i])
		}
	}
}

func TestPoissonSequentialOverlappingDabsOnDisc(t *testing.T) {
	fx := makeDiscRainbowFixture()
	cur := cloneNRGBA(fx.original)
	unionMask := image.NewAlpha(cur.Bounds())
	// 8 overlapping 28px dabs walking across the curved diffraction rainbow,
	// each seeing the previous fill's output as source.
	for i := 0; i < 8; i++ {
		xc := 105.0 + float64(i)*15.0
		yc := 95.0 + float64(i)*10.0
		stepMask := image.NewAlpha(cur.Bounds())
		paintCapsuleMask(stepMask, cur, xc, yc, xc, yc, 14, color.NRGBA{R: 250, G: 250, B: 250, A: 255})
		for j, v := range stepMask.Pix {
			if v > unionMask.Pix[j] {
				unionMask.Pix[j] = v
			}
		}
		var err error
		cur, err = Fill(context.Background(), cur, stepMask, 7, 4)
		if err != nil {
			t.Fatal(err)
		}
	}
	m := measureGradientFixture(fx.original, cur, unionMask)
	t.Logf("8 overlapping disc dabs: MAE=%.2f maxErr=%.1f seam=%.3f hfRatio=%.3f", m.mae, m.maxErr, m.seam, m.hfRatio)
	if m.mae > 3.5 || m.seam > 1.0 {
		t.Fatalf("sequential overlapping dabs degraded on rainbow disc: MAE=%.2f seam=%.3f", m.mae, m.seam)
	}
}

func TestPoissonNoOvershootAtMisalignedSharpBoundary(t *testing.T) {
	// High-contrast checkerboard with a diagonal stroke: previously, when a
	// 1-px-shifted edge patch straddled an unmasked boundary pixel, voting its
	// gradient across the boundary pushed interior bright squares up to ~230
	// (+20 above the brightest pixel in the image).
	const w, h = 220, 180
	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := 55 + ((x/13+y/13)%2)*155 // 55 or 210
			src.SetNRGBA(x, y, color.NRGBA{
				R: byte(v),
				G: byte(clampInt(v+(x%17)-8, 0, 255)),
				B: byte(clampInt(v+(y%13)-6, 0, 255)),
				A: 255,
			})
		}
	}
	mask := image.NewAlpha(src.Bounds())
	paintCapsuleMask(mask, src, 80, 62, 136, 108, 18, color.NRGBA{R: 128, G: 128, B: 128, A: 255})

	out, err := Fill(context.Background(), src, mask, 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	var maxR, maxG, maxB byte
	minR, minG, minB := byte(255), byte(255), byte(255)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if mask.AlphaAt(x, y).A == 0 {
				continue
			}
			p := out.NRGBAAt(x, y)
			if p.R > maxR {
				maxR = p.R
			}
			if p.G > maxG {
				maxG = p.G
			}
			if p.B > maxB {
				maxB = p.B
			}
			if p.R < minR {
				minR = p.R
			}
			if p.G < minG {
				minG = p.G
			}
			if p.B < minB {
				minB = p.B
			}
		}
	}
	// Source bounds: R in [55..210], G in [47..218], B in [49..216].
	if maxR > 213 || minR < 52 || maxG > 222 || minG < 44 || maxB > 220 || minB < 46 {
		t.Fatalf("sharp-boundary overshoot detected: R=[%d..%d] G=[%d..%d] B=[%d..%d]",
			minR, maxR, minG, maxG, minB, maxB)
	}
}

func TestWithGradientBlendToggle(t *testing.T) {
	if !GradientBlendEnabled(context.Background()) {
		t.Fatal("expected GradientBlendEnabled(Background) to default to true")
	}
	if !GradientBlendEnabled(nil) {
		t.Fatal("expected GradientBlendEnabled(nil) to default to true")
	}
	if GradientBlendEnabled(WithGradientBlend(context.Background(), false)) {
		t.Fatal("expected WithGradientBlend(false) to disable gradient blend")
	}
	if !GradientBlendEnabled(WithGradientBlend(WithGradientBlend(context.Background(), false), true)) {
		t.Fatal("expected WithGradientBlend(true) to re-enable gradient blend")
	}

	fx := makeDiscRainbowFixture()
	blended, err := Fill(WithGradientBlend(context.Background(), true), fx.src, fx.mask, 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := Fill(WithGradientBlend(context.Background(), false), fx.src, fx.mask, 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	mBlend := measureGradientFixture(fx.original, blended, fx.mask)
	mRaw := measureGradientFixture(fx.original, raw, fx.mask)
	t.Logf("disc-rainbow-scratch: blended(MAE=%.2f seam=%.3f) vs raw(MAE=%.2f seam=%.3f)",
		mBlend.mae, mBlend.seam, mRaw.mae, mRaw.seam)
	if mBlend.mae >= mRaw.mae || mBlend.seam >= mRaw.seam {
		t.Fatalf("expected gradient-blended fill to improve disc rainbow over raw PatchMatch: blended=(MAE=%.2f seam=%.3f) raw=(MAE=%.2f seam=%.3f)",
			mBlend.mae, mBlend.seam, mRaw.mae, mRaw.seam)
	}
}

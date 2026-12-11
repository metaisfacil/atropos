// Package imageops provides state-free image adjustments and geometry transforms.
package imageops

import (
	"image"
	"image/color"
	"math"
	goruntime "runtime"
	"sync"

	"atropos/internal/geometry"
	"atropos/internal/parallel"
	"atropos/internal/raster"
)

// ============================================================
// IMAGE OPERATIONS: pure Go adjustments, perspective warp,
// rotation, masking, and drawing.
// ============================================================

// ---- Numeric helpers ----

// clamp constrains val to [lo, hi].
func clamp(val, lo, hi int) int {
	if val < lo {
		return lo
	}
	if val > hi {
		return hi
	}
	return val
}

// ---- Grayscale adjustment ----

// StretchGrayPercentiles remaps the grayscale values so that the lowPct
// percentile maps to 0 and the highPct percentile maps to 255. Useful as
// a pre-processing step to boost contrast on images with non-white
// backgrounds or clipped histograms.
func StretchGrayPercentiles(src *image.Gray, lowPct, highPct float64) *image.Gray {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 {
		return src
	}

	var hist [256]int
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			hist[src.GrayAt(b.Min.X+x, b.Min.Y+y).Y]++
		}
	}

	total := w * h
	if total == 0 {
		return src
	}

	// Clamp percentiles
	if lowPct < 0 {
		lowPct = 0
	}
	if highPct > 1 {
		highPct = 1
	}
	if lowPct >= highPct {
		return src
	}

	lowCount := int(float64(total) * lowPct)
	highCount := int(float64(total) * highPct)

	cum := 0
	vlow := 0
	for i := 0; i < 256; i++ {
		cum += hist[i]
		if cum >= lowCount {
			vlow = i
			break
		}
	}
	cum = 0
	vhigh := 255
	for i := 0; i < 256; i++ {
		cum += hist[i]
		if cum >= highCount {
			vhigh = i
			break
		}
	}

	if vlow >= vhigh {
		// Both percentiles collapsed to the same bin — this happens when the
		// object of interest occupies < 1% of the image (e.g. a small card on a
		// large dark background). Fall back to the actual data range so the
		// stretch is not silently skipped.
		actualMin, actualMax := 255, 0
		for i, c := range hist {
			if c > 0 {
				if i < actualMin {
					actualMin = i
				}
				if i > actualMax {
					actualMax = i
				}
			}
		}
		if actualMin >= actualMax {
			return src
		}
		vlow, vhigh = actualMin, actualMax
	}

	dst := image.NewGray(image.Rect(0, 0, w, h))
	scale := 255.0 / float64(vhigh-vlow)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := int(src.GrayAt(b.Min.X+x, b.Min.Y+y).Y)
			mapped := int(float64(v-vlow) * scale)
			dst.SetGray(x, y, color.Gray{Y: raster.ClampByte(mapped)})
		}
	}
	return dst
}

// ---- Accent adjustment (brightness shift) ----

// applyAccentAdjustment shifts all pixel values by accentValue, clamping to [0,255].
func applyAccentAdjustment(src *image.NRGBA, accentValue int) *image.NRGBA {
	if accentValue == 0 {
		return raster.CloneNRGBA(src)
	}
	dst := raster.CloneNRGBA(src)
	for i := 0; i < len(dst.Pix); i += 4 {
		dst.Pix[i+0] = raster.ClampByte(int(dst.Pix[i+0]) + accentValue)
		dst.Pix[i+1] = raster.ClampByte(int(dst.Pix[i+1]) + accentValue)
		dst.Pix[i+2] = raster.ClampByte(int(dst.Pix[i+2]) + accentValue)
	}
	return dst
}

// ---- Levels adjustment (Auto Contrast) ----

// AutoContrastPoints scans all pixels for the minimum and maximum
// luminance and returns them as black/white points, matching the behaviour
// of Photoshop's Image > Auto Contrast. Fully-transparent pixels are
// skipped. Falls back to (0, 255) for flat/empty images to avoid a
// divide-by-zero in ApplyLevels.
func AutoContrastPoints(src *image.NRGBA) (blackPt, whitePt int) {
	minL, maxL := 255, 0
	b := src.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := src.NRGBAAt(x, y)
			if c.A == 0 {
				continue
			}
			r, g, bl := int(c.R), int(c.G), int(c.B)
			// ITU-R BT.601 luma (integer approximation)
			lum := (19595*r + 38470*g + 7471*bl) >> 16
			if lum < minL {
				minL = lum
			}
			if lum > maxL {
				maxL = lum
			}
		}
	}
	if minL >= maxL {
		return 0, 255 // flat or empty image â€” no-op stretch
	}
	return minL, maxL
}

// ApplyLevels stretches each colour channel linearly so that blackPt maps
// to 0 and whitePt maps to 255, clamping out-of-range values. Alpha is
// preserved unchanged. Equivalent to Photoshop's Levels black/white points.
func ApplyLevels(src *image.NRGBA, blackPt, whitePt int) *image.NRGBA {
	if blackPt >= whitePt {
		return raster.CloneNRGBA(src)
	}
	dst := raster.CloneNRGBA(src)
	scale := 255.0 / float64(whitePt-blackPt)
	raster.ApplyLevelsPixels(dst.Pix, blackPt, scale)
	return dst
}

// ---- CLAHE (Contrast Limited Adaptive Histogram Equalization) ----

// ApplyCLAHE applies CLAHE to a grayscale image.
func ApplyCLAHE(src *image.Gray, clipLimit float64, tileSize int) *image.Gray {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewGray(image.Rect(0, 0, w, h))

	tw := (w + tileSize - 1) / tileSize
	th := (h + tileSize - 1) / tileSize

	type tileCDF struct {
		cdf [256]float64
	}
	cdfs := make([]tileCDF, tw*th)

	dstStride := dst.Stride
	for ty := 0; ty < th; ty++ {
		for tx := 0; tx < tw; tx++ {
			x0 := tx * w / tw
			y0 := ty * h / th
			x1 := (tx + 1) * w / tw
			y1 := (ty + 1) * h / th

			var hist [256]int
			n := 0
			for yy := y0; yy < y1; yy++ {
				srcRow := src.PixOffset(b.Min.X, b.Min.Y+yy)
				for xx := x0; xx < x1; xx++ {
					hist[src.Pix[srcRow+xx]]++
					n++
				}
			}

			limit := int(clipLimit * float64(n) / 256.0)
			if limit < 1 {
				limit = 1
			}
			excess := 0
			for i := range hist {
				if hist[i] > limit {
					excess += hist[i] - limit
					hist[i] = limit
				}
			}
			add := excess / 256
			for i := range hist {
				hist[i] += add
			}

			var cdf [256]float64
			cum := 0
			total := 0
			for i := range hist {
				total += hist[i]
			}
			if total == 0 {
				total = 1
			}
			for i := range hist {
				cum += hist[i]
				cdf[i] = float64(cum) / float64(total)
			}
			cdfs[ty*tw+tx] = tileCDF{cdf: cdf}
		}
	}

	nCPU := goruntime.NumCPU()
	parallel.For(h, nCPU, func(start, end int) {
		for y := start; y < end; y++ {
			fy := (float64(y)/float64(h))*float64(th) - 0.5
			ty0 := int(math.Floor(fy))
			ty1 := ty0 + 1
			wy := fy - float64(ty0)
			if ty0 < 0 {
				ty0 = 0
				wy = 0
			}
			if ty1 >= th {
				ty1 = th - 1
				wy = 0
			}
			srcRow := src.PixOffset(b.Min.X, b.Min.Y+y)
			dstRow := y * dstStride
			for x := 0; x < w; x++ {
				fx := (float64(x)/float64(w))*float64(tw) - 0.5
				tx0 := int(math.Floor(fx))
				tx1 := tx0 + 1
				wx := fx - float64(tx0)
				if tx0 < 0 {
					tx0 = 0
					wx = 0
				}
				if tx1 >= tw {
					tx1 = tw - 1
					wx = 0
				}

				v := src.Pix[srcRow+x]
				c00 := cdfs[ty0*tw+tx0].cdf[v]
				c10 := cdfs[ty0*tw+tx1].cdf[v]
				c01 := cdfs[ty1*tw+tx0].cdf[v]
				c11 := cdfs[ty1*tw+tx1].cdf[v]

				top := c00*(1-wx) + c10*wx
				bot := c01*(1-wx) + c11*wx
				val := top*(1-wy) + bot*wy

				dst.Pix[dstRow+x] = uint8(raster.ClampByte(int(val * 255)))
			}
		}
	})

	return dst
}

// ---- Perspective transform ----

// PerspectiveTransform applies a 4-point perspective warp in pure Go.
// Destination pixel centres are mapped through the inverse homography and
// sampled bilinearly in pixel-centre space; samples that land outside src
// replicate the nearest edge pixel ("edge clamp").
func PerspectiveTransform(src *image.NRGBA, srcPts, dstPts [4]image.Point, outW, outH int) *image.NRGBA {
	dst, _ := perspectiveWarp(src, srcPts, dstPts, outW, outH, false)
	return dst
}

// PerspectiveTransformWithMask is like PerspectiveTransform but additionally
// returns an alpha mask flagging destination pixels whose source sample lies
// outside src (255 = out of bounds). In-bounds pixels are identical to
// PerspectiveTransform; flagged pixels hold the edge-clamped sample so a
// caller that cannot fill them still gets a sensible result. The source
// rectangle is treated in continuous edge space ([Min, Max] on each axis),
// matching segment.CropRotated, so a warp whose quadrilateral lies within
// the image flags nothing.
func PerspectiveTransformWithMask(src *image.NRGBA, srcPts, dstPts [4]image.Point, outW, outH int) (*image.NRGBA, *image.Alpha) {
	return perspectiveWarp(src, srcPts, dstPts, outW, outH, true)
}

// oobEpsilon absorbs floating-point error in the inverse homography so a
// destination pixel whose centre maps exactly onto the source border is not
// spuriously flagged as out of bounds.
const oobEpsilon = 1e-6

func perspectiveWarp(src *image.NRGBA, srcPts, dstPts [4]image.Point, outW, outH int, wantMask bool) (*image.NRGBA, *image.Alpha) {
	if outW < 0 {
		outW = 0
	}
	if outH < 0 {
		outH = 0
	}
	dst := image.NewNRGBA(image.Rect(0, 0, outW, outH))
	var oob *image.Alpha
	if wantMask {
		oob = image.NewAlpha(image.Rect(0, 0, outW, outH))
	}
	sb := src.Bounds()
	if outW == 0 || outH == 0 {
		return dst, oob
	}
	if sb.Empty() {
		if oob != nil {
			for i := range oob.Pix {
				oob.Pix[i] = 255
			}
		}
		return dst, oob
	}

	H := geometry.ComputeHomography(
		[4][2]float64{
			{float64(srcPts[0].X), float64(srcPts[0].Y)},
			{float64(srcPts[1].X), float64(srcPts[1].Y)},
			{float64(srcPts[2].X), float64(srcPts[2].Y)},
			{float64(srcPts[3].X), float64(srcPts[3].Y)},
		},
		[4][2]float64{
			{float64(dstPts[0].X), float64(dstPts[0].Y)},
			{float64(dstPts[1].X), float64(dstPts[1].Y)},
			{float64(dstPts[2].X), float64(dstPts[2].Y)},
			{float64(dstPts[3].X), float64(dstPts[3].Y)},
		},
	)
	Hinv := geometry.Invert3x3(H)

	// Edge-space bounds for the OOB test, pixel-centre bounds for sampling.
	edgeMinX, edgeMaxX := float64(sb.Min.X)-oobEpsilon, float64(sb.Max.X)+oobEpsilon
	edgeMinY, edgeMaxY := float64(sb.Min.Y)-oobEpsilon, float64(sb.Max.Y)+oobEpsilon
	minX, maxX := float64(sb.Min.X), float64(sb.Max.X-1)
	minY, maxY := float64(sb.Min.Y), float64(sb.Max.Y-1)

	nCPU := goruntime.NumCPU()
	parallel.For(outH, nCPU, func(start, end int) {
		for y := start; y < end; y++ {
			dstRow := y * dst.Stride
			maskRow := 0
			if oob != nil {
				maskRow = y * oob.Stride
			}
			for x := 0; x < outW; x++ {
				dx, dy := float64(x)+0.5, float64(y)+0.5
				w := Hinv[6]*dx + Hinv[7]*dy + Hinv[8]
				if math.Abs(w) < 1e-12 {
					if oob != nil {
						oob.Pix[maskRow+x] = 255
					}
					continue
				}
				// Continuous edge-space source coordinates.
				sx := (Hinv[0]*dx + Hinv[1]*dy + Hinv[2]) / w
				sy := (Hinv[3]*dx + Hinv[4]*dy + Hinv[5]) / w
				if math.IsNaN(sx) || math.IsNaN(sy) {
					if oob != nil {
						oob.Pix[maskRow+x] = 255
					}
					continue
				}
				if oob != nil && (sx < edgeMinX || sx > edgeMaxX || sy < edgeMinY || sy > edgeMaxY) {
					oob.Pix[maskRow+x] = 255
				}

				// Edge space -> pixel-centre space, then clamp before taking
				// floor and bilinear weights so out-of-bounds samples
				// replicate edge pixels cleanly and 1px sources never panic.
				fx := sx - 0.5
				fy := sy - 0.5
				if fx < minX {
					fx = minX
				} else if fx > maxX {
					fx = maxX
				}
				if fy < minY {
					fy = minY
				} else if fy > maxY {
					fy = maxY
				}

				ix0 := int(math.Floor(fx))
				iy0 := int(math.Floor(fy))
				ffx := fx - float64(ix0)
				ffy := fy - float64(iy0)
				ix1 := ix0 + 1
				if ix1 >= sb.Max.X {
					ix1 = sb.Max.X - 1
				}
				iy1 := iy0 + 1
				if iy1 >= sb.Max.Y {
					iy1 = sb.Max.Y - 1
				}

				si00 := (iy0-src.Rect.Min.Y)*src.Stride + (ix0-src.Rect.Min.X)*4
				si10 := (iy0-src.Rect.Min.Y)*src.Stride + (ix1-src.Rect.Min.X)*4
				si01 := (iy1-src.Rect.Min.Y)*src.Stride + (ix0-src.Rect.Min.X)*4
				si11 := (iy1-src.Rect.Min.Y)*src.Stride + (ix1-src.Rect.Min.X)*4
				di := dstRow + x*4
				for channel := 0; channel < 4; channel++ {
					dst.Pix[di+channel] = raster.ClampByte(int(math.Round(geometry.Bilinear(
						float64(src.Pix[si00+channel]), float64(src.Pix[si10+channel]),
						float64(src.Pix[si01+channel]), float64(src.Pix[si11+channel]),
						ffx, ffy,
					))))
				}
			}
		}
	})

	return dst, oob
}

// ---- Rotation ----

// Rotate90 rotates an image 90 degrees. flipCode 0 = CCW, 1 = CW.
// Uses direct Pix slice indexing (no bounds-checked method calls) and
// splits the work across all available CPU cores.
func Rotate90(src *image.NRGBA, flipCode int) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, h, w))

	nCPU := goruntime.NumCPU()
	var wg sync.WaitGroup
	rowsPer := (h + nCPU - 1) / nCPU
	for i := 0; i < nCPU; i++ {
		y0, y1 := i*rowsPer, (i+1)*rowsPer
		if y1 > h {
			y1 = h
		}
		if y0 >= y1 {
			break
		}
		wg.Add(1)
		go func(y0, y1 int) {
			defer wg.Done()
			for y := y0; y < y1; y++ {
				srcRowBase := src.PixOffset(b.Min.X, b.Min.Y+y)
				for x := 0; x < w; x++ {
					si := srcRowBase + x*4
					var di int
					if flipCode == 1 {
						// CW: src(x,y) → dst(h-1-y, x)
						di = x*dst.Stride + (h-1-y)*4
					} else {
						// CCW: src(x,y) → dst(y, w-1-x)
						di = (w-1-x)*dst.Stride + y*4
					}
					dst.Pix[di+0] = src.Pix[si+0]
					dst.Pix[di+1] = src.Pix[si+1]
					dst.Pix[di+2] = src.Pix[si+2]
					dst.Pix[di+3] = src.Pix[si+3]
				}
			}
		}(y0, y1)
	}
	wg.Wait()
	return dst
}

// Rotate180 rotates an NRGBA image by 180 degrees in a single pass.
func Rotate180(src *image.NRGBA) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, max(0, w), max(0, h)))
	}
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))

	nCPU := goruntime.NumCPU()
	var wg sync.WaitGroup
	rowsPer := (h + nCPU - 1) / nCPU
	for i := 0; i < nCPU; i++ {
		y0, y1 := i*rowsPer, (i+1)*rowsPer
		if y1 > h {
			y1 = h
		}
		if y0 >= y1 {
			break
		}
		wg.Add(1)
		go func(y0, y1 int) {
			defer wg.Done()
			for y := y0; y < y1; y++ {
				srcRowBase := src.PixOffset(b.Min.X, b.Min.Y+y)
				dstRowBase := (h - 1 - y) * dst.Stride
				for x := 0; x < w; x++ {
					si := srcRowBase + x*4
					di := dstRowBase + (w-1-x)*4
					dst.Pix[di+0] = src.Pix[si+0]
					dst.Pix[di+1] = src.Pix[si+1]
					dst.Pix[di+2] = src.Pix[si+2]
					dst.Pix[di+3] = src.Pix[si+3]
				}
			}
		}(y0, y1)
	}
	wg.Wait()
	return dst
}

// RotateQuarterTurns applies a normalized number of 90-degree clockwise quarter-turns.
func RotateQuarterTurns(src *image.NRGBA, steps int) *image.NRGBA {
	if src == nil {
		return nil
	}
	switch ((steps % 4) + 4) % 4 {
	case 1:
		return Rotate90(src, 1)
	case 2:
		return Rotate180(src)
	case 3:
		return Rotate90(src, -1)
	default:
		return src
	}
}

// Rotate rotates an image by an arbitrary angle in degrees.
func Rotate(src *image.NRGBA, angleDeg float64, bg color.NRGBA) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	cx, cy := float64(w)/2.0, float64(h)/2.0

	rad := angleDeg * math.Pi / 180.0
	cosA := math.Cos(rad)
	sinA := math.Sin(rad)

	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	if len(dst.Pix) >= 4 {
		dst.Pix[0], dst.Pix[1], dst.Pix[2], dst.Pix[3] = bg.R, bg.G, bg.B, bg.A
		for filled := 4; filled < len(dst.Pix); {
			copied := copy(dst.Pix[filled:], dst.Pix[:filled])
			filled += copied
		}
	}

	nCPU := goruntime.NumCPU()
	parallel.For(h, nCPU, func(start, end int) {
		for y := start; y < end; y++ {
			dstRow := y * dst.Stride
			for x := 0; x < w; x++ {
				ddx := float64(x) - cx
				ddy := float64(y) - cy
				sx := cosA*ddx + sinA*ddy + cx
				sy := -sinA*ddx + cosA*ddy + cy

				ix0 := int(math.Floor(sx))
				iy0 := int(math.Floor(sy))
				if ix0 < 0 || ix0+1 >= w || iy0 < 0 || iy0+1 >= h {
					continue
				}
				fx := sx - float64(ix0)
				fy := sy - float64(iy0)

				si := src.PixOffset(b.Min.X+ix0, b.Min.Y+iy0)
				siBottom := si + src.Stride
				di := dstRow + x*4
				for channel := 0; channel < 4; channel++ {
					dst.Pix[di+channel] = raster.ClampByte(int(geometry.Bilinear(
						float64(src.Pix[si+channel]), float64(src.Pix[si+4+channel]),
						float64(src.Pix[siBottom+channel]), float64(src.Pix[siBottom+4+channel]),
						fx, fy,
					)))
				}
			}
		}
	})
	return dst
}

// ---- Circular mask with feathering ----

// CircularMask holds the precomputed radii of the feathered disc mask used by
// ApplyCircularMask. It is exported so live previews can reproduce the exact
// same falloff without re-rendering the full-resolution image.
type CircularMask struct {
	outerR2, innerR, innerR2, outerFeather   float64
	cutoutR, cutoutR2, cutoutFeatherR2, feat float64
}

// NewCircularMask precomputes the mask radii for the given disc parameters.
func NewCircularMask(radius, featherSize, centerCutoutRadius int) CircularMask {
	outerFeatherSize := featherSize
	if outerFeatherSize > radius {
		outerFeatherSize = radius
	}
	outerR := float64(radius)
	innerR := float64(radius - outerFeatherSize)
	cutoutR := float64(centerCutoutRadius)
	cutoutFeatherR := cutoutR + float64(featherSize)
	return CircularMask{
		outerR2:         outerR * outerR,
		innerR:          innerR,
		innerR2:         innerR * innerR,
		outerFeather:    float64(outerFeatherSize),
		cutoutR:         cutoutR,
		cutoutR2:        cutoutR * cutoutR,
		cutoutFeatherR2: cutoutFeatherR * cutoutFeatherR,
		feat:            float64(featherSize),
	}
}

// Alpha returns the content weight (1 = image, 0 = background) at squared
// distance d2 from the disc centre.
func (m CircularMask) Alpha(d2 float64) float64 {
	if d2 >= m.outerR2 {
		return 0
	}
	if m.cutoutR > 0 && d2 <= m.cutoutR2 {
		// Inside cutout hard core — bg.
		return 0
	}
	alpha := 1.0
	if d2 > m.innerR2 {
		// Outer feather: 1 → 0 as d goes from innerR to outerR.
		t := (math.Sqrt(d2) - m.innerR) / m.outerFeather
		alpha *= 0.5 * (1 + math.Cos(t*math.Pi))
	}
	if m.cutoutR > 0 && d2 < m.cutoutFeatherR2 {
		// Cutout feather: 0 → 1 as d goes from cutoutR to cutoutFeatherR.
		t := (math.Sqrt(d2) - m.cutoutR) / m.feat
		alpha *= 0.5 * (1 - math.Cos(t*math.Pi))
	}
	return alpha
}

// ApplyCircularMask masks the image to a disc with a smooth feathered edge.
// radius is the fixed outer edge of the disc and featherSize is the width of
// the transition drawn inward from that edge. Changing featherSize therefore
// does not change the masked disc's radius.
// If centerCutoutRadius > 0, a feathered circular hole of that radius is punched out
// at the centre and filled with bg, so the background eyedropper colour shows through.
// The cutout feather width matches featherSize, transitioning from bg at the centre
// outward to full image colour at cutoutRadius + featherSize.
func ApplyCircularMask(src *image.NRGBA, center image.Point, radius, featherSize, centerCutoutRadius int, bg color.NRGBA) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	mask := NewCircularMask(radius, featherSize, centerCutoutRadius)

	nCPU := goruntime.NumCPU()
	parallel.For(h, nCPU, func(start, end int) {
		alphaRow := make([]float64, w)
		for y := start; y < end; y++ {
			for x := 0; x < w; x++ {
				ddx := float64(x) - float64(center.X)
				ddy := float64(y) - float64(center.Y)
				alphaRow[x] = mask.Alpha(ddx*ddx + ddy*ddy)
			}
			srcOffset := src.PixOffset(b.Min.X, b.Min.Y+y)
			dstOffset := y * dst.Stride
			raster.BlendMaskRow(
				src.Pix[srcOffset:srcOffset+w*4], dst.Pix[dstOffset:dstOffset+w*4],
				alphaRow, bg.R, bg.G, bg.B,
			)
		}
	})
	return dst
}

// ---- Drawing ----

// DrawFilledCircle draws a filled circle onto an NRGBA image.
func DrawFilledCircle(img *image.NRGBA, center image.Point, radius int, c color.NRGBA) {
	b := img.Bounds()
	r2 := radius * radius
	for y := center.Y - radius; y <= center.Y+radius; y++ {
		for x := center.X - radius; x <= center.X+radius; x++ {
			dx := x - center.X
			dy := y - center.Y
			if dx*dx+dy*dy <= r2 && x >= b.Min.X && x < b.Max.X && y >= b.Min.Y && y < b.Max.Y {
				img.SetNRGBA(x, y, c)
			}
		}
	}
}

package segment

import (
	"image"
	"math"
	"runtime"

	"atropos/internal/parallel"
	"atropos/internal/raster"
)

// CropRotated extracts the deskewed contents of r from src: the output is
// r.OutputSize() pixels, with r's local x axis horizontal. Pixels are sampled
// bilinearly; samples outside src clamp to the nearest edge pixel and are
// flagged in the returned out-of-bounds mask (alpha 255 = outside), matching
// imageops.PerspectiveTransformWithMask so callers can apply the configured
// warp fill.
//
// An unrotated rectangle is cut exactly (no resampling) after rounding its
// edges to whole pixels.
func CropRotated(src *image.NRGBA, r RotatedRect) (*image.NRGBA, *image.Alpha) {
	outW, outH := r.OutputSize()
	sb := src.Bounds()
	if r.Angle == 0 {
		x0 := int(math.Round(r.Center.X - float64(outW)/2))
		y0 := int(math.Round(r.Center.Y - float64(outH)/2))
		want := image.Rect(x0, y0, x0+outW, y0+outH)
		inside := want.Intersect(sb)
		if inside == want {
			return raster.CropNRGBA(src, want), image.NewAlpha(image.Rect(0, 0, outW, outH))
		}
	}

	dst := image.NewNRGBA(image.Rect(0, 0, outW, outH))
	oob := image.NewAlpha(image.Rect(0, 0, outW, outH))
	if sb.Empty() {
		for i := range oob.Pix {
			oob.Pix[i] = 255
		}
		return dst, oob
	}
	rad := r.Angle * math.Pi / 180
	c, s := math.Cos(rad), math.Sin(rad)
	halfW, halfH := float64(outW)/2, float64(outH)/2
	minX, minY := float64(sb.Min.X), float64(sb.Min.Y)
	maxX, maxY := float64(sb.Max.X), float64(sb.Max.Y)
	lastX, lastY := sb.Max.X-1, sb.Max.Y-1

	parallel.For(outH, runtime.NumCPU(), func(start, end int) {
		for y := start; y < end; y++ {
			v := float64(y) + 0.5 - halfH
			drow := y * dst.Stride
			orow := y * oob.Stride
			for x := 0; x < outW; x++ {
				u := float64(x) + 0.5 - halfW
				sx := r.Center.X + u*c - v*s
				sy := r.Center.Y + u*s + v*c
				if sx < minX || sy < minY || sx > maxX || sy > maxY {
					oob.Pix[orow+x] = 255
				}
				// Continuous edge space -> pixel-centre space.
				fx := sx - 0.5
				fy := sy - 0.5
				x0 := int(math.Floor(fx))
				y0 := int(math.Floor(fy))
				ax := fx - float64(x0)
				ay := fy - float64(y0)
				x1, y1 := x0+1, y0+1
				x0 = min(max(x0, sb.Min.X), lastX)
				x1 = min(max(x1, sb.Min.X), lastX)
				y0 = min(max(y0, sb.Min.Y), lastY)
				y1 = min(max(y1, sb.Min.Y), lastY)
				i00 := (y0-src.Rect.Min.Y)*src.Stride + (x0-src.Rect.Min.X)*4
				i10 := (y0-src.Rect.Min.Y)*src.Stride + (x1-src.Rect.Min.X)*4
				i01 := (y1-src.Rect.Min.Y)*src.Stride + (x0-src.Rect.Min.X)*4
				i11 := (y1-src.Rect.Min.Y)*src.Stride + (x1-src.Rect.Min.X)*4
				di := drow + x*4
				for ch := 0; ch < 4; ch++ {
					top := float64(src.Pix[i00+ch]) + (float64(src.Pix[i10+ch])-float64(src.Pix[i00+ch]))*ax
					bot := float64(src.Pix[i01+ch]) + (float64(src.Pix[i11+ch])-float64(src.Pix[i01+ch]))*ax
					dst.Pix[di+ch] = raster.ClampByte(int(math.Round(top + (bot-top)*ay)))
				}
			}
		}
	})
	return dst, oob
}

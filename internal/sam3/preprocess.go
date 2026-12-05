package sam3

import (
	"image"
	"math"
	"runtime"

	"atropos/internal/parallel"
)

const sam3ImageSize = 1008

type filterTap struct {
	start   int
	weights []float32
}

// buildBilinearTaps builds Pillow-compatible antialiased triangle (bilinear)
// resampling weights for scaling srcLen -> dstLen.
func buildBilinearTaps(srcLen, dstLen int) []filterTap {
	scale := float64(srcLen) / float64(dstLen)
	filterScale := math.Max(1.0, scale)
	support := filterScale // triangle support = 1.0 * filterScale
	taps := make([]filterTap, dstLen)
	for i := 0; i < dstLen; i++ {
		center := (float64(i) + 0.5) * scale
		left := max(0, int(math.Floor(center-support)))
		right := min(srcLen, int(math.Ceil(center+support)))
		if right <= left {
			c := min(max(int(center), 0), srcLen-1)
			taps[i] = filterTap{start: c, weights: []float32{1}}
			continue
		}
		w := make([]float32, right-left)
		var sum float64
		for x := left; x < right; x++ {
			d := math.Abs((float64(x)+0.5)-center) / filterScale
			val := 1.0 - d
			if val < 0 {
				val = 0
			}
			w[x-left] = float32(val)
			sum += val
		}
		if sum > 0 {
			inv := float32(1.0 / sum)
			for j := range w {
				w[j] *= inv
			}
		} else {
			w[0] = 1
		}
		taps[i] = filterTap{start: left, weights: w}
	}
	return taps
}

// preprocessImage resizes img (stretch, no letterbox) to dstW×dstH using an
// antialiased bilinear filter matching PIL.Image.BILINEAR, normalizes RGB to
// [-1, 1] (x/127.5 - 1), and lays out the result as NCHW float32 [1,3,H,W].
func preprocessImage(img *image.NRGBA, dstW, dstH int) []float32 {
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	out := make([]float32, 3*dstW*dstH)
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return out
	}

	xTaps := buildBilinearTaps(srcW, dstW)
	yTaps := buildBilinearTaps(srcH, dstH)
	workers := runtime.NumCPU()

	// Pass 1: horizontal resample srcW×srcH -> dstW×srcH (3 float32 RGB per pixel).
	horiz := make([]float32, srcH*dstW*3)
	parallel.For(srcH, workers, func(start, end int) {
		for y := start; y < end; y++ {
			sRow := y * img.Stride
			hRow := y * dstW * 3
			for dx, tap := range xTaps {
				var r, g, bl float32
				sx := tap.start
				for _, w := range tap.weights {
					off := sRow + sx*4
					r += float32(img.Pix[off]) * w
					g += float32(img.Pix[off+1]) * w
					bl += float32(img.Pix[off+2]) * w
					sx++
				}
				di := hRow + dx*3
				horiz[di] = r
				horiz[di+1] = g
				horiz[di+2] = bl
			}
		}
	})

	// Pass 2: vertical resample dstW×srcH -> dstW×dstH, normalize and scatter to NCHW.
	plane := dstW * dstH
	const inv1275 = float32(1.0 / 127.5)
	parallel.For(dstH, workers, func(start, end int) {
		for dy := start; dy < end; dy++ {
			tap := yTaps[dy]
			rowOff := dy * dstW
			for dx := 0; dx < dstW; dx++ {
				var r, g, bl float32
				sy := tap.start
				for _, w := range tap.weights {
					off := (sy*dstW + dx) * 3
					r += horiz[off] * w
					g += horiz[off+1] * w
					bl += horiz[off+2] * w
					sy++
				}
				// Round to match PIL uint8 intermediate before /127.5 - 1.
				p := rowOff + dx
				out[p] = float32(math.Round(float64(r)))*inv1275 - 1.0
				out[plane+p] = float32(math.Round(float64(g)))*inv1275 - 1.0
				out[2*plane+p] = float32(math.Round(float64(bl)))*inv1275 - 1.0
			}
		}
	})
	return out
}

// resizeNRGBA resizes img to dstW×dstH using the same antialiased triangle
// (bilinear) filter as preprocessImage, producing an opaque NRGBA image.
func resizeNRGBA(img *image.NRGBA, dstW, dstH int) *image.NRGBA {
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return dst
	}
	if srcW == dstW && srcH == dstH {
		for y := 0; y < srcH; y++ {
			sRow := (b.Min.Y+y-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
			dRow := y * dst.Stride
			copy(dst.Pix[dRow:dRow+dstW*4], img.Pix[sRow:sRow+srcW*4])
		}
		return dst
	}

	xTaps := buildBilinearTaps(srcW, dstW)
	yTaps := buildBilinearTaps(srcH, dstH)
	workers := runtime.NumCPU()

	horiz := make([]float32, srcH*dstW*3)
	parallel.For(srcH, workers, func(start, end int) {
		for y := start; y < end; y++ {
			sRow := (b.Min.Y+y-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
			hRow := y * dstW * 3
			for dx, tap := range xTaps {
				var r, g, bl float32
				sx := tap.start
				for _, w := range tap.weights {
					off := sRow + sx*4
					r += float32(img.Pix[off]) * w
					g += float32(img.Pix[off+1]) * w
					bl += float32(img.Pix[off+2]) * w
					sx++
				}
				di := hRow + dx*3
				horiz[di] = r
				horiz[di+1] = g
				horiz[di+2] = bl
			}
		}
	})

	clampU8 := func(v float32) uint8 {
		iv := int(math.Round(float64(v)))
		if iv < 0 {
			return 0
		}
		if iv > 255 {
			return 255
		}
		return uint8(iv)
	}

	parallel.For(dstH, workers, func(start, end int) {
		for dy := start; dy < end; dy++ {
			tap := yTaps[dy]
			dRow := dy * dst.Stride
			for dx := 0; dx < dstW; dx++ {
				var r, g, bl float32
				sy := tap.start
				for _, w := range tap.weights {
					off := (sy*dstW + dx) * 3
					r += horiz[off] * w
					g += horiz[off+1] * w
					bl += horiz[off+2] * w
					sy++
				}
				di := dRow + dx*4
				dst.Pix[di] = clampU8(r)
				dst.Pix[di+1] = clampU8(g)
				dst.Pix[di+2] = clampU8(bl)
				dst.Pix[di+3] = 255
			}
		}
	})
	return dst
}

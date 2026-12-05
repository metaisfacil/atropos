package segment

import (
	"image"
	"math"
)

// Thumbnail returns an area-averaged copy of src whose longer side is at most
// maxSide pixels. A source that already fits is returned as an independent
// copy.
func Thumbnail(src *image.NRGBA, maxSide int) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, 0, 0))
	}
	if maxSide <= 0 || (w <= maxSide && h <= maxSide) {
		out := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			copy(out.Pix[y*out.Stride:y*out.Stride+w*4], src.Pix[(y)*src.Stride:(y)*src.Stride+w*4])
		}
		return out
	}
	k := float64(maxSide) / float64(max(w, h))
	tw := max(1, int(math.Round(float64(w)*k)))
	th := max(1, int(math.Round(float64(h)*k)))
	out := image.NewNRGBA(image.Rect(0, 0, tw, th))
	for ty := 0; ty < th; ty++ {
		y0 := ty * h / th
		y1 := max(y0+1, (ty+1)*h/th)
		for tx := 0; tx < tw; tx++ {
			x0 := tx * w / tw
			x1 := max(x0+1, (tx+1)*w/tw)
			var sum [4]int
			n := 0
			for y := y0; y < y1; y++ {
				row := y * src.Stride
				for x := x0; x < x1; x++ {
					i := row + x*4
					sum[0] += int(src.Pix[i])
					sum[1] += int(src.Pix[i+1])
					sum[2] += int(src.Pix[i+2])
					sum[3] += int(src.Pix[i+3])
					n++
				}
			}
			o := ty*out.Stride + tx*4
			for c := 0; c < 4; c++ {
				out.Pix[o+c] = uint8((sum[c] + n/2) / n)
			}
		}
	}
	return out
}

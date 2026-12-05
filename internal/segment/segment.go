// Package segment turns low-resolution instance masks (for example SAM3
// decoder mask logits) into distinct, croppable objects: masks are rasterized
// at a bounded working resolution, overlapping detections are merged by IoU,
// specks are dropped, and each surviving object is described by its convex
// hull and a minimum-area (deskew) rectangle in source-pixel coordinates.
//
// The package is state-free and has no dependency on app or UI state.
package segment

import (
	"image"
	"math"
	"runtime"
	"sort"

	"atropos/internal/parallel"
)

// Grid is a mask-logit map that covers the whole source image. Grid x maps to
// source x*srcW/W and grid y to source y*srcH/H (the model input is the
// source stretched to a square). A logit > 0 is foreground.
type Grid struct {
	W, H   int
	Logits []float32
}

// Instance is one raw detection.
type Instance struct {
	Label string
	Score float64
	Grid  Grid
}

// Options tunes Extract. Zero values select the defaults.
type Options struct {
	// MaxWorkingSide bounds the longer side of the working bitmap the grids
	// are rasterized into. Default 1024.
	MaxWorkingSide int
	// Overlap is the IoU above which two instances are merged into one
	// object (kropp's --sam-overlap). Default 0.001. Negative disables
	// merging.
	Overlap float64
	// MinSidePercent drops objects whose longer bounding-box side is below
	// this percentage of the smaller image dimension (kropp's
	// --min-side-percent). Default 10. Negative disables the filter.
	MinSidePercent float64
	// RectangularityThreshold: objects whose mask fills less than this
	// fraction of their minimum-area rectangle (discs, irregular shapes) are
	// not deskewed; their axis-aligned bounding box is used instead.
	// Default 0.8. Negative disables the check.
	RectangularityThreshold float64
}

// Point is a source-image coordinate in continuous pixel-edge space (pixel i
// spans [i, i+1)).
type Point struct {
	X, Y float64
}

// RotatedRect is an oriented rectangle in source-image coordinates. Its local
// x axis points along (cos Angle, sin Angle) in image space (y down), so a
// positive Angle is a clockwise tilt on screen. Width is measured along the
// local x axis, Height along the local y axis. Extract keeps |Angle| <= 45.
type RotatedRect struct {
	Center        Point
	Width, Height float64
	Angle         float64 // degrees
}

// ObjectMask stores a compact working-resolution foreground mask for an Object,
// used to isolate the object onto a neutral background for orientation detection.
type ObjectMask struct {
	W, H  int    // cropped mask dimensions in working-bitmap coordinates
	Pix   []byte // row-major W*H: 255 = foreground, 0 = background
	WorkW int    // full working-bitmap width
	WorkH int    // full working-bitmap height
	OffX  int    // working-bitmap minX of this mask
	OffY  int    // working-bitmap minY of this mask
}

// CutoutOnWhite extracts the object from src within bounds onto a solid white
// background using the stored foreground mask. The output is bounded to at most
// maxSide pixels on its longest side (when maxSide > 0).
func (m ObjectMask) CutoutOnWhite(src *image.NRGBA, bounds image.Rectangle, maxSide int) *image.NRGBA {
	sb := src.Bounds()
	crop := bounds.Intersect(sb)
	if crop.Empty() {
		return image.NewNRGBA(image.Rect(0, 0, 1, 1))
	}
	cw, ch := crop.Dx(), crop.Dy()
	outW, outH := cw, ch
	if maxSide > 0 && max(cw, ch) > maxSide {
		k := float64(maxSide) / float64(max(cw, ch))
		outW = max(1, int(math.Round(float64(cw)*k)))
		outH = max(1, int(math.Round(float64(ch)*k)))
	}
	dst := image.NewNRGBA(image.Rect(0, 0, outW, outH))
	hasMask := m.W > 0 && m.H > 0 && len(m.Pix) >= m.W*m.H && m.WorkW > 0 && m.WorkH > 0
	srcW, srcH := float64(sb.Dx()), float64(sb.Dy())
	scaleX := float64(cw) / float64(outW)
	scaleY := float64(ch) / float64(outH)
	workScaleX := float64(m.WorkW) / srcW
	workScaleY := float64(m.WorkH) / srcH

	parallel.For(outH, runtime.NumCPU(), func(start, end int) {
		for oy := start; oy < end; oy++ {
			sy := float64(crop.Min.Y) + (float64(oy)+0.5)*scaleY
			iy := min(max(int(math.Floor(sy)), sb.Min.Y), sb.Max.Y-1)
			wy := int(math.Floor((sy - float64(sb.Min.Y)) * workScaleY))
			my := wy - m.OffY
			sRow := (iy - src.Rect.Min.Y) * src.Stride
			dRow := oy * dst.Stride
			for ox := 0; ox < outW; ox++ {
				sx := float64(crop.Min.X) + (float64(ox)+0.5)*scaleX
				fg := true
				if hasMask {
					wx := int(math.Floor((sx - float64(sb.Min.X)) * workScaleX))
					mx := wx - m.OffX
					fg = mx >= 0 && my >= 0 && mx < m.W && my < m.H && m.Pix[my*m.W+mx] > 0
				}
				di := dRow + ox*4
				if !fg {
					dst.Pix[di] = 255
					dst.Pix[di+1] = 255
					dst.Pix[di+2] = 255
					dst.Pix[di+3] = 255
					continue
				}
				ix := min(max(int(math.Floor(sx)), sb.Min.X), sb.Max.X-1)
				si := sRow + (ix-src.Rect.Min.X)*4
				a := src.Pix[si+3]
				if a == 255 {
					dst.Pix[di] = src.Pix[si]
					dst.Pix[di+1] = src.Pix[si+1]
					dst.Pix[di+2] = src.Pix[si+2]
					dst.Pix[di+3] = 255
				} else if a == 0 {
					dst.Pix[di] = 255
					dst.Pix[di+1] = 255
					dst.Pix[di+2] = 255
					dst.Pix[di+3] = 255
				} else {
					fa := float64(a) / 255.0
					inv := 255.0 * (1.0 - fa)
					dst.Pix[di] = uint8(math.Round(float64(src.Pix[si])*fa + inv))
					dst.Pix[di+1] = uint8(math.Round(float64(src.Pix[si+1])*fa + inv))
					dst.Pix[di+2] = uint8(math.Round(float64(src.Pix[si+2])*fa + inv))
					dst.Pix[di+3] = 255
				}
			}
		}
	})
	return dst
}

// Object is one distinct detected element.
type Object struct {
	// Label is the prompt of the highest-scoring merged detection; Labels
	// lists every distinct prompt that contributed.
	Label  string
	Labels []string
	Score  float64
	// Area is the mask area in source pixels (approximate).
	Area float64
	// Rectangularity is mask area / minimum-area-rectangle area.
	Rectangularity float64
	// IsNonRectangular is true for circular/irregular shapes (discs, decals,
	// cutouts) whose fill or boundary support falls short of a rectangle.
	IsNonRectangular bool
	// HoleCount counts enclosed background holes (e.g. cassette reel windows)
	// large enough not to be mask noise.
	HoleCount int
	// ClippedSides counts how many image borders (0..4) the mask touches.
	ClippedSides int
	// Rect is the crop rectangle (deskewed unless the object is not
	// rectangular enough).
	Rect RotatedRect
	// Hull is the convex hull of the mask in source coordinates.
	Hull []Point
	// Bounds is the axis-aligned bounding box in source pixels, clamped to
	// the image.
	Bounds image.Rectangle
	// Mask is the compact working-resolution foreground mask of this object.
	Mask ObjectMask
}

// Corners returns the rectangle corners in output order: the source points
// that become the top-left, top-right, bottom-right and bottom-left corners
// of the deskewed crop.
func (r RotatedRect) Corners() [4]Point {
	rad := r.Angle * math.Pi / 180
	c, s := math.Cos(rad), math.Sin(rad)
	hw, hh := r.Width/2, r.Height/2
	pt := func(u, v float64) Point {
		return Point{X: r.Center.X + u*c - v*s, Y: r.Center.Y + u*s + v*c}
	}
	return [4]Point{pt(-hw, -hh), pt(hw, -hh), pt(hw, hh), pt(-hw, hh)}
}

// Contains reports whether p lies inside the rectangle.
func (r RotatedRect) Contains(p Point) bool {
	rad := r.Angle * math.Pi / 180
	c, s := math.Cos(rad), math.Sin(rad)
	dx, dy := p.X-r.Center.X, p.Y-r.Center.Y
	u := dx*c + dy*s
	v := -dx*s + dy*c
	return math.Abs(u) <= r.Width/2 && math.Abs(v) <= r.Height/2
}

// Expand grows (or, for a negative margin, shrinks) every side by margin
// pixels.
func (r RotatedRect) Expand(margin float64) RotatedRect {
	r.Width = math.Max(1, r.Width+2*margin)
	r.Height = math.Max(1, r.Height+2*margin)
	return r
}

// ExpandPercent grows (or, for negative values, shrinks) each side by pct% of
// that axis's length (e.g. 2 adds 2% of Width on left and right and 2% of
// Height on top and bottom, matching kropp's --non-rectangular-padding).
func (r RotatedRect) ExpandPercent(pct float64) RotatedRect {
	if pct == 0 {
		return r
	}
	padW := math.Max(1, r.Width) * pct / 100.0
	padH := math.Max(1, r.Height) * pct / 100.0
	r.Width = math.Max(1, r.Width+2*padW)
	r.Height = math.Max(1, r.Height+2*padH)
	return r
}

// Scale maps the rectangle into an image scaled by k (uniformly).
func (r RotatedRect) Scale(k float64) RotatedRect {
	r.Center.X *= k
	r.Center.Y *= k
	r.Width *= k
	r.Height *= k
	return r
}

// OutputSize is the pixel size of the deskewed crop.
func (r RotatedRect) OutputSize() (int, int) {
	return max(1, int(math.Round(r.Width))), max(1, int(math.Round(r.Height)))
}

func (o Options) withDefaults() Options {
	if o.MaxWorkingSide <= 0 {
		o.MaxWorkingSide = 1024
	}
	if o.Overlap == 0 {
		o.Overlap = 0.001
	}
	if o.MinSidePercent == 0 {
		o.MinSidePercent = 10
	}
	if o.RectangularityThreshold == 0 {
		o.RectangularityThreshold = 0.8
	}
	return o
}

// bitmap is a working-resolution foreground mask with its bounding box.
type bitmap struct {
	w, h   int
	pix    []bool
	minX   int
	minY   int
	maxX   int // inclusive
	maxY   int // inclusive
	area   int
	labels []string
	label  string
	score  float64
}

func (b *bitmap) empty() bool { return b.area == 0 }

func (b *bitmap) recomputeBounds() {
	b.area = 0
	b.minX, b.minY, b.maxX, b.maxY = b.w, b.h, -1, -1
	for y := 0; y < b.h; y++ {
		row := b.pix[y*b.w : (y+1)*b.w]
		for x, v := range row {
			if !v {
				continue
			}
			b.area++
			if x < b.minX {
				b.minX = x
			}
			if x > b.maxX {
				b.maxX = x
			}
			if y < b.minY {
				b.minY = y
			}
			if y > b.maxY {
				b.maxY = y
			}
		}
	}
}

// WorkingSize returns the working-bitmap size Extract uses for a source of
// the given dimensions.
func WorkingSize(srcW, srcH, maxSide int) (int, int) {
	if maxSide <= 0 {
		maxSide = 1024
	}
	longSide := max(srcW, srcH)
	if longSide <= maxSide {
		return max(1, srcW), max(1, srcH)
	}
	k := float64(maxSide) / float64(longSide)
	return max(1, int(math.Round(float64(srcW)*k))), max(1, int(math.Round(float64(srcH)*k)))
}

// rasterize bilinearly resamples g (half-pixel-centre convention, like
// cv2.resize INTER_LINEAR) to w×h and thresholds at 0.
func rasterize(g Grid, w, h int) []bool {
	out := make([]bool, w*h)
	if g.W <= 0 || g.H <= 0 || len(g.Logits) < g.W*g.H {
		return out
	}
	sx := float64(g.W) / float64(w)
	sy := float64(g.H) / float64(h)
	x0s := make([]int, w)
	x1s := make([]int, w)
	fxs := make([]float32, w)
	for x := 0; x < w; x++ {
		gx := (float64(x)+0.5)*sx - 0.5
		if gx < 0 {
			gx = 0
		}
		x0 := int(gx)
		if x0 > g.W-1 {
			x0 = g.W - 1
		}
		x1 := min(x0+1, g.W-1)
		x0s[x], x1s[x], fxs[x] = x0, x1, float32(gx-float64(x0))
	}
	for y := 0; y < h; y++ {
		gy := (float64(y)+0.5)*sy - 0.5
		if gy < 0 {
			gy = 0
		}
		y0 := int(gy)
		if y0 > g.H-1 {
			y0 = g.H - 1
		}
		y1 := min(y0+1, g.H-1)
		fy := float32(gy - float64(y0))
		r0 := g.Logits[y0*g.W : (y0+1)*g.W]
		r1 := g.Logits[y1*g.W : (y1+1)*g.W]
		row := out[y*w : (y+1)*w]
		for x := 0; x < w; x++ {
			a := r0[x0s[x]] + (r0[x1s[x]]-r0[x0s[x]])*fxs[x]
			b := r1[x0s[x]] + (r1[x1s[x]]-r1[x0s[x]])*fxs[x]
			row[x] = a+(b-a)*fy > 0
		}
	}
	return out
}

func iou(a, b *bitmap) float64 {
	// Disjoint bounding boxes cannot overlap.
	if a.maxX < b.minX || b.maxX < a.minX || a.maxY < b.minY || b.maxY < a.minY {
		return 0
	}
	inter := 0
	x0, x1 := max(a.minX, b.minX), min(a.maxX, b.maxX)
	y0, y1 := max(a.minY, b.minY), min(a.maxY, b.maxY)
	for y := y0; y <= y1; y++ {
		off := y * a.w
		for x := x0; x <= x1; x++ {
			if a.pix[off+x] && b.pix[off+x] {
				inter++
			}
		}
	}
	union := a.area + b.area - inter
	if union <= 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// mergeByIoU unions every connected group of the "IoU > threshold" graph
// (kropp's iou_merge).
func mergeByIoU(masks []*bitmap, threshold float64) []*bitmap {
	n := len(masks)
	if n <= 1 || threshold < 0 {
		return masks
	}
	adj := make([][]int, n)
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if iou(masks[i], masks[j]) > threshold {
				adj[i] = append(adj[i], j)
				adj[j] = append(adj[j], i)
			}
		}
	}
	visited := make([]bool, n)
	var out []*bitmap
	for start := 0; start < n; start++ {
		if visited[start] {
			continue
		}
		group := []int{}
		stack := []int{start}
		for len(stack) > 0 {
			k := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if visited[k] {
				continue
			}
			visited[k] = true
			group = append(group, k)
			stack = append(stack, adj[k]...)
		}
		if len(group) == 1 {
			out = append(out, masks[group[0]])
			continue
		}
		base := masks[group[0]]
		merged := &bitmap{w: base.w, h: base.h, pix: make([]bool, len(base.pix))}
		seen := map[string]bool{}
		for _, k := range group {
			m := masks[k]
			for i, v := range m.pix {
				if v {
					merged.pix[i] = true
				}
			}
			if m.score > merged.score {
				merged.score = m.score
				merged.label = m.label
			}
			for _, l := range m.labels {
				if !seen[l] {
					seen[l] = true
					merged.labels = append(merged.labels, l)
				}
			}
		}
		merged.recomputeBounds()
		out = append(out, merged)
	}
	return out
}

// keepMainComponents removes 8-connected fragments smaller than keepFrac of
// the largest fragment (stray specks SAM attaches to a mask would otherwise
// inflate the hull).
func keepMainComponents(b *bitmap, keepFrac float64) {
	if b.empty() {
		return
	}
	labels := make([]int32, len(b.pix))
	var sizes []int
	stack := make([]int, 0, 1024)
	for y := b.minY; y <= b.maxY; y++ {
		for x := b.minX; x <= b.maxX; x++ {
			i := y*b.w + x
			if !b.pix[i] || labels[i] != 0 {
				continue
			}
			label := int32(len(sizes) + 1)
			size := 0
			labels[i] = label
			stack = append(stack[:0], i)
			for len(stack) > 0 {
				p := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				size++
				px, py := p%b.w, p/b.w
				for ny := max(0, py-1); ny <= min(b.h-1, py+1); ny++ {
					for nx := max(0, px-1); nx <= min(b.w-1, px+1); nx++ {
						q := ny*b.w + nx
						if b.pix[q] && labels[q] == 0 {
							labels[q] = label
							stack = append(stack, q)
						}
					}
				}
			}
			sizes = append(sizes, size)
		}
	}
	if len(sizes) <= 1 {
		return
	}
	largest := 0
	for _, s := range sizes {
		largest = max(largest, s)
	}
	minKeep := int(math.Ceil(float64(largest) * keepFrac))
	changed := false
	for i, l := range labels {
		if l != 0 && sizes[l-1] < minKeep {
			b.pix[i] = false
			changed = true
		}
	}
	if changed {
		b.recomputeBounds()
	}
}

// hullCandidates returns, per row, the outer pixel-corner points of the
// leftmost and rightmost foreground pixels. Their convex hull equals the
// convex hull of the whole mask.
func hullCandidates(b *bitmap) []Point {
	pts := make([]Point, 0, 4*(b.maxY-b.minY+1))
	for y := b.minY; y <= b.maxY; y++ {
		row := b.pix[y*b.w : (y+1)*b.w]
		l, r := -1, -1
		for x := b.minX; x <= b.maxX; x++ {
			if row[x] {
				l = x
				break
			}
		}
		if l < 0 {
			continue
		}
		for x := b.maxX; x >= l; x-- {
			if row[x] {
				r = x
				break
			}
		}
		fy := float64(y)
		pts = append(pts,
			Point{float64(l), fy}, Point{float64(l), fy + 1},
			Point{float64(r + 1), fy}, Point{float64(r + 1), fy + 1},
		)
	}
	return pts
}

// ConvexHull returns the convex hull of pts in counter-clockwise order
// (Andrew's monotone chain), without collinear points.
func ConvexHull(pts []Point) []Point {
	if len(pts) < 3 {
		return append([]Point(nil), pts...)
	}
	p := append([]Point(nil), pts...)
	sort.Slice(p, func(i, j int) bool {
		if p[i].X != p[j].X {
			return p[i].X < p[j].X
		}
		return p[i].Y < p[j].Y
	})
	cross := func(o, a, b Point) float64 {
		return (a.X-o.X)*(b.Y-o.Y) - (a.Y-o.Y)*(b.X-o.X)
	}
	hull := make([]Point, 0, 2*len(p))
	for _, pt := range p {
		for len(hull) >= 2 && cross(hull[len(hull)-2], hull[len(hull)-1], pt) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, pt)
	}
	lower := len(hull) + 1
	for i := len(p) - 2; i >= 0; i-- {
		pt := p[i]
		for len(hull) >= lower && cross(hull[len(hull)-2], hull[len(hull)-1], pt) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, pt)
	}
	return hull[:len(hull)-1]
}

// RectAt fits the tightest rectangle at the given orientation (degrees) around
// pts. Used to tightly bound a mask hull after choosing a text-driven angle.
func RectAt(pts []Point, angleDeg float64) RotatedRect {
	if len(pts) == 0 {
		return RotatedRect{}
	}
	return rectAt(pts, angleDeg)
}

// rectAt fits the tightest rectangle at the given orientation around pts.
func rectAt(pts []Point, angleDeg float64) RotatedRect {
	rad := angleDeg * math.Pi / 180
	c, s := math.Cos(rad), math.Sin(rad)
	minU, maxU := math.Inf(1), math.Inf(-1)
	minV, maxV := math.Inf(1), math.Inf(-1)
	for _, p := range pts {
		u := p.X*c + p.Y*s
		v := -p.X*s + p.Y*c
		minU, maxU = math.Min(minU, u), math.Max(maxU, u)
		minV, maxV = math.Min(minV, v), math.Max(maxV, v)
	}
	cu, cv := (minU+maxU)/2, (minV+maxV)/2
	return RotatedRect{
		Center: Point{X: cu*c - cv*s, Y: cu*s + cv*c},
		Width:  maxU - minU,
		Height: maxV - minV,
		Angle:  angleDeg,
	}
}

// normalizeRect rewrites r so |Angle| <= 45 by swapping the axes.
func normalizeRect(r RotatedRect) RotatedRect {
	for r.Angle > 45 {
		r.Angle -= 90
		r.Width, r.Height = r.Height, r.Width
	}
	for r.Angle <= -45 {
		r.Angle += 90
		r.Width, r.Height = r.Height, r.Width
	}
	return r
}

// MinAreaRect returns the minimum-area enclosing rectangle of a convex hull
// (rotating calipers over hull edge directions), normalized to |Angle| <= 45.
func MinAreaRect(hull []Point) RotatedRect {
	if len(hull) == 0 {
		return RotatedRect{}
	}
	best := rectAt(hull, 0)
	bestArea := best.Width * best.Height
	for i := range hull {
		a, b := hull[i], hull[(i+1)%len(hull)]
		dx, dy := b.X-a.X, b.Y-a.Y
		if dx == 0 && dy == 0 {
			continue
		}
		angle := math.Atan2(dy, dx) * 180 / math.Pi
		r := rectAt(hull, angle)
		if area := r.Width * r.Height; area < bestArea-1e-9 {
			best, bestArea = r, area
		}
	}
	return normalizeRect(best)
}

func polygonArea(poly []Point) float64 {
	if len(poly) < 3 {
		return 0
	}
	sum := 0.0
	for i := range poly {
		a, b := poly[i], poly[(i+1)%len(poly)]
		sum += a.X*b.Y - b.X*a.Y
	}
	return math.Abs(sum) / 2
}

// countEnclosedHoles counts 4-connected background components inside the mask's
// bounding box that do not touch the bounding-box border and have at least
// minArea pixels (matching kropp's mask_hole_count).
func countEnclosedHoles(b *bitmap, minArea int) int {
	mw, mh := b.maxX-b.minX+1, b.maxY-b.minY+1
	if mw <= 2 || mh <= 2 {
		return 0
	}
	n := mw * mh
	bg := make([]bool, n)
	for y := 0; y < mh; y++ {
		srcRow := (b.minY + y) * b.w
		dstRow := y * mw
		for x := 0; x < mw; x++ {
			bg[dstRow+x] = !b.pix[srcRow+b.minX+x]
		}
	}
	visited := make([]bool, n)
	stack := make([]int, 0, 256)
	flood := func() int {
		area := 0
		for len(stack) > 0 {
			i := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			area++
			x, y := i%mw, i/mw
			if x > 0 && bg[i-1] && !visited[i-1] {
				visited[i-1] = true
				stack = append(stack, i-1)
			}
			if x+1 < mw && bg[i+1] && !visited[i+1] {
				visited[i+1] = true
				stack = append(stack, i+1)
			}
			if y > 0 && bg[i-mw] && !visited[i-mw] {
				visited[i-mw] = true
				stack = append(stack, i-mw)
			}
			if y+1 < mh && bg[i+mw] && !visited[i+mw] {
				visited[i+mw] = true
				stack = append(stack, i+mw)
			}
		}
		return area
	}
	seed := func(i int) {
		if bg[i] && !visited[i] {
			visited[i] = true
			stack = append(stack, i)
		}
	}
	for x := 0; x < mw; x++ {
		seed(x)
		seed((mh-1)*mw + x)
	}
	for y := 0; y < mh; y++ {
		seed(y * mw)
		seed(y*mw + (mw - 1))
	}
	flood()

	holes := 0
	for i := 0; i < n; i++ {
		if visited[i] || !bg[i] {
			continue
		}
		visited[i] = true
		stack = append(stack[:0], i)
		if flood() >= minArea {
			holes++
		}
	}
	return holes
}

// maskSideSupport measures what fraction of minRect's 4 sides are supported by
// nearby mask boundary pixels (in source coordinates), distinguishing discs
// from rectangles even when fill ratios are close.
func maskSideSupport(b *bitmap, kx, ky float64, minRect RotatedRect) float64 {
	if minRect.Width < 1 || minRect.Height < 1 {
		return 0
	}
	corners := minRect.Corners()
	c0, c1, c3 := corners[0], corners[1], corners[3]
	ux, uy := (c1.X-c0.X)/minRect.Width, (c1.Y-c0.Y)/minRect.Width
	vx, vy := (c3.X-c0.X)/minRect.Height, (c3.Y-c0.Y)/minRect.Height
	eps := math.Min(math.Max(math.Min(minRect.Width, minRect.Height)*0.02, math.Max(kx, ky)*1.5), math.Max(kx, ky)*4.0)

	sideBins := func(length float64) int {
		n := int(math.Ceil(length / (8.0 * math.Max(kx, ky))))
		return min(max(n, 4), 64)
	}
	markBin := func(bins []bool, coord, length float64) {
		t := coord / length
		if t < 0 {
			t = 0
		} else if t > 1 {
			t = 1
		}
		idx := int(math.Floor(t * float64(len(bins))))
		if idx >= len(bins) {
			idx = len(bins) - 1
		}
		bins[idx] = true
	}

	wBins := sideBins(minRect.Width)
	hBins := sideBins(minRect.Height)
	top := make([]bool, wBins)
	bottom := make([]bool, wBins)
	left := make([]bool, hBins)
	right := make([]bool, hBins)

	for y := b.minY; y <= b.maxY; y++ {
		for x := b.minX; x <= b.maxX; x++ {
			if !b.pix[y*b.w+x] {
				continue
			}
			// Only inspect mask boundary pixels.
			isEdge := x == 0 || y == 0 || x == b.w-1 || y == b.h-1 ||
				!b.pix[y*b.w+x-1] || !b.pix[y*b.w+x+1] ||
				!b.pix[(y-1)*b.w+x] || !b.pix[(y+1)*b.w+x]
			if !isEdge {
				continue
			}
			px := (float64(x) + 0.5) * kx
			py := (float64(y) + 0.5) * ky
			dx, dy := px-c0.X, py-c0.Y
			u := dx*ux + dy*uy
			v := dx*vx + dy*vy
			if u >= -eps && u <= minRect.Width+eps {
				if math.Abs(v) <= eps {
					markBin(top, u, minRect.Width)
				}
				if math.Abs(minRect.Height-v) <= eps {
					markBin(bottom, u, minRect.Width)
				}
			}
			if v >= -eps && v <= minRect.Height+eps {
				if math.Abs(u) <= eps {
					markBin(left, v, minRect.Height)
				}
				if math.Abs(minRect.Width-u) <= eps {
					markBin(right, v, minRect.Height)
				}
			}
		}
	}
	frac := func(bins []bool) float64 {
		hit := 0
		for _, ok := range bins {
			if ok {
				hit++
			}
		}
		return float64(hit) / float64(len(bins))
	}
	return (frac(top) + frac(bottom) + frac(left) + frac(right)) / 4.0
}

// chooseCropRect picks the crop rectangle for a hull: the minimum-area
// rectangle, unless the axis-aligned box is practically as tight (avoids
// pointless sub-degree rotations) or the object is not rectangular.
func chooseCropRect(hull []Point, maskArea, rectThreshold float64, nonRect bool) (RotatedRect, float64) {
	minRect := MinAreaRect(hull)
	axis := rectAt(hull, 0)
	minArea := minRect.Width * minRect.Height
	rectangularity := 0.0
	if minArea > 0 {
		rectangularity = math.Min(1, maskArea/minArea)
	}
	if nonRect || (rectThreshold > 0 && rectangularity < rectThreshold) {
		return axis, rectangularity
	}
	if axis.Width*axis.Height <= minArea*1.005 {
		return axis, rectangularity
	}
	return minRect, rectangularity
}

// Extract converts raw instances into distinct objects in source-pixel
// coordinates, ordered top-to-bottom then left-to-right.
func Extract(instances []Instance, srcW, srcH int, opts Options) []Object {
	if srcW <= 0 || srcH <= 0 || len(instances) == 0 {
		return nil
	}
	opts = opts.withDefaults()
	ww, wh := WorkingSize(srcW, srcH, opts.MaxWorkingSide)

	masks := make([]*bitmap, len(instances))
	parallel.For(len(instances), runtime.NumCPU(), func(start, end int) {
		for i := start; i < end; i++ {
			in := instances[i]
			b := &bitmap{w: ww, h: wh, pix: rasterize(in.Grid, ww, wh), label: in.Label, score: in.Score}
			if in.Label != "" {
				b.labels = []string{in.Label}
			}
			b.recomputeBounds()
			masks[i] = b
		}
	})
	nonEmpty := masks[:0]
	for _, m := range masks {
		if !m.empty() {
			nonEmpty = append(nonEmpty, m)
		}
	}
	merged := mergeByIoU(nonEmpty, opts.Overlap)

	kx := float64(srcW) / float64(ww)
	ky := float64(srcH) / float64(wh)
	minSide := 0.0
	if opts.MinSidePercent > 0 {
		minSide = opts.MinSidePercent / 100 * float64(min(ww, wh))
	}

	objects := make([]Object, 0, len(merged))
	for _, m := range merged {
		keepMainComponents(m, 0.15)
		if m.empty() {
			continue
		}
		longer := max(m.maxX-m.minX+1, m.maxY-m.minY+1)
		if float64(longer) < minSide {
			continue
		}
		cands := hullCandidates(m)
		for i := range cands {
			cands[i].X *= kx
			cands[i].Y *= ky
		}
		hull := ConvexHull(cands)
		if len(hull) < 3 {
			continue
		}
		area := float64(m.area) * kx * ky
		minRect := MinAreaRect(hull)
		minArea := minRect.Width * minRect.Height
		fillRatio := 0.0
		if minArea > 0 {
			fillRatio = math.Min(1, area/minArea)
		}
		sideSupport := maskSideSupport(m, kx, ky, minRect)
		nonRect := opts.RectangularityThreshold > 0 && (fillRatio < opts.RectangularityThreshold || sideSupport < 0.55)
		holeCount := 0
		if !nonRect {
			holeCount = countEnclosedHoles(m, max(64, m.area/1000))
		}
		rect, rectangularity := chooseCropRect(hull, area, opts.RectangularityThreshold, nonRect)
		clippedSides := 0
		if m.minX == 0 {
			clippedSides++
		}
		if m.minY == 0 {
			clippedSides++
		}
		if m.maxX == ww-1 {
			clippedSides++
		}
		if m.maxY == wh-1 {
			clippedSides++
		}
		mw, mh := m.maxX-m.minX+1, m.maxY-m.minY+1
		maskPix := make([]byte, mw*mh)
		for y := 0; y < mh; y++ {
			srcRow := (m.minY + y) * m.w
			dstRow := y * mw
			for x := 0; x < mw; x++ {
				if m.pix[srcRow+m.minX+x] {
					maskPix[dstRow+x] = 255
				}
			}
		}
		bounds := image.Rect(
			int(math.Floor(float64(m.minX)*kx)), int(math.Floor(float64(m.minY)*ky)),
			int(math.Ceil(float64(m.maxX+1)*kx)), int(math.Ceil(float64(m.maxY+1)*ky)),
		).Intersect(image.Rect(0, 0, srcW, srcH))
		label := m.label
		labels := append([]string(nil), m.labels...)
		objects = append(objects, Object{
			Label:            label,
			Labels:           labels,
			Score:            m.score,
			Area:             area,
			Rectangularity:   rectangularity,
			IsNonRectangular: nonRect,
			HoleCount:        holeCount,
			ClippedSides:     clippedSides,
			Rect:             rect,
			Hull:             hull,
			Bounds:           bounds,
			Mask: ObjectMask{
				W:     mw,
				H:     mh,
				Pix:   maskPix,
				WorkW: ww,
				WorkH: wh,
				OffX:  m.minX,
				OffY:  m.minY,
			},
		})
	}
	sortReadingOrder(objects)
	return objects
}

// sortReadingOrder orders objects in rows (top to bottom), left to right
// within a row. Two objects share a row when their vertical extents overlap
// by at least half of the shorter one.
func sortReadingOrder(objs []Object) {
	sort.SliceStable(objs, func(i, j int) bool {
		return objs[i].Bounds.Min.Y < objs[j].Bounds.Min.Y
	})
	var rows [][]Object
	for _, o := range objs {
		placed := false
		for ri := range rows {
			ref := rows[ri][0].Bounds
			ov := min(ref.Max.Y, o.Bounds.Max.Y) - max(ref.Min.Y, o.Bounds.Min.Y)
			if ov*2 >= min(ref.Dy(), o.Bounds.Dy()) {
				rows[ri] = append(rows[ri], o)
				placed = true
				break
			}
		}
		if !placed {
			rows = append(rows, []Object{o})
		}
	}
	k := 0
	for _, row := range rows {
		sort.SliceStable(row, func(i, j int) bool { return row[i].Bounds.Min.X < row[j].Bounds.Min.X })
		for _, o := range row {
			objs[k] = o
			k++
		}
	}
}

// PointInPolygon reports whether p is inside the polygon (even-odd rule).
func PointInPolygon(p Point, poly []Point) bool {
	inside := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		a, b := poly[i], poly[j]
		if (a.Y > p.Y) != (b.Y > p.Y) {
			x := a.X + (p.Y-a.Y)*(b.X-a.X)/(b.Y-a.Y)
			if p.X < x {
				inside = !inside
			}
		}
	}
	return inside
}

// HullArea is the area of an object's convex hull.
func (o Object) HullArea() float64 { return polygonArea(o.Hull) }

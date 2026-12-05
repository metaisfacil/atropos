package sam3

import (
	"math"
	"sort"
)

// DBPostProcess constants matching PaddleOCR PP-OCRv6_small_det inference.yml
// and kropp's angle.rs.
const (
	dbThresh    float32 = 0.2
	dbBoxThresh float32 = 0.45
	dbMinSize   float64 = 3.0
	dbUnclip    float64 = 1.4
)

type orientPoint struct {
	X, Y float64
}

// TextBox is a detected text line in cutout coordinates.
type TextBox struct {
	Corners [4]orientPoint
	Angle   float64 // long-axis orientation in (-90, 90] degrees
	Length  float64 // long-side length in cutout pixels
	Score   float32 // mean DB probability inside the detected core
}

// AngleEstimate summarizes the consensus text-line orientation.
type AngleEstimate struct {
	Degrees   float64 // dominant orientation relative to horizontal in (-90, 90]
	Anchor    float64 // orientation of the longest text line
	Agreement float64 // fraction of total box length agreeing with anchor
	Inliers   int
	Total     int
}

// orientationDist returns the distance between two 180°-periodic line
// orientations, in [0, 90].
func orientationDist(a, b float64) float64 {
	d := math.Mod(math.Mod(a-b, 180)+180, 180)
	return math.Min(d, 180-d)
}

// wrapOrientation wraps an angle difference into (-90, 90].
func wrapOrientation(x float64) float64 {
	a := math.Mod(math.Mod(x, 180)+180, 180)
	if a > 90 {
		a -= 180
	}
	return a
}

// RobustTextAngle reduces detected text boxes to a single consensus angle by
// anchoring on the longest line, keeping inliers within tolDeg, and averaging
// with length^2 weights (matching kropp's robust_text_angle).
func RobustTextAngle(boxes []TextBox, tolDeg float64) (AngleEstimate, bool) {
	if len(boxes) == 0 {
		return AngleEstimate{}, false
	}
	if tolDeg <= 0 {
		tolDeg = 10.0
	}
	bestIdx := 0
	totalW := 0.0
	for i, b := range boxes {
		totalW += b.Length
		if b.Length > boxes[bestIdx].Length {
			bestIdx = i
		}
	}
	if totalW <= 0 {
		return AngleEstimate{}, false
	}
	anchor := boxes[bestIdx].Angle

	var sw, acc, inlierW float64
	inliers := 0
	for _, b := range boxes {
		if orientationDist(b.Angle, anchor) <= tolDeg {
			w2 := b.Length * b.Length
			acc += w2 * wrapOrientation(b.Angle-anchor)
			sw += w2
			inlierW += b.Length
			inliers++
		}
	}
	center := anchor
	if sw > 0 {
		center = wrapOrientation(anchor + acc/sw)
	}
	return AngleEstimate{
		Degrees:   center,
		Anchor:    anchor,
		Agreement: inlierW / totalW,
		Inliers:   inliers,
		Total:     len(boxes),
	}, true
}

// dbPostProcess turns a PP-OCRv6 probability map (pw×ph) into oriented
// TextBoxes in cutout pixel coordinates (cropW×cropH).
func dbPostProcess(prob []float32, pw, ph, cropW, cropH int) []TextBox {
	if pw <= 0 || ph <= 0 || cropW <= 0 || cropH <= 0 || len(prob) < pw*ph {
		return nil
	}
	sx := float64(cropW) / float64(pw)
	sy := float64(cropH) / float64(ph)

	bin := make([]bool, pw*ph)
	for i := 0; i < pw*ph; i++ {
		bin[i] = prob[i] > dbThresh
	}
	visited := make([]bool, pw*ph)
	stack := make([]int, 0, 256)
	rowMin := make([]int, ph)
	rowMax := make([]int, ph)
	for i := range rowMin {
		rowMin[i] = pw
		rowMax[i] = -1
	}

	var boxes []TextBox
	var touchedRows []int
	for startY := 0; startY < ph; startY++ {
		for startX := 0; startX < pw; startX++ {
			start := startY*pw + startX
			if !bin[start] || visited[start] {
				continue
			}
			visited[start] = true
			stack = append(stack[:0], start)
			touchedRows = touchedRows[:0]

			for len(stack) > 0 {
				idx := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				x, y := idx%pw, idx/pw
				if rowMax[y] < 0 {
					touchedRows = append(touchedRows, y)
				}
				if x < rowMin[y] {
					rowMin[y] = x
				}
				if x > rowMax[y] {
					rowMax[y] = x
				}
				for ny := max(0, y-1); ny <= min(ph-1, y+1); ny++ {
					rowOff := ny * pw
					for nx := max(0, x-1); nx <= min(pw-1, x+1); nx++ {
						q := rowOff + nx
						if bin[q] && !visited[q] {
							visited[q] = true
							stack = append(stack, q)
						}
					}
				}
			}

			pts := make([]orientPoint, 0, len(touchedRows)*2)
			for _, y := range touchedRows {
				l, r := rowMin[y], rowMax[y]
				rowMin[y], rowMax[y] = pw, -1
				fy := float64(y)
				pts = append(pts, orientPoint{float64(l), fy})
				if r != l {
					pts = append(pts, orientPoint{float64(r), fy})
				}
			}
			if len(pts) < 3 {
				continue
			}
			rect, ok := fitMinAreaRect(pts)
			if !ok || math.Min(rect.w, rect.h) < dbMinSize {
				continue
			}
			score := dbBoxScore(prob, pw, ph, rect.corners)
			if score < dbBoxThresh {
				continue
			}
			expanded := unclipPolygon(rect.corners[:], dbUnclip)
			rect, ok = fitMinAreaRect(expanded)
			if !ok {
				continue
			}
			var scaled [4]orientPoint
			for i, c := range rect.corners {
				scaled[i] = orientPoint{c.X * sx, c.Y * sy}
			}
			rect, ok = fitMinAreaRect(scaled[:])
			if !ok {
				continue
			}
			boxes = append(boxes, TextBox{
				Corners: rect.corners,
				Angle:   rect.longAxisDeg(),
				Length:  math.Max(rect.w, rect.h),
				Score:   score,
			})
		}
	}
	return boxes
}

type minAreaRect2D struct {
	w, h    float64
	angle   float64 // radians
	corners [4]orientPoint
}

func (r minAreaRect2D) longAxisDeg() float64 {
	a := r.angle
	if r.w < r.h {
		a += math.Pi / 2
	}
	return wrapOrientation(a * 180 / math.Pi)
}

func orientConvexHull(points []orientPoint) []orientPoint {
	if len(points) < 3 {
		return append([]orientPoint(nil), points...)
	}
	pts := append([]orientPoint(nil), points...)
	sort.Slice(pts, func(i, j int) bool {
		if pts[i].X != pts[j].X {
			return pts[i].X < pts[j].X
		}
		return pts[i].Y < pts[j].Y
	})
	dedup := pts[:0]
	for _, p := range pts {
		if len(dedup) == 0 || dedup[len(dedup)-1] != p {
			dedup = append(dedup, p)
		}
	}
	if len(dedup) < 3 {
		return dedup
	}
	cross := func(o, a, b orientPoint) float64 {
		return (a.X-o.X)*(b.Y-o.Y) - (a.Y-o.Y)*(b.X-o.X)
	}
	hull := make([]orientPoint, 0, 2*len(dedup))
	for _, p := range dedup {
		for len(hull) >= 2 && cross(hull[len(hull)-2], hull[len(hull)-1], p) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, p)
	}
	lower := len(hull) + 1
	for i := len(dedup) - 2; i >= 0; i-- {
		p := dedup[i]
		for len(hull) >= lower && cross(hull[len(hull)-2], hull[len(hull)-1], p) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, p)
	}
	return hull[:len(hull)-1]
}

func fitMinAreaRect(points []orientPoint) (minAreaRect2D, bool) {
	hull := orientConvexHull(points)
	if len(hull) < 3 {
		return minAreaRect2D{}, false
	}
	n := len(hull)
	bestArea := math.Inf(1)
	var best minAreaRect2D
	found := false
	for i := 0; i < n; i++ {
		p0 := hull[i]
		p1 := hull[(i+1)%n]
		ex, ey := p1.X-p0.X, p1.Y-p0.Y
		el := math.Hypot(ex, ey)
		if el < 1e-9 {
			continue
		}
		ux, uy := ex/el, ey/el
		vx, vy := -uy, ux

		minU, maxU := math.Inf(1), math.Inf(-1)
		minV, maxV := math.Inf(1), math.Inf(-1)
		for _, q := range hull {
			pu := q.X*ux + q.Y*uy
			pv := q.X*vx + q.Y*vy
			if pu < minU {
				minU = pu
			}
			if pu > maxU {
				maxU = pu
			}
			if pv < minV {
				minV = pv
			}
			if pv > maxV {
				maxV = pv
			}
		}
		w, h := maxU-minU, maxV-minV
		if w*h < bestArea {
			bestArea = w * h
			toXY := func(pu, pv float64) orientPoint {
				return orientPoint{X: pu*ux + pv*vx, Y: pu*uy + pv*vy}
			}
			best = minAreaRect2D{
				w:     w,
				h:     h,
				angle: math.Atan2(uy, ux),
				corners: [4]orientPoint{
					toXY(minU, minV),
					toXY(maxU, minV),
					toXY(maxU, maxV),
					toXY(minU, maxV),
				},
			}
			found = true
		}
	}
	return best, found
}

func signedPolygonArea(poly []orientPoint) float64 {
	n := len(poly)
	sum := 0.0
	for i := 0; i < n; i++ {
		a := poly[i]
		b := poly[(i+1)%n]
		sum += a.X*b.Y - b.X*a.Y
	}
	return sum / 2.0
}

func polygonPerimeter(poly []orientPoint) float64 {
	n := len(poly)
	sum := 0.0
	for i := 0; i < n; i++ {
		a := poly[i]
		b := poly[(i+1)%n]
		sum += math.Hypot(b.X-a.X, b.Y-a.Y)
	}
	return sum
}

func lineIntersection(p1, p2, p3, p4 orientPoint) (orientPoint, bool) {
	d := (p1.X-p2.X)*(p3.Y-p4.Y) - (p1.Y-p2.Y)*(p3.X-p4.X)
	if math.Abs(d) < 1e-9 {
		return orientPoint{}, false
	}
	a := p1.X*p2.Y - p1.Y*p2.X
	b := p3.X*p4.Y - p3.Y*p4.X
	x := (a*(p3.X-p4.X) - (p1.X-p2.X)*b) / d
	y := (a*(p3.Y-p4.Y) - (p1.Y-p2.Y)*b) / d
	return orientPoint{X: x, Y: y}, true
}

// unclipPolygon expands a convex polygon outward by area*ratio/perimeter
// using miter joins (matching PaddleOCR's DBPostProcess / kropp's unclip).
func unclipPolygon(poly []orientPoint, ratio float64) []orientPoint {
	n := len(poly)
	if n < 3 {
		return append([]orientPoint(nil), poly...)
	}
	sa := signedPolygonArea(poly)
	area := math.Abs(sa)
	perim := polygonPerimeter(poly)
	if perim < 1e-9 {
		return append([]orientPoint(nil), poly...)
	}
	dist := area * ratio / perim

	p := append([]orientPoint(nil), poly...)
	if sa < 0 {
		for i, j := 0, len(p)-1; i < j; i, j = i+1, j-1 {
			p[i], p[j] = p[j], p[i]
		}
	}

	type edge struct{ a, b orientPoint }
	edges := make([]edge, 0, n)
	for i := 0; i < n; i++ {
		a := p[i]
		b := p[(i+1)%n]
		dx, dy := b.X-a.X, b.Y-a.Y
		l := math.Hypot(dx, dy)
		if l < 1e-9 {
			continue
		}
		nx, ny := dy/l*dist, -dx/l*dist
		edges = append(edges, edge{
			a: orientPoint{X: a.X + nx, Y: a.Y + ny},
			b: orientPoint{X: b.X + nx, Y: b.Y + ny},
		})
	}
	m := len(edges)
	out := make([]orientPoint, 0, m)
	for i := 0; i < m; i++ {
		prev := edges[(i+m-1)%m]
		cur := edges[i]
		if pt, ok := lineIntersection(prev.a, prev.b, cur.a, cur.b); ok {
			out = append(out, pt)
		} else {
			out = append(out, cur.a)
		}
	}
	return out
}

func dbBoxScore(prob []float32, pw, ph int, corners [4]orientPoint) float32 {
	xmin, xmax := corners[0].X, corners[0].X
	ymin, ymax := corners[0].Y, corners[0].Y
	for _, c := range corners[1:] {
		if c.X < xmin {
			xmin = c.X
		}
		if c.X > xmax {
			xmax = c.X
		}
		if c.Y < ymin {
			ymin = c.Y
		}
		if c.Y > ymax {
			ymax = c.Y
		}
	}
	x0 := min(max(int(math.Floor(xmin)), 0), pw-1)
	x1 := min(max(int(math.Ceil(xmax)), 0), pw-1)
	y0 := min(max(int(math.Floor(ymin)), 0), ph-1)
	y1 := min(max(int(math.Ceil(ymax)), 0), ph-1)

	sum := 0.0
	count := 0
	for y := y0; y <= y1; y++ {
		fy := float64(y)
		row := prob[y*pw:]
		for x := x0; x <= x1; x++ {
			if pointInConvexQuad(orientPoint{float64(x), fy}, corners) {
				sum += float64(row[x])
				count++
			}
		}
	}
	if count == 0 {
		return 0
	}
	return float32(sum / float64(count))
}

func pointInConvexQuad(p orientPoint, c [4]orientPoint) bool {
	sign := 0
	for i := 0; i < 4; i++ {
		a := c[i]
		b := c[(i+1)%4]
		cr := (b.X-a.X)*(p.Y-a.Y) - (b.Y-a.Y)*(p.X-a.X)
		s := 0
		if cr > 0 {
			s = 1
		} else if cr < 0 {
			s = -1
		}
		if s != 0 {
			if sign == 0 {
				sign = s
			} else if s != sign {
				return false
			}
		}
	}
	return true
}

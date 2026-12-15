package patchmatch

import (
	"context"
	"image"
	"math"
)

type gradientBlendCtxKey struct{}

// WithGradientBlend returns a derived context that enables or disables the
// NNF-voted edge-aware Screened Poisson gradient-blending pass during Fill,
// FillBounds, and FillROI. When unset on ctx, gradient blending defaults to
// enabled.
func WithGradientBlend(ctx context.Context, enabled bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, gradientBlendCtxKey{}, enabled)
}

// GradientBlendEnabled reports whether the gradient-blending pass is enabled
// for ctx.
func GradientBlendEnabled(ctx context.Context) bool {
	if ctx != nil {
		if v, ok := ctx.Value(gradientBlendCtxKey{}).(bool); ok {
			return v
		}
	}
	return defaultPoissonParams.enabled
}

// poissonParams configures the NNF-voted edge-aware Screened Poisson
// reconstruction pass.
type poissonParams struct {
	enabled    bool
	edgeSigma  float64 // structural edge threshold (RMS RGB) for conductance stop
	lambdaBase float64 // baseline screening weight (interior holes)
	lambdaPeel float64 // screening weight when hole touches image border (open Neumann)
	lambdaEdge float64 // extra screening weight on pixels adjacent to strong structural edges
	maxIters   int
	tol        float64 // RMS residual stopping tolerance in code values
}

var defaultPoissonParams = poissonParams{
	enabled:    true,
	edgeSigma:  36.0,
	lambdaBase: 1e-4,
	lambdaPeel: 0.02,
	lambdaEdge: 0.15,
	maxIters:   120,
	tol:        0.02,
}

// synthesisPoissonBlend refines the finest-level voted output by solving an
// edge-aware Screened Poisson equation whose target gradient field is voted
// directly from the interiors of the matched 7x7 source patches in level.nnf.
//
// Because every source patch is seam-free internally, voting patch-interior
// gradients removes both outer mask boundary seams and internal block seams on
// smooth/curved gradients while retaining high-frequency texture and curvature.
// Edge-stopping conductance gated on both RGB steps and overlapping-patch vote
// variance prevents blurring or color bleeding across sharp high-contrast
// boundaries (text, stripes, borders, disc hubs).
func synthesisPoissonBlend(ctx context.Context, level *synthesisLevel, voted *image.NRGBA, peel bool, cfg poissonParams) (*image.NRGBA, error) {
	if !cfg.enabled || level == nil || voted == nil || level.mask == nil || level.src == nil || len(level.coherence) == 0 {
		return voted, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w, h := level.w, level.h
	if w < synthesisPatchSize || h < synthesisPatchSize || level.painted.Empty() {
		return voted, nil
	}

	// Build compact hole-pixel index over the painted bounding box.
	pb := level.painted
	pw, ph := pb.Dx(), pb.Dy()
	// Pad local ROI by 1 px so every 4-neighbor of every hole pixel lies in roi.
	roi := image.Rect(
		maxInt(0, pb.Min.X-1),
		maxInt(0, pb.Min.Y-1),
		minInt(w, pb.Max.X+1),
		minInt(h, pb.Max.Y+1),
	)
	rw, rh := roi.Dx(), roi.Dy()

	// Map (x,y) inside roi to compact hole id [0..n), or -1 if unmasked.
	roiHole := make([]int32, rw*rh)
	for i := range roiHole {
		roiHole[i] = -1
	}
	type holeCoord struct{ x, y int32 }
	coords := make([]holeCoord, 0, pw*ph/2)
	for y := pb.Min.Y; y < pb.Max.Y; y++ {
		mRow := y * level.mask.Stride
		rRow := (y - roi.Min.Y) * rw
		for x := pb.Min.X; x < pb.Max.X; x++ {
			if level.mask.Pix[mRow+x] != 0 {
				roiHole[rRow+(x-roi.Min.X)] = int32(len(coords))
				coords = append(coords, holeCoord{x: int32(x), y: int32(y)})
			}
		}
	}
	n := len(coords)
	if n == 0 {
		return voted, nil
	}

	// Initial composite RGB over roi: original source outside mask, voted inside.
	initRGB := make([][3]float32, rw*rh)
	validDirichlet := make([]bool, rw*rh)
	for y := roi.Min.Y; y < roi.Max.Y; y++ {
		mRow := y * level.mask.Stride
		sRow := y * level.src.Stride
		vRow := y * voted.Stride
		rRow := (y - roi.Min.Y) * rw
		for x := roi.Min.X; x < roi.Max.X; x++ {
			ri := rRow + (x - roi.Min.X)
			if level.mask.Pix[mRow+x] != 0 {
				vi := vRow + x*4
				initRGB[ri] = [3]float32{float32(voted.Pix[vi]), float32(voted.Pix[vi+1]), float32(voted.Pix[vi+2])}
			} else {
				si := sRow + x*4
				initRGB[ri] = [3]float32{float32(level.src.Pix[si]), float32(level.src.Pix[si+1]), float32(level.src.Pix[si+2])}
				// Only visible unmasked pixels act as Dirichlet color boundaries;
				// transparent pixels (A == 0) act as Neumann so garbage RGB cannot bleed.
				validDirichlet[ri] = level.src.Pix[si+3] > 0
			}
		}
	}

	// Single fused scatter pass over active patch centers: accumulates per-pixel
	// vote mean/variance across the entire roi (including the 1-px exterior
	// boundary ring) and coherence-weighted horizontal/vertical patch-interior
	// gradients in one L1-friendly pass over level.active.
	valSum := make([][3]float64, rw*rh)
	valSqSum := make([][3]float64, rw*rh)
	valW := make([]float64, rw*rh)
	gxSum := make([][3]float64, rw*rh)
	gxW := make([]float64, rw*rh)
	gySum := make([][3]float64, rw*rh)
	gyW := make([]float64, rw*rh)

	srcPix := level.src.Pix
	srcStride := level.src.Stride
	var patch [synthesisPatchSize][synthesisPatchSize][3]float64

	for cy := level.active.Min.Y; cy < level.active.Max.Y; cy++ {
		tyBase := cy - synthesisPatchHalf
		if tyBase+synthesisPatchSize <= roi.Min.Y || tyBase >= roi.Max.Y {
			continue
		}
		fieldRow := (cy-level.active.Min.Y)*level.fieldStride - level.active.Min.X
		for cx := level.active.Min.X; cx < level.active.Max.X; cx++ {
			txBase := cx - synthesisPatchHalf
			if txBase+synthesisPatchSize <= roi.Min.X || txBase >= roi.Max.X {
				continue
			}
			id := fieldRow + cx
			wt := float64(level.coherence[id])
			if wt == 0 {
				continue
			}
			m := level.nnf[id]
			sxBase := int(m.x) - synthesisPatchHalf
			syBase := int(m.y) - synthesisPatchHalf
			for py := 0; py < synthesisPatchSize; py++ {
				rowOff := (syBase+py)*srcStride + sxBase*4
				for px := 0; px < synthesisPatchSize; px++ {
					si := rowOff + px*4
					patch[py][px][0] = float64(srcPix[si])
					patch[py][px][1] = float64(srcPix[si+1])
					patch[py][px][2] = float64(srcPix[si+2])
				}
			}

			py0 := maxInt(0, roi.Min.Y-tyBase)
			py1 := minInt(synthesisPatchSize, roi.Max.Y-tyBase)
			px0 := maxInt(0, roi.Min.X-txBase)
			px1 := minInt(synthesisPatchSize, roi.Max.X-txBase)
			for py := py0; py < py1; py++ {
				ry := (tyBase + py) - roi.Min.Y
				rRow := ry * rw
				hasBottom := py+1 < synthesisPatchSize && ry+1 < rh
				for px := px0; px < px1; px++ {
					rx := (txBase + px) - roi.Min.X
					ri := rRow + rx
					hid := roiHole[ri]
					p0 := patch[py][px]
					valSum[ri][0] += wt * p0[0]
					valSum[ri][1] += wt * p0[1]
					valSum[ri][2] += wt * p0[2]
					valSqSum[ri][0] += wt * p0[0] * p0[0]
					valSqSum[ri][1] += wt * p0[1] * p0[1]
					valSqSum[ri][2] += wt * p0[2] * p0[2]
					valW[ri] += wt
					if px+1 < synthesisPatchSize && rx+1 < rw {
						if hid >= 0 || roiHole[ri+1] >= 0 {
							pr := patch[py][px+1]
							gxSum[ri][0] += wt * (pr[0] - p0[0])
							gxSum[ri][1] += wt * (pr[1] - p0[1])
							gxSum[ri][2] += wt * (pr[2] - p0[2])
							gxW[ri] += wt
						}
					}
					if hasBottom {
						if hid >= 0 || roiHole[ri+rw] >= 0 {
							pb0 := patch[py+1][px]
							gySum[ri][0] += wt * (pb0[0] - p0[0])
							gySum[ri][1] += wt * (pb0[1] - p0[1])
							gySum[ri][2] += wt * (pb0[2] - p0[2])
							gyW[ri] += wt
						}
					}
				}
			}
		}
	}

	// Finalize per-pixel patch disagreement across roi (including unmasked
	// boundary pixels): combines overlapping-patch variance (bimodal edge
	// collisions) and, for known boundary pixels, mismatch between the voted
	// patch mean and the true source pixel (1-px-shifted sharp edge hitting the
	// mask boundary, which otherwise injects a spurious boundary gradient jump).
	voteDisagreeSq := make([]float64, rw*rh)
	for ri := 0; ri < rw*rh; ri++ {
		if valW[ri] <= 0 {
			continue
		}
		inv := 1.0 / valW[ri]
		var variance, meanErr float64
		for ch := 0; ch < 3; ch++ {
			mean := valSum[ri][ch] * inv
			d := valSqSum[ri][ch]*inv - mean*mean
			if d > 0 {
				variance += d
			}
			if roiHole[ri] < 0 {
				e := mean - float64(initRGB[ri][ch])
				meanErr += e * e
			}
		}
		// Scale voteVar by 2.25 (= 1.5^2): a 50/50 step of height H has std H/2,
		// so 1.5*std = 0.75*H matches the step magnitude scale of gRaw.
		vSq := 2.25 * (variance / 3.0)
		if roiHole[ri] < 0 {
			if eSq := meanErr / 3.0; eSq > vSq {
				vSq = eSq
			}
		}
		voteDisagreeSq[ri] = vSq
	}

	invSigSq := 0.0
	if cfg.edgeSigma > 0 {
		invSigSq = 1.0 / (cfg.edgeSigma * cfg.edgeSigma)
	}
	edgeConductance := func(i0, i1 int, v [3]float64) float64 {
		if invSigSq == 0 {
			return 1
		}
		a, b := initRGB[i0], initRGB[i1]
		dr, dg, db := float64(b[0]-a[0]), float64(b[1]-a[1]), float64(b[2]-a[2])
		gSq := (dr*dr + dg*dg + db*db) / 3.0
		if vSq := (v[0]*v[0] + v[1]*v[1] + v[2]*v[2]) / 3.0; vSq > gSq {
			gSq = vSq
		}
		if vs := voteDisagreeSq[i0]; vs > gSq {
			gSq = vs
		}
		if vs := voteDisagreeSq[i1]; vs > gSq {
			gSq = vs
		}
		t2 := gSq * invSigSq
		return math.Exp(-t2 * t2)
	}

	// Sparse SPD linear system over the n hole pixels:
	// neighbors order: 0=left, 1=up (both < i), 2=right, 3=down (both > i).
	type poissonRow struct {
		nb   [4]int32   // neighbor hole index or -1
		wt   [4]float64 // off-diagonal weight w_pq for hole neighbors
		diag float64    // lambda_p + sum_{q in N(p)} w_pq
		deg  uint8      // number of active (in-hole or valid Dirichlet) neighbors
		rhs  [3]float64
	}
	rows := make([]poissonRow, n)
	for i := range rows {
		rows[i].nb = [4]int32{-1, -1, -1, -1}
	}

	// Horizontal edges: (x, y) -> (x+1, y)
	edgeMinX, edgeMaxX := maxInt(0, pb.Min.X-1), minInt(w-1, pb.Max.X)
	for y := pb.Min.Y; y < pb.Max.Y; y++ {
		rRow := (y - roi.Min.Y) * rw
		for x := edgeMinX; x < edgeMaxX; x++ {
			iL := rRow + (x - roi.Min.X)
			iR := iL + 1
			idL := roiHole[iL]
			idR := roiHole[iR]
			if idL < 0 && idR < 0 {
				continue
			}
			if idL < 0 && !validDirichlet[iL] {
				continue
			}
			if idR < 0 && !validDirichlet[iR] {
				continue
			}
			var vx [3]float64
			if wSum := gxW[iL]; wSum > 0 {
				inv := 1.0 / wSum
				vx[0] = gxSum[iL][0] * inv
				vx[1] = gxSum[iL][1] * inv
				vx[2] = gxSum[iL][2] * inv
			} else {
				vx[0] = float64(initRGB[iR][0] - initRGB[iL][0])
				vx[1] = float64(initRGB[iR][1] - initRGB[iL][1])
				vx[2] = float64(initRGB[iR][2] - initRGB[iL][2])
			}
			wt := edgeConductance(iL, iR, vx)
			if wt < 0.999 {
				pL, pR := initRGB[iL], initRGB[iR]
				for ch := 0; ch < 3; ch++ {
					dp := float64(pR[ch] - pL[ch])
					vx[ch] = dp + wt*(vx[ch]-dp)
				}
			}
			if idL >= 0 && idR >= 0 {
				rows[idL].nb[2] = idR
				rows[idL].wt[2] = wt
				rows[idL].diag += wt
				rows[idL].deg++
				rows[idL].rhs[0] -= wt * vx[0]
				rows[idL].rhs[1] -= wt * vx[1]
				rows[idL].rhs[2] -= wt * vx[2]

				rows[idR].nb[0] = idL
				rows[idR].wt[0] = wt
				rows[idR].diag += wt
				rows[idR].deg++
				rows[idR].rhs[0] += wt * vx[0]
				rows[idR].rhs[1] += wt * vx[1]
				rows[idR].rhs[2] += wt * vx[2]
			} else if idL >= 0 {
				q := initRGB[iR]
				rows[idL].diag += wt
				rows[idL].deg++
				rows[idL].rhs[0] += wt * (float64(q[0]) - vx[0])
				rows[idL].rhs[1] += wt * (float64(q[1]) - vx[1])
				rows[idL].rhs[2] += wt * (float64(q[2]) - vx[2])
			} else {
				q := initRGB[iL]
				rows[idR].diag += wt
				rows[idR].deg++
				rows[idR].rhs[0] += wt * (float64(q[0]) + vx[0])
				rows[idR].rhs[1] += wt * (float64(q[1]) + vx[1])
				rows[idR].rhs[2] += wt * (float64(q[2]) + vx[2])
			}
		}
	}

	// Vertical edges: (x, y) -> (x, y+1)
	edgeMinY, edgeMaxY := maxInt(0, pb.Min.Y-1), minInt(h-1, pb.Max.Y)
	for y := edgeMinY; y < edgeMaxY; y++ {
		rRow := (y - roi.Min.Y) * rw
		for x := pb.Min.X; x < pb.Max.X; x++ {
			iT := rRow + (x - roi.Min.X)
			iB := iT + rw
			idT := roiHole[iT]
			idB := roiHole[iB]
			if idT < 0 && idB < 0 {
				continue
			}
			if idT < 0 && !validDirichlet[iT] {
				continue
			}
			if idB < 0 && !validDirichlet[iB] {
				continue
			}
			var vy [3]float64
			if wSum := gyW[iT]; wSum > 0 {
				inv := 1.0 / wSum
				vy[0] = gySum[iT][0] * inv
				vy[1] = gySum[iT][1] * inv
				vy[2] = gySum[iT][2] * inv
			} else {
				vy[0] = float64(initRGB[iB][0] - initRGB[iT][0])
				vy[1] = float64(initRGB[iB][1] - initRGB[iT][1])
				vy[2] = float64(initRGB[iB][2] - initRGB[iT][2])
			}
			wt := edgeConductance(iT, iB, vy)
			if wt < 0.999 {
				pT, pB := initRGB[iT], initRGB[iB]
				for ch := 0; ch < 3; ch++ {
					dp := float64(pB[ch] - pT[ch])
					vy[ch] = dp + wt*(vy[ch]-dp)
				}
			}
			if idT >= 0 && idB >= 0 {
				rows[idT].nb[3] = idB
				rows[idT].wt[3] = wt
				rows[idT].diag += wt
				rows[idT].deg++
				rows[idT].rhs[0] -= wt * vy[0]
				rows[idT].rhs[1] -= wt * vy[1]
				rows[idT].rhs[2] -= wt * vy[2]

				rows[idB].nb[1] = idT
				rows[idB].wt[1] = wt
				rows[idB].diag += wt
				rows[idB].deg++
				rows[idB].rhs[0] += wt * vy[0]
				rows[idB].rhs[1] += wt * vy[1]
				rows[idB].rhs[2] += wt * vy[2]
			} else if idT >= 0 {
				q := initRGB[iB]
				rows[idT].diag += wt
				rows[idT].deg++
				rows[idT].rhs[0] += wt * (float64(q[0]) - vy[0])
				rows[idT].rhs[1] += wt * (float64(q[1]) - vy[1])
				rows[idT].rhs[2] += wt * (float64(q[2]) - vy[2])
			} else {
				q := initRGB[iT]
				rows[idB].diag += wt
				rows[idB].deg++
				rows[idB].rhs[0] += wt * (float64(q[0]) + vy[0])
				rows[idB].rhs[1] += wt * (float64(q[1]) + vy[1])
				rows[idB].rhs[2] += wt * (float64(q[2]) + vy[2])
			}
		}
	}

	// Add screening term lambda_p * (u_p - P_p).
	baseLam := cfg.lambdaBase
	if peel {
		baseLam = cfg.lambdaPeel
	}
	u := make([][3]float64, n)
	for i, c := range coords {
		p := initRGB[(int(c.y)-roi.Min.Y)*rw+(int(c.x)-roi.Min.X)]
		u[i] = [3]float64{float64(p[0]), float64(p[1]), float64(p[2])}
		edgeIsolation := 0.0
		if rows[i].deg > 0 {
			edgeIsolation = math.Max(0, 1.0-rows[i].diag/float64(rows[i].deg))
		}
		lam := baseLam + cfg.lambdaEdge*edgeIsolation*edgeIsolation
		if rows[i].diag+lam < 1e-9 {
			lam = 1.0
		}
		rows[i].diag += lam
		rows[i].rhs[0] += lam * u[i][0]
		rows[i].rhs[1] += lam * u[i][1]
		rows[i].rhs[2] += lam * u[i][2]
	}

	// Solve A u = rhs for all 3 RGB channels simultaneously using Symmetric
	// Gauss-Seidel Preconditioned Conjugate Gradient (SGS-PCG), warm-started at P.
	r := make([][3]float64, n)
	z := make([][3]float64, n)
	pVec := make([][3]float64, n)
	ap := make([][3]float64, n)

	var maxR float64
	for i := 0; i < n; i++ {
		row := &rows[i]
		for ch := 0; ch < 3; ch++ {
			au := row.diag * u[i][ch]
			if nb := row.nb[0]; nb >= 0 {
				au -= row.wt[0] * u[nb][ch]
			}
			if nb := row.nb[1]; nb >= 0 {
				au -= row.wt[1] * u[nb][ch]
			}
			if nb := row.nb[2]; nb >= 0 {
				au -= row.wt[2] * u[nb][ch]
			}
			if nb := row.nb[3]; nb >= 0 {
				au -= row.wt[3] * u[nb][ch]
			}
			res := row.rhs[ch] - au
			r[i][ch] = res
			if ar := math.Abs(res); ar > maxR {
				maxR = ar
			}
		}
	}

	if maxR > cfg.tol {
		applySGS := func(dst, src [][3]float64) {
			for i := 0; i < n; i++ {
				row := &rows[i]
				invD := 1.0 / row.diag
				nb0, nb1 := row.nb[0], row.nb[1]
				w0, w1 := row.wt[0], row.wt[1]
				for ch := 0; ch < 3; ch++ {
					s := src[i][ch]
					if nb0 >= 0 {
						s += w0 * dst[nb0][ch]
					}
					if nb1 >= 0 {
						s += w1 * dst[nb1][ch]
					}
					dst[i][ch] = s * invD
				}
			}
			for i := n - 1; i >= 0; i-- {
				row := &rows[i]
				invD := 1.0 / row.diag
				nb2, nb3 := row.nb[2], row.nb[3]
				w2, w3 := row.wt[2], row.wt[3]
				for ch := 0; ch < 3; ch++ {
					var s float64
					if nb2 >= 0 {
						s += w2 * dst[nb2][ch]
					}
					if nb3 >= 0 {
						s += w3 * dst[nb3][ch]
					}
					dst[i][ch] += s * invD
				}
			}
		}

		applySGS(z, r)
		copy(pVec, z)
		var rz [3]float64
		for i := 0; i < n; i++ {
			rz[0] += r[i][0] * z[i][0]
			rz[1] += r[i][1] * z[i][1]
			rz[2] += r[i][2] * z[i][2]
		}

		tolSq := cfg.tol * cfg.tol * float64(n)
		for iter := 0; iter < cfg.maxIters; iter++ {
			if iter&15 == 15 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			var pAp [3]float64
			for i := 0; i < n; i++ {
				row := &rows[i]
				d := row.diag
				nb0, nb1, nb2, nb3 := row.nb[0], row.nb[1], row.nb[2], row.nb[3]
				w0, w1, w2, w3 := row.wt[0], row.wt[1], row.wt[2], row.wt[3]
				for ch := 0; ch < 3; ch++ {
					val := d * pVec[i][ch]
					if nb0 >= 0 {
						val -= w0 * pVec[nb0][ch]
					}
					if nb1 >= 0 {
						val -= w1 * pVec[nb1][ch]
					}
					if nb2 >= 0 {
						val -= w2 * pVec[nb2][ch]
					}
					if nb3 >= 0 {
						val -= w3 * pVec[nb3][ch]
					}
					ap[i][ch] = val
					pAp[ch] += pVec[i][ch] * val
				}
			}
			var alpha [3]float64
			for ch := 0; ch < 3; ch++ {
				if pAp[ch] > 1e-24 {
					alpha[ch] = rz[ch] / pAp[ch]
				}
			}
			var rNormSq [3]float64
			for i := 0; i < n; i++ {
				for ch := 0; ch < 3; ch++ {
					u[i][ch] += alpha[ch] * pVec[i][ch]
					res := r[i][ch] - alpha[ch]*ap[i][ch]
					r[i][ch] = res
					rNormSq[ch] += res * res
				}
			}
			if rNormSq[0] <= tolSq && rNormSq[1] <= tolSq && rNormSq[2] <= tolSq {
				break
			}
			applySGS(z, r)
			var rzNew [3]float64
			for i := 0; i < n; i++ {
				rzNew[0] += r[i][0] * z[i][0]
				rzNew[1] += r[i][1] * z[i][1]
				rzNew[2] += r[i][2] * z[i][2]
			}
			var beta [3]float64
			for ch := 0; ch < 3; ch++ {
				if rz[ch] > 1e-24 {
					beta[ch] = rzNew[ch] / rz[ch]
				}
			}
			for i := 0; i < n; i++ {
				for ch := 0; ch < 3; ch++ {
					pVec[i][ch] = z[i][ch] + beta[ch]*pVec[i][ch]
				}
			}
			rz = rzNew
		}
	}

	out := cloneNRGBA(voted)
	for i, c := range coords {
		di := int(c.y)*out.Stride + int(c.x)*4
		out.Pix[di] = byte(clampInt(int(math.Round(u[i][0])), 0, 255))
		out.Pix[di+1] = byte(clampInt(int(math.Round(u[i][1])), 0, 255))
		out.Pix[di+2] = byte(clampInt(int(math.Round(u[i][2])), 0, 255))
	}
	return out, nil
}

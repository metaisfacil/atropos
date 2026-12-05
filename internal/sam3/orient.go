package sam3

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"sort"
	"sync"

	"atropos/internal/onnxrt"
)

// Preprocessing constants matching PaddleOCR inference.yml and kropp's angle.rs.
var (
	orientMean = [3]float32{0.485, 0.456, 0.406}
	orientStd  = [3]float32{0.229, 0.224, 0.225}
)

const (
	detLimitSideLen = 960.0

	textlineW          = 160
	textlineH          = 80
	textlineMaxSamples = 5
	textlineMaxSkewDeg = 45.0

	docOriPrescale = 768
	docOriResize   = 256
	docOriCrop     = 224
)

// OrientInput describes a single isolated object to orient.
type OrientInput struct {
	// Cutout is the object composited onto a neutral white background (opaque
	// NRGBA, cropped to the object's bounding box).
	Cutout *image.NRGBA
	// MaskAngle is the mask's own deskew angle in degrees (0 for discs /
	// non-rectangular shapes, |angle| <= 45 for rectangles).
	MaskAngle float64
	// UseText selects the text-line pipeline (PP-OCRv6 detector + PP-LCNet
	// 0°/180° textline vote) used for discs, non-rectangular shapes, and
	// heavily border-clipped objects. When false, the whole-image PP-LCNet
	// 0°/90°/180°/270° document-orientation classifier is used instead.
	UseText bool
	// AngleTolDeg is the inlier tolerance for text-line angle consensus
	// (default 10°).
	AngleTolDeg float64
}

// OrientResult describes the rotation to apply when cropping the object.
type OrientResult struct {
	// Angle is the deskew angle in degrees (matching segment.RotatedRect.Angle).
	// When TextDriven is true this came from detected text lines; otherwise it
	// equals MaskAngle.
	Angle float64
	// TextDriven is true when PP-OCRv6 text boxes drove Angle, meaning the
	// crop should be bounded tightly around the rotated object mask/hull at
	// Angle rather than using the mask's original minimum-area rectangle.
	TextDriven bool
	// QuarterTurns is the number of 90° clockwise turns (0..3) to apply after
	// deskewing by Angle.
	QuarterTurns int
	// Confidence is the softmax probability (doc orientation) or text-line
	// length agreement in [0, 1].
	Confidence float64
	// TextBoxes and TextInliers report text-detection counts when UseText is true.
	TextBoxes   int
	TextInliers int
}

// Orienter runs the lazy-loaded ONNX orientation models (PP-OCRv6 text detector,
// PP-LCNet textline 0°/180° classifier, and PP-LCNet document 0°/90°/180°/270°
// classifier). Each ONNX session is created on first use and reused across crops.
type Orienter struct {
	mu     sync.Mutex
	closed bool

	cfg   Config
	paths resolvedOrientPaths

	rt  *onnxrt.Runtime
	env *onnxrt.Env

	detSess    *onnxrt.Session
	detDev     string
	textSess   *onnxrt.Session
	textDev    string
	docSess    *onnxrt.Session
	docDev     string
}

// NewOrienter prepares a lazy Orienter for cfg. Sessions are opened on demand
// when Orient is called (after EnsureOrientAssets has downloaded any missing
// model files).
func NewOrienter(cfg Config) (*Orienter, error) {
	paths, err := resolveOrientPaths(cfg)
	if err != nil {
		return nil, err
	}
	return &Orienter{cfg: cfg, paths: paths}, nil
}

// Close releases all loaded orientation ONNX sessions and the environment.
func (o *Orienter) Close() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return
	}
	o.closed = true
	if o.detSess != nil {
		o.detSess.Release()
		o.detSess = nil
	}
	if o.textSess != nil {
		o.textSess.Release()
		o.textSess = nil
	}
	if o.docSess != nil {
		o.docSess.Release()
		o.docSess = nil
	}
	if o.env != nil {
		o.env.Release()
		o.env = nil
	}
}

func (o *Orienter) ensureRuntimeLocked() error {
	if o.rt != nil && o.env != nil {
		return nil
	}
	rt, err := onnxrt.Load(o.paths.runtimePath)
	if err != nil {
		return err
	}
	env, err := rt.NewEnv(onnxrt.LogError, "atropos-orient")
	if err != nil {
		return err
	}
	o.rt = rt
	o.env = env
	return nil
}

func makeOrientSessionOptions(rt *onnxrt.Runtime, device string) (*onnxrt.SessionOptions, error) {
	opts, err := rt.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	switch device {
	case "CUDA":
		if err := opts.SetGraphOptimizationLevel(onnxrt.GraphOptAll); err != nil {
			opts.Release()
			return nil, err
		}
		if err := opts.AppendCUDA(0); err != nil {
			opts.Release()
			return nil, err
		}
	case "DirectML":
		if err := opts.SetGraphOptimizationLevel(onnxrt.GraphOptBasic); err != nil {
			opts.Release()
			return nil, err
		}
		if err := opts.SetExecutionMode(onnxrt.ExecutionSequential); err != nil {
			opts.Release()
			return nil, err
		}
		if err := opts.DisableMemPattern(); err != nil {
			opts.Release()
			return nil, err
		}
		if err := opts.AppendDirectML(0); err != nil {
			opts.Release()
			return nil, err
		}
	case "CPU":
		if err := opts.SetGraphOptimizationLevel(onnxrt.GraphOptAll); err != nil {
			opts.Release()
			return nil, err
		}
		threads := min(runtime.NumCPU(), 8)
		if threads < 1 {
			threads = 1
		}
		_ = opts.SetIntraOpNumThreads(threads)
	default:
		opts.Release()
		return nil, fmt.Errorf("unsupported device %q", device)
	}
	return opts, nil
}

func (o *Orienter) loadSessionLocked(modelPath, label string) (*onnxrt.Session, string, error) {
	if err := o.ensureRuntimeLocked(); err != nil {
		return nil, "", err
	}
	devices, err := deviceOrder(o.paths.device, o.rt)
	if err != nil {
		return nil, "", err
	}
	var lastErr error
	for _, dev := range devices {
		opts, err := makeOrientSessionOptions(o.rt, dev)
		if err != nil {
			lastErr = fmt.Errorf("%s (%s): %w", label, dev, err)
			continue
		}
		sess, err := o.rt.NewSession(o.env, modelPath, opts)
		opts.Release()
		if err != nil {
			lastErr = fmt.Errorf("%s (%s): %w", label, dev, err)
			continue
		}
		return sess, dev, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no ONNX Runtime execution provider available")
	}
	return nil, "", lastErr
}

func (o *Orienter) rebuildCPUSessionLocked(modelPath string) (*onnxrt.Session, error) {
	opts, err := makeOrientSessionOptions(o.rt, "CPU")
	if err != nil {
		return nil, err
	}
	defer opts.Release()
	return o.rt.NewSession(o.env, modelPath, opts)
}

func (o *Orienter) canFallbackCPU() bool {
	return o.paths.device == "" || o.paths.device == "auto"
}

// Orient estimates the deskew angle and 90° clockwise quarter-turns required
// to make an isolated object upright.
func (o *Orienter) Orient(ctx context.Context, in OrientInput, progress func(Progress)) (OrientResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if in.Cutout == nil || in.Cutout.Bounds().Empty() {
		return OrientResult{Angle: in.MaskAngle}, nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return OrientResult{}, errors.New("sam3: orienter is closed")
	}

	emit := func(stage string) {
		if progress != nil {
			progress(Progress{Stage: stage})
		}
	}

	white := compositeOverWhite(in.Cutout)

	if in.UseText {
		if err := ctx.Err(); err != nil {
			return OrientResult{}, err
		}
		if o.detSess == nil {
			emit("Loading text detector…")
			s, dev, err := o.loadSessionLocked(o.paths.detPath, "text detector")
			if err != nil {
				return OrientResult{}, err
			}
			o.detSess = s
			o.detDev = dev
		}
		emit("Detecting text orientation…")
		boxes, err := o.detectTextBoxesLocked(ctx, white)
		if err != nil && ctx.Err() == nil && o.detDev != "CPU" && o.canFallbackCPU() {
			if cpuSess, rbErr := o.rebuildCPUSessionLocked(o.paths.detPath); rbErr == nil {
				o.detSess.Release()
				o.detSess = cpuSess
				o.detDev = "CPU"
				boxes, err = o.detectTextBoxesLocked(ctx, white)
			}
		}
		if err != nil {
			return OrientResult{}, fmt.Errorf("text orientation detection: %w", err)
		}
		tol := in.AngleTolDeg
		if tol <= 0 {
			tol = 10.0
		}
		est, ok := RobustTextAngle(boxes, tol)
		if !ok {
			return OrientResult{Angle: in.MaskAngle}, nil
		}

		turns := 0
		if err := ctx.Err(); err != nil {
			return OrientResult{}, err
		}
		if o.textSess == nil {
			emit("Loading textline classifier…")
			s, dev, err := o.loadSessionLocked(o.paths.textlinePath, "textline orientation")
			if err != nil {
				return OrientResult{}, err
			}
			o.textSess = s
			o.textDev = dev
		}
		emit("Checking upright orientation…")
		flipped, voted, err := o.voteFlipLocked(ctx, white, boxes, est.Degrees)
		if err != nil && ctx.Err() == nil && o.textDev != "CPU" && o.canFallbackCPU() {
			if cpuSess, rbErr := o.rebuildCPUSessionLocked(o.paths.textlinePath); rbErr == nil {
				o.textSess.Release()
				o.textSess = cpuSess
				o.textDev = "CPU"
				flipped, voted, err = o.voteFlipLocked(ctx, white, boxes, est.Degrees)
			}
		}
		if err != nil {
			return OrientResult{}, fmt.Errorf("textline orientation vote: %w", err)
		}
		if voted && flipped {
			turns = 2
		}
		return OrientResult{
			Angle:        est.Degrees,
			TextDriven:   true,
			QuarterTurns: turns,
			Confidence:   est.Agreement,
			TextBoxes:    len(boxes),
			TextInliers:  est.Inliers,
		}, nil
	}

	// Rectangular crop: classify 0° / 90° / 180° / 270° on the deskewed cutout.
	if err := ctx.Err(); err != nil {
		return OrientResult{}, err
	}
	if o.docSess == nil {
		emit("Loading document orientation model…")
		s, dev, err := o.loadSessionLocked(o.paths.docPath, "document orientation")
		if err != nil {
			return OrientResult{}, err
		}
		o.docSess = s
		o.docDev = dev
	}
	emit("Detecting document orientation…")
	turns, conf, err := o.classifyDocLocked(ctx, white, in.MaskAngle)
	if err != nil && ctx.Err() == nil && o.docDev != "CPU" && o.canFallbackCPU() {
		if cpuSess, rbErr := o.rebuildCPUSessionLocked(o.paths.docPath); rbErr == nil {
			o.docSess.Release()
			o.docSess = cpuSess
			o.docDev = "CPU"
			turns, conf, err = o.classifyDocLocked(ctx, white, in.MaskAngle)
		}
	}
	if err != nil {
		return OrientResult{}, fmt.Errorf("document orientation: %w", err)
	}
	return OrientResult{
		Angle:        in.MaskAngle,
		TextDriven:   false,
		QuarterTurns: turns,
		Confidence:   conf,
	}, nil
}

func firstInputName(s *onnxrt.Session, fallback string) string {
	if names := s.InputNames(); len(names) > 0 && names[0] != "" {
		return names[0]
	}
	return fallback
}

func (o *Orienter) detectTextBoxesLocked(ctx context.Context, white *image.NRGBA) ([]TextBox, error) {
	b := white.Bounds()
	cropW, cropH := b.Dx(), b.Dy()
	input, inW, inH := preprocessDBNet(white)

	tensor, err := o.rt.NewFloat32Tensor([]int64{1, 3, int64(inH), int64(inW)}, input)
	if err != nil {
		return nil, err
	}
	defer tensor.Release()

	outs, err := o.detSess.Run(ctx, map[string]*onnxrt.Value{firstInputName(o.detSess, "x"): tensor}, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		for _, v := range outs {
			v.Release()
		}
	}()
	if len(outs) == 0 {
		return nil, errors.New("text detector returned no outputs")
	}
	prob, shape, err := outs[0].ToFloat32()
	if err != nil {
		return nil, err
	}
	if len(shape) < 2 {
		return nil, fmt.Errorf("unexpected text detector output shape %v", shape)
	}
	pw := int(shape[len(shape)-1])
	ph := int(shape[len(shape)-2])
	return dbPostProcess(prob, pw, ph, cropW, cropH), nil
}

func (o *Orienter) voteFlipLocked(ctx context.Context, white *image.NRGBA, boxes []TextBox, angleDeg float64) (flipped, voted bool, err error) {
	if len(boxes) == 0 {
		return false, false, nil
	}
	upright, flips := 0, 0
	for _, idx := range sampleTextBoxIndices(boxes) {
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		// Deskewing by angleDeg maps a line's orientation `a` to `a - angleDeg`.
		// Exclude near-vertical lines that a 0°/180° classifier cannot judge.
		if orientationDist(boxes[idx].Angle-angleDeg, 0) > textlineMaxSkewDeg {
			continue
		}
		line := deskewLineCrop(white, boxes[idx].Corners, angleDeg)
		if line == nil {
			continue
		}
		isFlipped, _, err := o.classifyTextlineLocked(ctx, line)
		if err != nil {
			return false, false, err
		}
		if isFlipped {
			flips++
		} else {
			upright++
		}
	}
	if upright == 0 && flips == 0 {
		return false, false, nil
	}
	return flips > upright, true, nil
}

func (o *Orienter) classifyTextlineLocked(ctx context.Context, line *image.NRGBA) (isFlipped bool, conf float64, err error) {
	resized := resizeNRGBA(line, textlineW, textlineH)
	data := normalizeRGBNCHW(resized)
	tensor, err := o.rt.NewFloat32Tensor([]int64{1, 3, textlineH, textlineW}, data)
	if err != nil {
		return false, 0, err
	}
	defer tensor.Release()

	outs, err := o.textSess.Run(ctx, map[string]*onnxrt.Value{firstInputName(o.textSess, "x"): tensor}, nil)
	if err != nil {
		return false, 0, err
	}
	defer func() {
		for _, v := range outs {
			v.Release()
		}
	}()
	if len(outs) == 0 {
		return false, 0, errors.New("textline classifier returned no outputs")
	}
	scores, _, err := outs[0].ToFloat32()
	if err != nil {
		return false, 0, err
	}
	if len(scores) < 2 {
		return false, 0, fmt.Errorf("textline classifier returned %d logits, want 2", len(scores))
	}
	p0, p1 := softmax2(scores[0], scores[1])
	return p1 > p0, math.Max(p0, p1), nil
}

func (o *Orienter) classifyDocLocked(ctx context.Context, white *image.NRGBA, angleDeg float64) (turns int, conf float64, err error) {
	b := white.Bounds()
	w, h := b.Dx(), b.Dy()
	small := white
	if long := max(w, h); long > docOriPrescale {
		s := float64(docOriPrescale) / float64(long)
		sw := max(1, int(math.Round(float64(w)*s)))
		sh := max(1, int(math.Round(float64(h)*s)))
		small = resizeNRGBA(white, sw, sh)
	}
	desk := small
	if math.Abs(angleDeg) >= 1e-4 {
		desk = rotateAboutCenterNoCropWhite(small, angleDeg)
	}
	inputImg := resizeShortCenterCrop(desk, docOriResize, docOriCrop)
	data := normalizeRGBNCHW(inputImg)

	tensor, err := o.rt.NewFloat32Tensor([]int64{1, 3, docOriCrop, docOriCrop}, data)
	if err != nil {
		return 0, 0, err
	}
	defer tensor.Release()

	outs, err := o.docSess.Run(ctx, map[string]*onnxrt.Value{firstInputName(o.docSess, "x"): tensor}, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		for _, v := range outs {
			v.Release()
		}
	}()
	if len(outs) == 0 {
		return 0, 0, errors.New("document orientation classifier returned no outputs")
	}
	scores, _, err := outs[0].ToFloat32()
	if err != nil {
		return 0, 0, err
	}
	if len(scores) < 4 {
		return 0, 0, fmt.Errorf("document orientation classifier returned %d logits, want 4", len(scores))
	}
	probs := softmax4([4]float32{scores[0], scores[1], scores[2], scores[3]})
	bestCls := 0
	bestProb := probs[0]
	for i := 1; i < 4; i++ {
		if probs[i] > bestProb {
			bestProb = probs[i]
			bestCls = i
		}
	}
	// Classes: 0=0°, 1=90°, 2=180°, 3=270° clockwise rotation of input.
	// Correcting a cls*90° CW input needs (4 - cls) % 4 CW quarter-turns.
	return (4 - bestCls) % 4, bestProb, nil
}

// compositeOverWhite flattens any alpha transparency onto solid white.
func compositeOverWhite(src *image.NRGBA) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sRow := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*4
		dRow := y * out.Stride
		for x := 0; x < w; x++ {
			si := sRow + x*4
			di := dRow + x*4
			a := src.Pix[si+3]
			if a == 255 {
				out.Pix[di] = src.Pix[si]
				out.Pix[di+1] = src.Pix[si+1]
				out.Pix[di+2] = src.Pix[si+2]
				out.Pix[di+3] = 255
			} else if a == 0 {
				out.Pix[di] = 255
				out.Pix[di+1] = 255
				out.Pix[di+2] = 255
				out.Pix[di+3] = 255
			} else {
				fa := float64(a) / 255.0
				inv := 255.0 * (1.0 - fa)
				out.Pix[di] = uint8(math.Round(float64(src.Pix[si])*fa + inv))
				out.Pix[di+1] = uint8(math.Round(float64(src.Pix[si+1])*fa + inv))
				out.Pix[di+2] = uint8(math.Round(float64(src.Pix[si+2])*fa + inv))
				out.Pix[di+3] = 255
			}
		}
	}
	return out
}

// preprocessDBNet resizes white to at most detLimitSideLen on its longest side
// (each side rounded to a multiple of 32) and produces an ImageNet-normalized
// BGR CHW tensor matching PaddleOCR DetResizeForTest.
func preprocessDBNet(white *image.NRGBA) ([]float32, int, int) {
	b := white.Bounds()
	w0, h0 := b.Dx(), b.Dy()
	maxSide := float64(max(w0, h0))
	ratio := 1.0
	if maxSide > detLimitSideLen {
		ratio = detLimitSideLen / maxSide
	}
	round32 := func(v float64) int {
		r := int(math.Round(v/32.0)) * 32
		if r < 32 {
			r = 32
		}
		return r
	}
	rw := round32(float64(w0) * ratio)
	rh := round32(float64(h0) * ratio)
	resized := resizeNRGBA(white, rw, rh)

	plane := rw * rh
	data := make([]float32, 3*plane)
	const inv255 = float32(1.0 / 255.0)
	for y := 0; y < rh; y++ {
		sRow := y * resized.Stride
		dRow := y * rw
		for x := 0; x < rw; x++ {
			off := sRow + x*4
			r := float32(resized.Pix[off]) * inv255
			g := float32(resized.Pix[off+1]) * inv255
			bl := float32(resized.Pix[off+2]) * inv255
			idx := dRow + x
			// BGR channel order with ImageNet mean/std indexed in that order.
			data[idx] = (bl - orientMean[0]) / orientStd[0]
			data[plane+idx] = (g - orientMean[1]) / orientStd[1]
			data[2*plane+idx] = (r - orientMean[2]) / orientStd[2]
		}
	}
	return data, rw, rh
}

// normalizeRGBNCHW produces an ImageNet-normalized RGB CHW tensor.
func normalizeRGBNCHW(img *image.NRGBA) []float32 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	plane := w * h
	data := make([]float32, 3*plane)
	const inv255 = float32(1.0 / 255.0)
	for y := 0; y < h; y++ {
		sRow := (b.Min.Y+y-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
		dRow := y * w
		for x := 0; x < w; x++ {
			off := sRow + x*4
			r := float32(img.Pix[off]) * inv255
			g := float32(img.Pix[off+1]) * inv255
			bl := float32(img.Pix[off+2]) * inv255
			idx := dRow + x
			data[idx] = (r - orientMean[0]) / orientStd[0]
			data[plane+idx] = (g - orientMean[1]) / orientStd[1]
			data[2*plane+idx] = (bl - orientMean[2]) / orientStd[2]
		}
	}
	return data
}

// sampleTextBoxIndices selects up to textlineMaxSamples representative indices
// spanning the length range: two longest, median, and two shortest (deduped).
func sampleTextBoxIndices(boxes []TextBox) []int {
	n := len(boxes)
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return boxes[order[i]].Length > boxes[order[j]].Length
	})
	if n <= textlineMaxSamples {
		return order
	}
	picks := [textlineMaxSamples]int{0, 1, n / 2, n - 2, n - 1}
	seen := make(map[int]bool, textlineMaxSamples)
	out := make([]int, 0, textlineMaxSamples)
	for _, p := range picks {
		idx := order[p]
		if !seen[idx] {
			seen[idx] = true
			out = append(out, idx)
		}
	}
	return out
}

// sampleBilinearWhite samples src at continuous pixel-center coordinates (fx, fy),
// returning white (255, 255, 255) outside the image bounds.
func sampleBilinearWhite(src *image.NRGBA, fx, fy float64) (r, g, bl uint8) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if fx < -0.5 || fy < -0.5 || fx > float64(w)-0.5 || fy > float64(h)-0.5 {
		return 255, 255, 255
	}
	x0 := int(math.Floor(fx))
	y0 := int(math.Floor(fy))
	ax := fx - float64(x0)
	ay := fy - float64(y0)

	pix := func(x, y int) (float64, float64, float64) {
		if x < 0 || y < 0 || x >= w || y >= h {
			return 255, 255, 255
		}
		off := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X+x-src.Rect.Min.X)*4
		return float64(src.Pix[off]), float64(src.Pix[off+1]), float64(src.Pix[off+2])
	}
	r00, g00, b00 := pix(x0, y0)
	r10, g10, b10 := pix(x0+1, y0)
	r01, g01, b01 := pix(x0, y0+1)
	r11, g11, b11 := pix(x0+1, y0+1)

	interp := func(v00, v10, v01, v11 float64) uint8 {
		top := v00 + (v10-v00)*ax
		bot := v01 + (v11-v01)*ax
		iv := int(math.Round(top + (bot-top)*ay))
		if iv < 0 {
			return 0
		}
		if iv > 255 {
			return 255
		}
		return uint8(iv)
	}
	return interp(r00, r10, r01, r11), interp(g00, g10, g01, g11), interp(b00, b10, b01, b11)
}

// deskewLineCrop warps one detected text box into an upright horizontal crop
// using the same deskew rotation (theta = -angleDeg) the final output receives.
func deskewLineCrop(white *image.NRGBA, corners [4]orientPoint, angleDeg float64) *image.NRGBA {
	theta := -angleDeg * math.Pi / 180.0
	sinT, cosT := math.Sin(theta), math.Cos(theta)

	minX, maxX := math.Inf(1), math.Inf(-1)
	minY, maxY := math.Inf(1), math.Inf(-1)
	for _, c := range corners {
		rx := c.X*cosT - c.Y*sinT
		ry := c.X*sinT + c.Y*cosT
		if rx < minX {
			minX = rx
		}
		if rx > maxX {
			maxX = rx
		}
		if ry < minY {
			minY = ry
		}
		if ry > maxY {
			maxY = ry
		}
	}
	newW := max(1, int(math.Round(maxX-minX)))
	newH := max(1, int(math.Round(maxY-minY)))
	if newW < 2 || newH < 2 {
		return nil
	}

	// Inverse rotation by -theta = +angleDeg.
	rad := angleDeg * math.Pi / 180.0
	sinR, cosR := math.Sin(rad), math.Cos(rad)

	out := image.NewNRGBA(image.Rect(0, 0, newW, newH))
	for oy := 0; oy < newH; oy++ {
		ry := float64(oy) + minY
		dRow := oy * out.Stride
		for ox := 0; ox < newW; ox++ {
			rx := float64(ox) + minX
			sx := rx*cosR - ry*sinR
			sy := rx*sinR + ry*cosR
			r, g, bl := sampleBilinearWhite(white, sx, sy)
			di := dRow + ox*4
			out.Pix[di] = r
			out.Pix[di+1] = g
			out.Pix[di+2] = bl
			out.Pix[di+3] = 255
		}
	}
	return out
}

// rotateAboutCenterNoCropWhite rotates img by theta = -angleDeg (bringing an
// object tilted by +angleDeg CW back to horizontal), expanding the canvas so
// nothing is cropped and filling corners with white.
func rotateAboutCenterNoCropWhite(img *image.NRGBA, angleDeg float64) *image.NRGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	rad := angleDeg * math.Pi / 180.0
	cosR, sinR := math.Cos(rad), math.Sin(rad)

	newW := max(1, int(math.Ceil(math.Abs(float64(w)*cosR)+math.Abs(float64(h)*sinR))))
	newH := max(1, int(math.Ceil(math.Abs(float64(w)*sinR)+math.Abs(float64(h)*cosR))))
	cx, cy := float64(w)/2.0, float64(h)/2.0
	ncx, ncy := float64(newW)/2.0, float64(newH)/2.0

	out := image.NewNRGBA(image.Rect(0, 0, newW, newH))
	for oy := 0; oy < newH; oy++ {
		v := float64(oy) + 0.5 - ncy
		dRow := oy * out.Stride
		for ox := 0; ox < newW; ox++ {
			u := float64(ox) + 0.5 - ncx
			sx := cx + u*cosR - v*sinR - 0.5
			sy := cy + u*sinR + v*cosR - 0.5
			r, g, bl := sampleBilinearWhite(img, sx, sy)
			di := dRow + ox*4
			out.Pix[di] = r
			out.Pix[di+1] = g
			out.Pix[di+2] = bl
			out.Pix[di+3] = 255
		}
	}
	return out
}

// resizeShortCenterCrop resizes img so its shorter side equals short (preserving
// aspect ratio), then center-crops a crop×crop square.
func resizeShortCenterCrop(img *image.NRGBA, short, crop int) *image.NRGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	scale := float64(short) / float64(max(1, min(w, h)))
	rw := max(crop, int(math.Round(float64(w)*scale)))
	rh := max(crop, int(math.Round(float64(h)*scale)))
	resized := resizeNRGBA(img, rw, rh)
	x0 := (rw - crop) / 2
	y0 := (rh - crop) / 2
	out := image.NewNRGBA(image.Rect(0, 0, crop, crop))
	for y := 0; y < crop; y++ {
		sRow := (y0+y)*resized.Stride + x0*4
		dRow := y * out.Stride
		copy(out.Pix[dRow:dRow+crop*4], resized.Pix[sRow:sRow+crop*4])
	}
	return out
}

func softmax2(a, b float32) (float64, float64) {
	m := math.Max(float64(a), float64(b))
	ea := math.Exp(float64(a) - m)
	eb := math.Exp(float64(b) - m)
	s := ea + eb
	return ea / s, eb / s
}

func softmax4(s [4]float32) [4]float64 {
	m := float64(s[0])
	for i := 1; i < 4; i++ {
		if float64(s[i]) > m {
			m = float64(s[i])
		}
	}
	var e [4]float64
	sum := 0.0
	for i := 0; i < 4; i++ {
		e[i] = math.Exp(float64(s[i]) - m)
		sum += e[i]
	}
	for i := 0; i < 4; i++ {
		e[i] /= sum
	}
	return e
}

package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"time"

	"atropos/internal/appapi"
	"atropos/internal/imageops"
	"atropos/internal/sam3"
	"atropos/internal/segment"
)

// SAM3 crop mode.
//
// SAM3 mode is the fifth crop mode. SAM3Detect runs SAM3 text-prompted
// segmentation ("sam3-fg": one decoder pass per object prompt, detections
// merged by IoU, as in kropp) on the working image and returns the distinct
// objects it found. Detection is read-only: it never touches originalImage,
// currentImage, warpedImage or history. SAM3Crop then commits the deskewed
// crop of one object exactly like NormalCrop commits a rectangle: saveUndo,
// then setWorkingImage. ResetSAM3 mirrors ResetNormal.
//
// Inference runs in-process through ONNX Runtime (internal/sam3); the runtime
// and models are downloaded on first use only when the request allows it.

type (
	SAM3Status        = appapi.SAM3Status
	SAM3DeleteResult  = appapi.SAM3DeleteResult
	SAM3Progress      = appapi.SAM3Progress
	SAM3DetectRequest = appapi.SAM3DetectRequest
	SAM3DetectResult = appapi.SAM3DetectResult
	SAM3Object       = appapi.SAM3Object
	SAM3Point        = appapi.SAM3Point
	SAM3CropRequest  = appapi.SAM3CropRequest
)

// ErrSAM3AssetsMissing is returned by SAM3Detect when the runtime or models
// are not downloaded and the request does not allow downloading them.
var ErrSAM3AssetsMissing = errors.New("SAM3 models are not downloaded yet")

// ErrSAM3OrientAssetsMissing is returned when auto-rotation is requested but
// the orientation ONNX models are not downloaded and AllowDownload is false.
var ErrSAM3OrientAssetsMissing = errors.New("SAM3 auto-rotation models are not downloaded yet")

const (
	sam3DefaultConfidence = 0.5
	sam3ThumbnailSide     = 176
	sam3ThumbSourceSide   = 1600
	sam3OrientCutoutSide  = 1600
)

// sam3Engine abstracts the SAM3 runtime so tests can substitute a fake.
type sam3Engine interface {
	// Status reports asset availability and, once loaded, the device.
	Status() SAM3Status
	// SetPrecision changes the target model quantization ("q4f16", "q8", "fp16",
	// "fp32"), releasing any loaded sessions if the precision changed.
	SetPrecision(precision string)
	// Ensure downloads any missing runtime/model files.
	Ensure(ctx context.Context, progress func(stage string, done, total int64)) error
	// Detect loads the models on first use and returns raw instances whose
	// grids cover the whole of img.
	Detect(ctx context.Context, img *image.NRGBA, prompts []string, confidence float64, progress func(stage string, done, total int64)) ([]segment.Instance, error)
	// EnsureOrient downloads any missing auto-rotation ONNX models.
	EnsureOrient(ctx context.Context, progress func(stage string, done, total int64)) error
	// Orient estimates the deskew angle and 90° clockwise quarter-turns for an
	// isolated object cutout.
	Orient(ctx context.Context, in sam3.OrientInput, progress func(stage string, done, total int64)) (sam3.OrientResult, error)
	// DeleteAssets releases any loaded sessions and deletes cached SAM3 models
	// and runtime files from disk.
	DeleteAssets() (sam3.DeleteResult, error)
}

// sam3State groups SAM3 bookkeeping on App.
type sam3State struct {
	// mu protects cancel, gen and progress; they are touched from the UI
	// goroutine (CancelSAM3, SAM3Progress) while a detection runs on the
	// backend worker.
	mu       sync.Mutex
	cancel   context.CancelFunc
	gen      uint64
	progress SAM3Progress

	engine sam3Engine

	// Detection cache, owned by the backend worker. objects are in source
	// coordinates of the image they were detected on. preWarp+sourceSize let
	// the cache survive Undo/Reset back to the uncropped scan (which restores
	// a freshly allocated copy of currentImage).
	source     *image.NRGBA
	preWarp    bool
	sourceSize image.Point
	key        string
	objects    []segment.Object
	thumbs     []*image.NRGBA
	device     string
}

func (a *App) sam3EngineOrDefault() sam3Engine {
	if a.sam3.engine == nil {
		a.touchupMu.Lock()
		prec := a.sam3Precision
		a.touchupMu.Unlock()
		a.sam3.engine = newONNXSAM3Engine(a.logf, prec)
	}
	return a.sam3.engine
}

// clearSAM3Detections drops cached detections (document load/reset paths).
func (a *App) clearSAM3Detections() {
	a.sam3.source = nil
	a.sam3.preWarp = false
	a.sam3.sourceSize = image.Point{}
	a.sam3.key = ""
	a.sam3.objects = nil
	a.sam3.thumbs = nil
}

// sam3Matches reports whether cached detections still correspond to img.
func (a *App) sam3Matches(img *image.NRGBA) bool {
	if img == nil || a.sam3.source == nil {
		return false
	}
	if a.sam3.source == img {
		return true
	}
	return a.sam3.preWarp && a.warpedImage == nil && a.sam3.sourceSize == img.Bounds().Size()
}

// CancelSAM3 aborts an in-flight SAM3 download or detection. Safe to call
// from any goroutine; returns true when something was cancelled.
func (a *App) CancelSAM3() bool {
	a.sam3.mu.Lock()
	fn := a.sam3.cancel
	a.sam3.cancel = nil
	a.sam3.mu.Unlock()
	if fn != nil {
		fn()
		return true
	}
	return false
}

// SAM3Progress returns a snapshot of the running SAM3 operation. Safe to call
// from any goroutine.
func (a *App) SAM3Progress() SAM3Progress {
	a.sam3.mu.Lock()
	defer a.sam3.mu.Unlock()
	return a.sam3.progress
}

func (a *App) setSAM3Progress(gen uint64, stage string, done, total int64) {
	a.sam3.mu.Lock()
	if a.sam3.gen == gen {
		a.sam3.progress = SAM3Progress{Active: true, Stage: stage, Done: done, Total: total}
	}
	a.sam3.mu.Unlock()
}

// SAM3Status reports whether the SAM3 runtime and models are available.
func (a *App) SAM3Status() SAM3Status {
	return a.sam3EngineOrDefault().Status()
}

func normalizeSAM3Prompts(prompts []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range prompts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		k := strings.ToLower(p)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	if len(out) == 0 {
		out = append(out, defaultSAM3Prompts...)
	}
	return out
}

// defaultSAM3Prompts mirrors kropp's sam3-fg defaults.
var defaultSAM3Prompts = []string{"photo", "document", "card", "booklet", "leaflet", "disc"}

// ParseSAM3Prompts splits a comma/semicolon/newline separated prompt list.
func ParseSAM3Prompts(s string) []string {
	f := func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' }
	return normalizeSAM3Prompts(strings.FieldsFunc(s, f))
}

func (a *App) beginSAM3Op(initialStage string) (context.Context, func(), func(stage string, done, total int64)) {
	ctx, cancel := context.WithCancel(context.Background())
	a.sam3.mu.Lock()
	if a.sam3.cancel != nil {
		a.sam3.cancel()
	}
	a.sam3.gen++
	gen := a.sam3.gen
	a.sam3.cancel = cancel
	a.sam3.progress = SAM3Progress{Active: true, Stage: initialStage}
	a.sam3.mu.Unlock()
	done := func() {
		a.sam3.mu.Lock()
		if a.sam3.gen == gen {
			a.sam3.cancel = nil
			a.sam3.progress = SAM3Progress{}
		}
		a.sam3.mu.Unlock()
		cancel()
	}
	progress := func(stage string, d, t int64) { a.setSAM3Progress(gen, stage, d, t) }
	return ctx, done, progress
}

// SAM3Detect segments the working image with the given text prompts and
// returns the distinct objects found. It does not modify image state.
func (a *App) SAM3Detect(req SAM3DetectRequest) (*SAM3DetectResult, error) {
	img := a.workingImage()
	if img == nil {
		return nil, fmt.Errorf("no image loaded")
	}
	prompts := normalizeSAM3Prompts(req.Prompts)
	conf := req.Confidence
	if conf <= 0 || conf >= 1 {
		conf = sam3DefaultConfidence
	}
	engine := a.sam3EngineOrDefault()
	status := engine.Status()
	needCore := !status.Ready
	needOrient := req.AutoRotate && !status.OrientReady

	key := fmt.Sprintf("%s|%q|%.3f", status.Precision, prompts, conf)
	if a.sam3Matches(img) && a.sam3.key == key && !needOrient {
		res := a.sam3Result()
		res.Cached = true
		return res, nil
	}

	if needCore && !req.AllowDownload {
		return nil, ErrSAM3AssetsMissing
	}
	if needOrient && !req.AllowDownload {
		return nil, ErrSAM3OrientAssetsMissing
	}

	ctx, finish, progress := a.beginSAM3Op("Preparing SAM3…")
	defer finish()

	if needCore {
		if err := engine.Ensure(ctx, progress); err != nil {
			if ctx.Err() != nil {
				return nil, context.Canceled
			}
			return nil, fmt.Errorf("downloading SAM3 models: %w", err)
		}
	}
	if needOrient {
		if err := engine.EnsureOrient(ctx, progress); err != nil {
			if ctx.Err() != nil {
				return nil, context.Canceled
			}
			return nil, fmt.Errorf("downloading auto-rotation models: %w", err)
		}
	}

	if a.sam3Matches(img) && a.sam3.key == key {
		res := a.sam3Result()
		res.Cached = true
		return res, nil
	}

	start := time.Now()
	instances, err := engine.Detect(ctx, img, prompts, conf, progress)
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Canceled
		}
		return nil, fmt.Errorf("SAM3 detection failed: %w", err)
	}
	progress("Isolating objects…", 0, 0)
	b := img.Bounds()
	objects := segment.Extract(instances, b.Dx(), b.Dy(), segment.Options{})
	if ctx.Err() != nil {
		return nil, context.Canceled
	}
	a.logf("SAM3Detect: %d prompts, %d instances, %d objects in %s", len(prompts), len(instances), len(objects), time.Since(start).Round(time.Millisecond))

	a.sam3.source = img
	a.sam3.preWarp = a.warpedImage == nil
	a.sam3.sourceSize = b.Size()
	a.sam3.key = key
	a.sam3.objects = objects
	a.sam3.thumbs = buildSAM3Thumbnails(img, objects)
	a.sam3.device = engine.Status().Device
	return a.sam3Result(), nil
}

func buildSAM3Thumbnails(img *image.NRGBA, objects []segment.Object) []*image.NRGBA {
	if len(objects) == 0 {
		return nil
	}
	b := img.Bounds()
	reduced := img
	k := 1.0
	if longSide := max(b.Dx(), b.Dy()); longSide > sam3ThumbSourceSide {
		reduced = segment.Thumbnail(img, sam3ThumbSourceSide)
		k = float64(reduced.Bounds().Dx()) / float64(b.Dx())
	}
	thumbs := make([]*image.NRGBA, len(objects))
	for i, o := range objects {
		crop, _ := segment.CropRotated(reduced, o.Rect.Scale(k))
		thumbs[i] = segment.Thumbnail(crop, sam3ThumbnailSide)
	}
	return thumbs
}

func toSAM3Point(p segment.Point) SAM3Point { return SAM3Point{X: p.X, Y: p.Y} }

func (a *App) sam3Result() *SAM3DetectResult {
	objs := make([]SAM3Object, len(a.sam3.objects))
	for i, o := range a.sam3.objects {
		corners := o.Rect.Corners()
		hull := make([]SAM3Point, len(o.Hull))
		for j, p := range o.Hull {
			hull[j] = toSAM3Point(p)
		}
		w, h := o.Rect.OutputSize()
		obj := SAM3Object{
			Index:          i,
			Label:          o.Label,
			Labels:         append([]string(nil), o.Labels...),
			Score:          o.Score,
			Hull:           hull,
			Angle:          o.Rect.Angle,
			Width:          w,
			Height:         h,
			NonRectangular: o.IsNonRectangular || o.HoleCount > 0,
		}
		for j := range corners {
			obj.Corners[j] = toSAM3Point(corners[j])
		}
		if i < len(a.sam3.thumbs) {
			obj.Thumbnail = a.sam3.thumbs[i]
		}
		objs[i] = obj
	}
	msg := "No objects found"
	switch len(objs) {
	case 0:
	case 1:
		msg = "Found 1 object"
	default:
		msg = fmt.Sprintf("Found %d objects — pick one to crop", len(objs))
	}
	return &SAM3DetectResult{Objects: objs, Message: msg, Device: a.sam3.device}
}

// sam3CropRectApply expands r by pixel margin (rectangular objects) or per-side
// percentage padding (non-rectangular / holed objects), then clips unrotated
// rectangles to bounds so no out-of-bounds fill is needed.
func sam3CropRectApply(r segment.RotatedRect, useNonRect bool, marginPx int, nonRectPct float64, bounds image.Rectangle) (segment.RotatedRect, error) {
	if useNonRect {
		if math.IsNaN(nonRectPct) || math.IsInf(nonRectPct, 0) {
			nonRectPct = 0
		}
		if nonRectPct < 0 {
			nonRectPct = 0
		} else if nonRectPct > 15 {
			nonRectPct = 15
		}
		r = r.ExpandPercent(nonRectPct)
	} else {
		r = r.Expand(float64(marginPx))
	}
	if r.Angle != 0 {
		return r, nil
	}
	x0 := math.Max(float64(bounds.Min.X), math.Round(r.Center.X-r.Width/2))
	y0 := math.Max(float64(bounds.Min.Y), math.Round(r.Center.Y-r.Height/2))
	x1 := math.Min(float64(bounds.Max.X), math.Round(r.Center.X+r.Width/2))
	y1 := math.Min(float64(bounds.Max.Y), math.Round(r.Center.Y+r.Height/2))
	if x1-x0 < 1 || y1-y0 < 1 {
		return r, fmt.Errorf("crop region is empty")
	}
	return segment.RotatedRect{
		Center: segment.Point{X: (x0 + x1) / 2, Y: (y0 + y1) / 2},
		Width:  x1 - x0,
		Height: y1 - y0,
	}, nil
}

// SAM3Crop commits the deskewed crop of a detected object.
func (a *App) SAM3Crop(req SAM3CropRequest) (*ProcessResult, error) {
	a.logf("SAM3Crop: index=%d margin=%d nonRectMarginPct=%.1f autoRotate=%v", req.Index, req.Margin, req.NonRectMarginPct, req.AutoRotate)
	a.cancelTouchup()
	img := a.workingImage()
	if img == nil {
		return nil, fmt.Errorf("no image loaded")
	}
	if !a.sam3Matches(img) {
		return nil, fmt.Errorf("the detected objects no longer match the image; run Detect again")
	}
	if req.Index < 0 || req.Index >= len(a.sam3.objects) {
		return nil, fmt.Errorf("no detected object %d", req.Index+1)
	}
	obj := a.sam3.objects[req.Index]
	useNonRectMargin := obj.IsNonRectangular || obj.HoleCount > 0

	var (
		rect         segment.RotatedRect
		quarterTurns int
		textDriven   bool
		err          error
	)

	if req.AutoRotate {
		engine := a.sam3EngineOrDefault()
		status := engine.Status()
		if !status.OrientReady && !req.AllowDownload {
			return nil, ErrSAM3OrientAssetsMissing
		}
		ctx, finish, progress := a.beginSAM3Op("Auto-rotating object…")
		defer finish()

		if !status.OrientReady {
			if err := engine.EnsureOrient(ctx, progress); err != nil {
				if ctx.Err() != nil {
					return nil, context.Canceled
				}
				return nil, fmt.Errorf("downloading auto-rotation models: %w", err)
			}
		}

		cutout := obj.Mask.CutoutOnWhite(img, obj.Bounds, sam3OrientCutoutSide)
		useText := obj.IsNonRectangular || obj.ClippedSides >= 2
		ores, oerr := engine.Orient(ctx, sam3.OrientInput{
			Cutout:    cutout,
			MaskAngle: obj.Rect.Angle,
			UseText:   useText,
		}, progress)
		if oerr != nil {
			if ctx.Err() != nil {
				return nil, context.Canceled
			}
			return nil, fmt.Errorf("auto-rotation failed: %w", oerr)
		}
		if ctx.Err() != nil {
			return nil, context.Canceled
		}
		a.logf("SAM3Crop orient: useText=%v textDriven=%v angle=%.2f turns=%d boxes=%d inliers=%d conf=%.2f",
			useText, ores.TextDriven, ores.Angle, ores.QuarterTurns, ores.TextBoxes, ores.TextInliers, ores.Confidence)

		textDriven = ores.TextDriven
		quarterTurns = ((ores.QuarterTurns % 4) + 4) % 4
		baseRect := obj.Rect
		if textDriven {
			baseRect = segment.RectAt(obj.Hull, ores.Angle)
		}
		rect, err = sam3CropRectApply(baseRect, useNonRectMargin, req.Margin, req.NonRectMarginPct, img.Bounds())
	} else {
		rect, err = sam3CropRectApply(obj.Rect, useNonRectMargin, req.Margin, req.NonRectMarginPct, img.Bounds())
	}
	if err != nil {
		return nil, err
	}

	out, oob := segment.CropRotated(img, rect)
	if a.warpFillMode != "clamp" {
		out = a.applyWarpFill(out, oob)
	}
	if quarterTurns != 0 {
		out = imageops.RotateQuarterTurns(out, quarterTurns)
	}

	descreenReset := a.descreenResultImage != nil
	a.saveUndo()
	a.setWorkingImage(out)
	a.cropSkipped = false

	preview, err := a.imagePreviewURL(a.warpedImage)
	if err != nil {
		return nil, err
	}
	b := a.warpedImage.Bounds()
	label := obj.Label
	if label == "" {
		label = "object"
	}
	msg := fmt.Sprintf("Cropped %s %d to %d×%d", label, req.Index+1, b.Dx(), b.Dy())
	var notes []string
	if textDriven {
		notes = append(notes, fmt.Sprintf("text %.1f°", rect.Angle))
	} else if math.Abs(rect.Angle) >= 0.05 {
		notes = append(notes, fmt.Sprintf("deskewed %.1f°", rect.Angle))
	}
	if quarterTurns != 0 {
		notes = append(notes, fmt.Sprintf("rotated %d° CW", quarterTurns*90))
	}
	if len(notes) > 0 {
		msg += " (" + strings.Join(notes, ", ") + ")"
	}
	return &ProcessResult{
		Preview:       preview,
		Width:         b.Dx(),
		Height:        b.Dy(),
		Message:       msg,
		DescreenReset: descreenReset,
	}, nil
}

// ResetSAM3 clears warpedImage so that GetCleanPreview returns currentImage —
// consistent with ResetNormal / ResetCorners / ClearLines / ResetDisc. The
// detection cache is kept (it is keyed by image pointer), so returning to the
// uncropped scan can reuse it instantly.
func (a *App) ResetSAM3() (*ProcessResult, error) {
	a.cancelTouchup()
	a.CancelSAM3()
	a.redoStack = nil
	a.undoStack = nil
	a.logf("ResetSAM3")
	descreenReset := a.descreenResultImage != nil
	a.levelsBaseImage = nil
	a.levelsSelection = adjustmentSelectionKey{}
	a.descreenBaseImage = nil
	a.descreenResultImage = nil
	a.descreenSelection = adjustmentSelectionKey{}
	a.warpedImage = nil
	a.cropSkipped = false
	a.restorePreWarpCurrentImage()
	img := a.workingImage()
	if img == nil {
		return nil, fmt.Errorf("no image loaded")
	}
	preview, err := a.imagePreviewURL(img)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	return &ProcessResult{
		Preview:       preview,
		Width:         b.Dx(),
		Height:        b.Dy(),
		Message:       "SAM3 crop reset",
		DescreenReset: descreenReset,
	}, nil
}

func formatSAM3BytesApprox(n int64) string {
	if n <= 0 {
		return "0 MB"
	}
	mb := float64(n) / (1 << 20)
	if mb >= 1024 {
		return fmt.Sprintf("~%.1f GB", mb/1024)
	}
	if mb >= 1 {
		return fmt.Sprintf("~%.0f MB", mb)
	}
	kb := float64(n) / 1024
	if kb >= 1 {
		return fmt.Sprintf("~%.0f KB", kb)
	}
	return fmt.Sprintf("%d B", n)
}

// DeleteSAM3Models cancels any in-flight SAM3 work, unloads loaded sessions,
// clears cached detections, and deletes locally cached SAM3 models and runtime
// libraries from disk.
func (a *App) DeleteSAM3Models() (*SAM3DeleteResult, error) {
	a.CancelSAM3()
	a.clearSAM3Detections()
	a.sam3.device = ""
	res, err := a.sam3EngineOrDefault().DeleteAssets()
	out := &SAM3DeleteResult{
		RemovedBytes:   res.RemovedBytes,
		RemainingBytes: res.RemainingBytes,
		RuntimeLocked:  res.RuntimeLocked,
	}
	if err != nil {
		return out, err
	}
	switch {
	case res.RuntimeLocked && res.RemovedBytes > 0:
		out.Message = fmt.Sprintf("Deleted cached SAM3 models (%s). Loaded runtime libraries (%s) remain locked until Atropos restarts.", formatSAM3BytesApprox(res.RemovedBytes), formatSAM3BytesApprox(res.RemainingBytes))
	case res.RuntimeLocked:
		out.Message = fmt.Sprintf("Loaded ONNX Runtime libraries (%s) are in use — restart Atropos and delete again to remove them.", formatSAM3BytesApprox(res.RemainingBytes))
	case res.RemovedBytes > 0:
		out.Message = fmt.Sprintf("Deleted cached SAM3 models (%s)", formatSAM3BytesApprox(res.RemovedBytes))
	default:
		out.Message = "No cached SAM3 models found"
	}
	a.logf("DeleteSAM3Models: removed=%d remaining=%d locked=%v", res.RemovedBytes, res.RemainingBytes, res.RuntimeLocked)
	return out, nil
}

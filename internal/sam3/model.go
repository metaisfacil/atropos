package sam3

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"atropos/internal/onnxrt"
)

// DetectOptions tunes Model.Detect.
type DetectOptions struct {
	// Prompts are the object text prompts; empty selects DefaultPrompts.
	Prompts []string
	// Confidence is the minimum detection score in (0, 1); <= 0 selects 0.5.
	Confidence float64
}

// Mask is a decoder mask-logit grid covering the whole source image (the vision
// encoder stretches the source to 1008×1008, so grid x maps to imgX*W/imgW and
// y to imgY*H/imgH). Logit > 0 indicates foreground.
type Mask struct {
	W, H   int
	Logits []float32 // row-major, len W*H
}

// Detection is a single mask/box hypothesis returned by SAM3.
type Detection struct {
	Prompt string
	Score  float64    // sigmoid(logit) * sigmoid(presence)
	Box    [4]float64 // normalized xyxy in [0, 1] relative to source image
	Mask   Mask
}

type cachedText struct {
	features *onnxrt.Value
	mask     *onnxrt.Value
}

// Model holds the loaded SAM3 ONNX Runtime sessions and CLIP tokenizer.
// Calls to Detect are serialized internally.
type Model struct {
	mu     sync.Mutex
	closed bool

	cfg   Config
	paths resolvedPaths

	rt      *onnxrt.Runtime
	env     *onnxrt.Env
	vision  *onnxrt.Session
	text    *onnxrt.Session
	decoder *onnxrt.Session
	tok        *Tokenizer
	device     string
	deviceAtom atomic.Pointer[string]
	usable     atomic.Bool

	textCache map[string]cachedText
}

// Load initializes the ONNX Runtime sessions and tokenizer for cfg.
// Assets must already exist on disk (call EnsureAssets first).
// With Device "auto", CUDA -> DirectML -> CPU are tried in order.
func Load(ctx context.Context, cfg Config, progress func(Progress)) (*Model, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	paths, err := resolvePaths(cfg)
	if err != nil {
		return nil, err
	}
	if st := CheckAssets(cfg); !st.Ready {
		return nil, fmt.Errorf("SAM3 assets missing (%s); download assets before loading", strings.Join(st.Missing, ", "))
	}

	emit := func(stage string) {
		if progress != nil {
			progress(Progress{Stage: stage})
		}
	}

	emit("Loading SAM3 tokenizer…")
	tok, err := LoadTokenizer(paths.vocabPath, paths.mergesPath)
	if err != nil {
		return nil, err
	}

	emit("Loading ONNX Runtime…")
	rt, err := onnxrt.Load(paths.runtimePath)
	if err != nil {
		return nil, err
	}
	env, err := rt.NewEnv(onnxrt.LogError, "atropos-sam3")
	if err != nil {
		return nil, err
	}

	m := &Model{
		cfg:       cfg,
		paths:     paths,
		rt:        rt,
		env:       env,
		tok:       tok,
		textCache: make(map[string]cachedText),
	}

	devices, err := deviceOrder(paths.device, rt)
	if err != nil {
		env.Release()
		return nil, err
	}

	var lastErr error
	for _, dev := range devices {
		if err := ctx.Err(); err != nil {
			m.Close()
			return nil, err
		}
		emit(fmt.Sprintf("Loading SAM3 models (%s)…", dev))
		if err := m.buildSessions(dev); err != nil {
			lastErr = fmt.Errorf("%s: %w", dev, err)
			continue
		}
		return m, nil
	}
	m.Close()
	if lastErr == nil {
		lastErr = errors.New("no ONNX Runtime execution provider available")
	}
	return nil, fmt.Errorf("failed to initialize SAM3 on any device: %w", lastErr)
}

func deviceOrder(pref string, rt *onnxrt.Runtime) ([]string, error) {
	switch strings.ToLower(strings.TrimSpace(pref)) {
	case "", "auto":
		var out []string
		if rt.HasCUDA() {
			out = append(out, "CUDA")
		}
		if rt.HasDirectML() {
			out = append(out, "DirectML")
		}
		out = append(out, "CPU")
		return out, nil
	case "cuda":
		if !rt.HasCUDA() {
			return nil, fmt.Errorf("CUDA execution provider is not exported by %s", rt.Path())
		}
		return []string{"CUDA"}, nil
	case "dml", "directml":
		if !rt.HasDirectML() {
			return nil, fmt.Errorf("DirectML execution provider is not exported by %s", rt.Path())
		}
		return []string{"DirectML"}, nil
	case "cpu":
		return []string{"CPU"}, nil
	default:
		return nil, fmt.Errorf("unknown SAM3 device %q (want auto, cuda, dml, or cpu)", pref)
	}
}

func (m *Model) makeSessionOptions(device string) (*onnxrt.SessionOptions, error) {
	opts, err := m.rt.NewSessionOptions()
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
		// DirectML requires sequential execution and disabled memory pattern.
		// Basic graph optimization avoids extended CPU/CUDA layout fusions that
		// can trigger DXGI_ERROR_DEVICE_HUNG (0x887A0006) on quantized graphs.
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

func (m *Model) releaseSessionsLocked() {
	m.usable.Store(false)
	m.setDeviceLocked("")
	m.clearTextCacheLocked()
	if m.vision != nil {
		m.vision.Release()
		m.vision = nil
	}
	if m.text != nil {
		m.text.Release()
		m.text = nil
	}
	if m.decoder != nil {
		m.decoder.Release()
		m.decoder = nil
	}
}

func (m *Model) clearTextCacheLocked() {
	for k, c := range m.textCache {
		c.features.Release()
		c.mask.Release()
		delete(m.textCache, k)
	}
}

func (m *Model) createSession(modelPath, device string) (*onnxrt.Session, error) {
	opts, err := m.makeSessionOptions(device)
	if err != nil {
		return nil, err
	}
	defer opts.Release()
	return m.rt.NewSession(m.env, modelPath, opts)
}

func (m *Model) buildSessions(device string) error {
	m.releaseSessionsLocked()

	// Create a fresh SessionOptions per session; execution providers such as
	// DirectML attach per-session provider state that must not be shared.
	vis, err := m.createSession(m.paths.visionPath, device)
	if err != nil {
		return fmt.Errorf("vision encoder: %w", err)
	}
	txt, err := m.createSession(m.paths.textPath, device)
	if err != nil {
		vis.Release()
		return fmt.Errorf("text encoder: %w", err)
	}
	dec, err := m.createSession(m.paths.decoderPath, device)
	if err != nil {
		vis.Release()
		txt.Release()
		return fmt.Errorf("mask decoder: %w", err)
	}
	m.vision = vis
	m.text = txt
	m.decoder = dec
	m.setDeviceLocked(device)
	m.usable.Store(true)
	return nil
}

func (m *Model) setDeviceLocked(device string) {
	m.device = device
	d := device
	m.deviceAtom.Store(&d)
}

// Usable reports whether the model currently holds initialized ONNX sessions.
// It is lock-free so status queries and eviction checks never block during Detect.
func (m *Model) Usable() bool {
	if m == nil {
		return false
	}
	return m.usable.Load()
}

// Device returns the active execution provider ("CUDA", "DirectML", or "CPU").
// It is lock-free so status queries never block while Detect holds m.mu.
func (m *Model) Device() string {
	if m == nil {
		return ""
	}
	if p := m.deviceAtom.Load(); p != nil {
		return *p
	}
	return ""
}

// Close releases all ONNX Runtime sessions, cached tensors, and environment.
func (m *Model) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	m.releaseSessionsLocked()
	if m.env != nil {
		m.env.Release()
		m.env = nil
	}
}

// Detect runs the vision encoder once on img, then runs the text encoder
// (cached per prompt) and mask decoder for each prompt in opts.Prompts.
// Detections with score >= Confidence are returned sorted by score descending.
//
// If inference fails on a GPU provider (CUDA/DirectML) and Device is "auto",
// sessions are rebuilt on CPU and Detect is retried once.
func (m *Model) Detect(ctx context.Context, img *image.NRGBA, opts DetectOptions, progress func(Progress)) ([]Detection, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if img == nil || img.Bounds().Empty() {
		return nil, errors.New("sam3: empty image")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("sam3: model is closed")
	}
	if m.vision == nil || m.text == nil || m.decoder == nil {
		if m.rt == nil || m.env == nil {
			return nil, errors.New("sam3: model is closed")
		}
		if rbErr := m.buildSessions("CPU"); rbErr != nil {
			return nil, fmt.Errorf("sam3: rebuilding CPU sessions: %w", rbErr)
		}
	}

	prompts := opts.Prompts
	if len(prompts) == 0 {
		prompts = DefaultPrompts
	}
	conf := opts.Confidence
	if conf <= 0 || conf >= 1 {
		conf = 0.5
	}

	dets, err := m.detectLocked(ctx, img, prompts, conf, progress)
	if err != nil && ctx.Err() == nil && m.device != "CPU" && (m.paths.device == "" || m.paths.device == "auto") {
		if progress != nil {
			progress(Progress{Stage: fmt.Sprintf("%s failed; falling back to CPU…", m.device)})
		}
		if rbErr := m.buildSessions("CPU"); rbErr == nil {
			dets, err = m.detectLocked(ctx, img, prompts, conf, progress)
		} else {
			err = fmt.Errorf("%w (CPU fallback failed: %v)", err, rbErr)
		}
	}
	if err != nil {
		return nil, err
	}
	sort.SliceStable(dets, func(i, j int) bool { return dets[i].Score > dets[j].Score })
	return dets, nil
}

func (m *Model) detectLocked(ctx context.Context, img *image.NRGBA, prompts []string, conf float64, progress func(Progress)) ([]Detection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	emit := func(stage string, done, total int64) {
		if progress != nil {
			progress(Progress{Stage: stage, Done: done, Total: total})
		}
	}

	emit("Preprocessing image…", 0, 0)
	pixels := preprocessImage(img, sam3ImageSize, sam3ImageSize)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	imgTensor, err := m.rt.NewFloat32Tensor([]int64{1, 3, sam3ImageSize, sam3ImageSize}, pixels)
	if err != nil {
		return nil, fmt.Errorf("create image tensor: %w", err)
	}
	defer imgTensor.Release()

	emit(fmt.Sprintf("Encoding image (%s)…", m.device), 0, 0)
	visInName := "images"
	if names := m.vision.InputNames(); len(names) > 0 {
		visInName = names[0]
	}
	fpn, err := m.vision.Run(ctx, map[string]*onnxrt.Value{visInName: imgTensor}, nil)
	if err != nil {
		return nil, fmt.Errorf("vision encoder: %w", err)
	}
	defer func() {
		for _, v := range fpn {
			v.Release()
		}
	}()
	if len(fpn) < 4 {
		return nil, fmt.Errorf("vision encoder returned %d outputs, want at least 4", len(fpn))
	}

	// Dummy box inputs (no geometry prompt): boxes=[1,1,4] zeros, labels=[1,1] {-10}.
	boxTensor, err := m.rt.NewFloat32Tensor([]int64{1, 1, 4}, []float32{0, 0, 0, 0})
	if err != nil {
		return nil, fmt.Errorf("create input_boxes: %w", err)
	}
	defer boxTensor.Release()
	boxLabelsTensor, err := m.rt.NewInt64Tensor([]int64{1, 1}, []int64{-10})
	if err != nil {
		return nil, fmt.Errorf("create input_boxes_labels: %w", err)
	}
	defer boxLabelsTensor.Release()

	decInNames := m.decoder.InputNames()
	if len(decInNames) < 8 {
		return nil, fmt.Errorf("mask decoder expects %d inputs, want 8", len(decInNames))
	}

	var all []Detection
	for pi, prompt := range prompts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		emit(fmt.Sprintf("Running prompt %q (%d/%d)…", prompt, pi+1, len(prompts)), int64(pi), int64(len(prompts)))

		txt, err := m.encodeTextLocked(ctx, prompt)
		if err != nil {
			return nil, fmt.Errorf("text encoder (%q): %w", prompt, err)
		}

		decInputs := buildDecoderInputs(decInNames, fpn, txt.features, txt.mask, boxTensor, boxLabelsTensor)
		outs, err := m.decoder.Run(ctx, decInputs, nil)
		if err != nil {
			return nil, fmt.Errorf("mask decoder (%q): %w", prompt, err)
		}
		dets, parseErr := parseDecoderOutputs(outs, prompt, conf)
		for _, v := range outs {
			v.Release()
		}
		if parseErr != nil {
			return nil, fmt.Errorf("postprocess (%q): %w", prompt, parseErr)
		}
		all = append(all, dets...)
	}
	emit("Finalizing masks…", int64(len(prompts)), int64(len(prompts)))
	return all, nil
}

func (m *Model) encodeTextLocked(ctx context.Context, prompt string) (cachedText, error) {
	if cached, ok := m.textCache[prompt]; ok {
		return cached, nil
	}
	ids, mask := m.tok.Encode(prompt)
	idVal, err := m.rt.NewInt64Tensor([]int64{1, clipMaxLength}, ids)
	if err != nil {
		return cachedText{}, err
	}
	defer idVal.Release()
	maskVal, err := m.rt.NewInt64Tensor([]int64{1, clipMaxLength}, mask)
	if err != nil {
		return cachedText{}, err
	}
	defer maskVal.Release()

	inNames := m.text.InputNames()
	inputs := make(map[string]*onnxrt.Value, 2)
	idKey, maskKey := "input_ids", "attention_mask"
	if len(inNames) >= 2 {
		for _, n := range inNames {
			switch {
			case strings.Contains(n, "mask"):
				maskKey = n
			case strings.Contains(n, "id"):
				idKey = n
			}
		}
	}
	inputs[idKey] = idVal
	inputs[maskKey] = maskVal

	outs, err := m.text.Run(ctx, inputs, nil)
	if err != nil {
		return cachedText{}, err
	}
	if len(outs) < 2 {
		for _, v := range outs {
			v.Release()
		}
		return cachedText{}, fmt.Errorf("text encoder returned %d outputs, want 2", len(outs))
	}
	for i := 2; i < len(outs); i++ {
		outs[i].Release()
	}
	ct := cachedText{features: outs[0], mask: outs[1]}
	m.textCache[prompt] = ct
	return ct, nil
}

func buildDecoderInputs(names []string, fpn []*onnxrt.Value, textFeat, textMask, boxes, boxLabels *onnxrt.Value) map[string]*onnxrt.Value {
	byName := map[string]*onnxrt.Value{
		"fpn_feat_0":         fpn[0],
		"fpn_feat_1":         fpn[1],
		"fpn_feat_2":         fpn[2],
		"fpn_pos_2":          fpn[3],
		"text_features":      textFeat,
		"text_mask":          textMask,
		"input_boxes":        boxes,
		"input_boxes_labels": boxLabels,
	}
	positional := []*onnxrt.Value{
		fpn[0], fpn[1], fpn[2], fpn[3],
		textFeat, textMask, boxes, boxLabels,
	}
	out := make(map[string]*onnxrt.Value, len(names))
	for i, name := range names {
		if v, ok := byName[name]; ok {
			out[name] = v
		} else if i < len(positional) {
			out[name] = positional[i]
		}
	}
	return out
}

func sigmoid(x float64) float64 {
	if x >= 0 {
		return 1.0 / (1.0 + math.Exp(-x))
	}
	e := math.Exp(x)
	return e / (1.0 + e)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func parseDecoderOutputs(outs []*onnxrt.Value, prompt string, conf float64) ([]Detection, error) {
	if len(outs) < 4 {
		return nil, fmt.Errorf("decoder returned %d outputs, want 4", len(outs))
	}
	masksData, masksShape, err := outs[0].ToFloat32()
	if err != nil {
		return nil, fmt.Errorf("read pred_masks: %w", err)
	}
	boxesData, boxesShape, err := outs[1].ToFloat32()
	if err != nil {
		return nil, fmt.Errorf("read pred_boxes: %w", err)
	}
	logitsData, _, err := outs[2].ToFloat32()
	if err != nil {
		return nil, fmt.Errorf("read pred_logits: %w", err)
	}
	presData, _, err := outs[3].ToFloat32()
	if err != nil {
		return nil, fmt.Errorf("read presence_logits: %w", err)
	}
	if len(masksShape) != 4 {
		return nil, fmt.Errorf("unexpected pred_masks shape %v", masksShape)
	}
	if len(boxesShape) != 3 || boxesShape[2] != 4 {
		return nil, fmt.Errorf("unexpected pred_boxes shape %v", boxesShape)
	}
	if len(presData) == 0 {
		return nil, errors.New("empty presence_logits")
	}

	numQueries := int(masksShape[1])
	mh := int(masksShape[2])
	mw := int(masksShape[3])
	maskStride := mh * mw
	if len(logitsData) < numQueries || len(boxesData) < numQueries*4 || len(masksData) < numQueries*maskStride {
		return nil, fmt.Errorf("decoder output sizes inconsistent with %d queries (%dx%d)", numQueries, mw, mh)
	}

	presenceScore := sigmoid(float64(presData[0]))
	var dets []Detection
	for q := 0; q < numQueries; q++ {
		score := sigmoid(float64(logitsData[q])) * presenceScore
		if score < conf {
			continue
		}
		mcopy := make([]float32, maskStride)
		copy(mcopy, masksData[q*maskStride:(q+1)*maskStride])
		bOff := q * 4
		dets = append(dets, Detection{
			Prompt: prompt,
			Score:  score,
			Box: [4]float64{
				clamp01(float64(boxesData[bOff])),
				clamp01(float64(boxesData[bOff+1])),
				clamp01(float64(boxesData[bOff+2])),
				clamp01(float64(boxesData[bOff+3])),
			},
			Mask: Mask{W: mw, H: mh, Logits: mcopy},
		})
	}
	return dets, nil
}

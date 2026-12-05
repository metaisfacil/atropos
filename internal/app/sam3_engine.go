package app

import (
	"context"
	"fmt"
	"image"
	"sync"

	"atropos/internal/sam3"
	"atropos/internal/segment"
)

// onnxSAM3Engine adapts internal/sam3 (in-process ONNX Runtime) to
// sam3Engine. The model is loaded lazily on the first detection and kept for
// the lifetime of the App.
type onnxSAM3Engine struct {
	logf func(format string, args ...interface{})
	cfg  sam3.Config

	mu       sync.Mutex
	model    *sam3.Model
	orienter *sam3.Orienter
}

func newONNXSAM3Engine(logf func(format string, args ...interface{})) *onnxSAM3Engine {
	return &onnxSAM3Engine{logf: logf, cfg: sam3.DefaultConfig()}
}

func (e *onnxSAM3Engine) Status() SAM3Status {
	st := sam3.CheckAssets(e.cfg)
	ost := sam3.CheckOrientAssets(e.cfg)
	orientBytes := ost.MissingBytes
	// Avoid double-counting the shared ONNX Runtime download when core SAM3
	// assets are also missing.
	if !st.Ready && !ost.Ready {
		orientBytes = min(orientBytes, sam3.OrientModelsApproxBytes())
	}
	out := SAM3Status{
		Ready:              st.Ready,
		Dir:                st.Dir,
		Missing:            append([]string(nil), st.Missing...),
		MissingBytes:       st.MissingBytes,
		OrientReady:        ost.Ready,
		OrientMissingBytes: orientBytes,
	}
	e.mu.Lock()
	if e.model != nil {
		out.Loaded = true
		out.Device = e.model.Device()
	}
	e.mu.Unlock()
	return out
}

func adaptSAM3Progress(progress func(stage string, done, total int64)) func(sam3.Progress) {
	return func(p sam3.Progress) {
		if progress != nil {
			progress(p.Stage, p.Done, p.Total)
		}
	}
}

func (e *onnxSAM3Engine) Ensure(ctx context.Context, progress func(stage string, done, total int64)) error {
	return sam3.EnsureAssets(ctx, e.cfg, adaptSAM3Progress(progress))
}

func (e *onnxSAM3Engine) EnsureOrient(ctx context.Context, progress func(stage string, done, total int64)) error {
	return sam3.EnsureOrientAssets(ctx, e.cfg, adaptSAM3Progress(progress))
}

func (e *onnxSAM3Engine) Orient(ctx context.Context, in sam3.OrientInput, progress func(stage string, done, total int64)) (sam3.OrientResult, error) {
	e.mu.Lock()
	ori := e.orienter
	e.mu.Unlock()
	if ori == nil {
		created, err := sam3.NewOrienter(e.cfg)
		if err != nil {
			return sam3.OrientResult{}, fmt.Errorf("initializing auto-rotation: %w", err)
		}
		e.mu.Lock()
		if e.orienter == nil {
			e.orienter = created
		} else {
			created.Close()
		}
		ori = e.orienter
		e.mu.Unlock()
	}
	return ori.Orient(ctx, in, adaptSAM3Progress(progress))
}

func (e *onnxSAM3Engine) Detect(ctx context.Context, img *image.NRGBA, prompts []string, confidence float64, progress func(stage string, done, total int64)) ([]segment.Instance, error) {
	e.mu.Lock()
	model := e.model
	e.mu.Unlock()
	if model == nil {
		m, err := sam3.Load(ctx, e.cfg, adaptSAM3Progress(progress))
		if err != nil {
			return nil, fmt.Errorf("loading SAM3: %w", err)
		}
		if e.logf != nil {
			e.logf("SAM3: models loaded on %s", m.Device())
		}
		e.mu.Lock()
		e.model = m
		e.mu.Unlock()
		model = m
	}
	dets, err := model.Detect(ctx, img, sam3.DetectOptions{Prompts: prompts, Confidence: confidence}, adaptSAM3Progress(progress))
	if err != nil {
		return nil, err
	}
	out := make([]segment.Instance, len(dets))
	for i, d := range dets {
		out[i] = segment.Instance{
			Label: d.Prompt,
			Score: d.Score,
			Grid:  segment.Grid{W: d.Mask.W, H: d.Mask.H, Logits: d.Mask.Logits},
		}
	}
	return out, nil
}

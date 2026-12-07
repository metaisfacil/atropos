package app

import (
	"context"
	"errors"
	"image"
	"image/color"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"atropos/internal/raster"
	"atropos/internal/sam3"
	"atropos/internal/segment"
	"atropos/ui"
)

type fakeSAM3Engine struct {
	ready             bool
	orientReady       bool
	device            string
	precision         string
	ensureCalls       int
	ensureOrientCalls int
	detectCalls       int
	orientCalls       int
	setPrecisionCalls int
	deleteCalls       int
	deleteResult      sam3.DeleteResult
	deleteErr         error
	cachedBytes       int64
	orientLastInput   sam3.OrientInput
	orientResult      sam3.OrientResult
	orientErr         error
	instances         []segment.Instance
	detectErr         error
}

func (f *fakeSAM3Engine) SetPrecision(prec string) {
	f.setPrecisionCalls++
	f.precision = prec
}

func (f *fakeSAM3Engine) Status() SAM3Status {
	prec := f.precision
	if prec == "" {
		prec = defaultSAM3Precision
	}
	return SAM3Status{
		Ready:              f.ready,
		Loaded:             f.ready && f.detectCalls > 0,
		Device:             f.device,
		Precision:          prec,
		Dir:                "/fake/sam3",
		MissingBytes:       map[bool]int64{true: 0, false: 900_000_000}[f.ready],
		OrientReady:        f.orientReady,
		OrientMissingBytes: map[bool]int64{true: 0, false: 23_000_000}[f.orientReady],
		CachedBytes:        f.cachedBytes,
	}
}

func (f *fakeSAM3Engine) DeleteAssets() (sam3.DeleteResult, error) {
	f.deleteCalls++
	if f.deleteErr != nil {
		return f.deleteResult, f.deleteErr
	}
	res := f.deleteResult
	if res.RemovedBytes == 0 && !res.RuntimeLocked && f.cachedBytes > 0 {
		res.RemovedBytes = f.cachedBytes
	}
	f.ready = false
	f.orientReady = false
	f.detectCalls = 0
	f.cachedBytes = res.RemainingBytes
	return res, nil
}

func (f *fakeSAM3Engine) Ensure(ctx context.Context, progress func(stage string, done, total int64)) error {
	f.ensureCalls++
	if progress != nil {
		progress("Downloading…", 100, 100)
	}
	f.ready = true
	return nil
}

func (f *fakeSAM3Engine) Detect(ctx context.Context, img *image.NRGBA, prompts []string, confidence float64, progress func(stage string, done, total int64)) ([]segment.Instance, error) {
	f.detectCalls++
	if f.detectErr != nil {
		return nil, f.detectErr
	}
	return f.instances, nil
}

func (f *fakeSAM3Engine) EnsureOrient(ctx context.Context, progress func(stage string, done, total int64)) error {
	f.ensureOrientCalls++
	if progress != nil {
		progress("Downloading orientation models…", 100, 100)
	}
	f.orientReady = true
	return nil
}

func (f *fakeSAM3Engine) Orient(ctx context.Context, in sam3.OrientInput, progress func(stage string, done, total int64)) (sam3.OrientResult, error) {
	f.orientCalls++
	f.orientLastInput = in
	if f.orientErr != nil {
		return sam3.OrientResult{}, f.orientErr
	}
	return f.orientResult, nil
}

func makeRectGrid(gw, gh, srcW, srcH int, r segment.RotatedRect) segment.Grid {
	g := segment.Grid{W: gw, H: gh, Logits: make([]float32, gw*gh)}
	for y := 0; y < gh; y++ {
		for x := 0; x < gw; x++ {
			sx := (float64(x) + 0.5) * float64(srcW) / float64(gw)
			sy := (float64(y) + 0.5) * float64(srcH) / float64(gh)
			if r.Contains(segment.Point{X: sx, Y: sy}) {
				g.Logits[y*gw+x] = 5
			} else {
				g.Logits[y*gw+x] = -5
			}
		}
	}
	return g
}

func newSAM3TestApp(w, h int, eng sam3Engine) *App {
	a := NewApp()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 255), G: uint8(y % 255), B: 180, A: 255})
		}
	}
	a.originalImage = img
	a.currentImage = raster.CloneNRGBA(img)
	a.imageLoaded = true
	a.sam3.engine = eng
	return a
}

func TestSAM3DetectMergeCropUndoAndReset(t *testing.T) {
	const w, h = 1000, 600
	leftRect := segment.RotatedRect{Center: segment.Point{X: 250, Y: 300}, Width: 300, Height: 200, Angle: 12}
	rightRect := segment.RotatedRect{Center: segment.Point{X: 740, Y: 300}, Width: 260, Height: 340, Angle: -8}

	eng := &fakeSAM3Engine{
		ready:  true,
		device: "DirectML",
		instances: []segment.Instance{
			{Label: "photo", Score: 0.72, Grid: makeRectGrid(144, 144, w, h, leftRect)},
			{Label: "document", Score: 0.94, Grid: makeRectGrid(144, 144, w, h, leftRect.Expand(-6))},
			{Label: "card", Score: 0.88, Grid: makeRectGrid(144, 144, w, h, rightRect)},
		},
	}
	a := newSAM3TestApp(w, h, eng)

	res, err := a.SAM3Detect(SAM3DetectRequest{Prompts: []string{"photo", "document", "card"}, Confidence: 0.5})
	if err != nil {
		t.Fatalf("SAM3Detect: %v", err)
	}
	if len(res.Objects) != 2 {
		t.Fatalf("got %d objects, want 2 (overlapping photo+document merged)", len(res.Objects))
	}
	if res.Cached {
		t.Fatal("first detection should not be cached")
	}
	if res.Objects[0].Label != "document" || res.Objects[1].Label != "card" {
		t.Fatalf("labels = (%q, %q), want (document, card)", res.Objects[0].Label, res.Objects[1].Label)
	}
	if res.Objects[0].Thumbnail == nil || res.Objects[1].Thumbnail == nil {
		t.Fatal("expected thumbnails for detected objects")
	}
	// Detection must be read-only.
	if a.warpedImage != nil {
		t.Fatal("SAM3Detect must not set warpedImage")
	}

	// Second call with identical params reuses the cache.
	res2, err := a.SAM3Detect(SAM3DetectRequest{Prompts: []string{"photo", "document", "card"}, Confidence: 0.5})
	if err != nil {
		t.Fatalf("second SAM3Detect: %v", err)
	}
	if !res2.Cached || eng.detectCalls != 1 {
		t.Fatalf("expected cache hit: cached=%v detectCalls=%d", res2.Cached, eng.detectCalls)
	}

	// Crop object 0 (tilted left photo).
	crop0, err := a.SAM3Crop(SAM3CropRequest{Index: 0, Margin: 10})
	if err != nil {
		t.Fatalf("SAM3Crop(0): %v", err)
	}
	if a.warpedImage == nil {
		t.Fatal("expected warpedImage to be set after SAM3Crop")
	}
	if math.Abs(float64(crop0.Width)-(leftRect.Width+20)) > 20 || math.Abs(float64(crop0.Height)-(leftRect.Height+20)) > 20 {
		t.Fatalf("cropped size = %dx%d, want ≈ %.0fx%.0f", crop0.Width, crop0.Height, leftRect.Width+20, leftRect.Height+20)
	}

	// Undo returns to the uncropped scan and object 1 can still be cropped without re-running SAM3.
	undoRes, err := a.Undo()
	if err != nil || !undoRes.Uncropped {
		t.Fatalf("Undo: res=%+v err=%v", undoRes, err)
	}
	if a.warpedImage != nil {
		t.Fatal("expected warpedImage nil after undo of initial crop")
	}

	crop1, err := a.SAM3Crop(SAM3CropRequest{Index: 1, Margin: 0})
	if err != nil {
		t.Fatalf("SAM3Crop(1) after Undo: %v", err)
	}
	if math.Abs(float64(crop1.Width)-rightRect.Width) > 20 || math.Abs(float64(crop1.Height)-rightRect.Height) > 20 {
		t.Fatalf("second crop size = %dx%d, want ≈ %.0fx%.0f", crop1.Width, crop1.Height, rightRect.Width, rightRect.Height)
	}

	// ResetSAM3 returns to currentImage without wiping the detection cache.
	resetRes, err := a.ResetSAM3()
	if err != nil {
		t.Fatalf("ResetSAM3: %v", err)
	}
	if a.warpedImage != nil || resetRes.Width != w || resetRes.Height != h {
		t.Fatalf("unexpected ResetSAM3 result: %+v", resetRes)
	}
	if _, err := a.SAM3Crop(SAM3CropRequest{Index: 0}); err != nil {
		t.Fatalf("SAM3Crop after ResetSAM3 should still use cached detections: %v", err)
	}

	// Document pipeline reset clears detections.
	a.resetPipelineState()
	if _, err := a.SAM3Crop(SAM3CropRequest{Index: 0}); err == nil {
		t.Fatal("expected SAM3Crop to fail after resetPipelineState")
	}
}

func TestSAM3AssetsMissingAndDownloadGate(t *testing.T) {
	eng := &fakeSAM3Engine{ready: false, device: "CPU"}
	a := newSAM3TestApp(400, 300, eng)

	_, err := a.SAM3Detect(SAM3DetectRequest{AllowDownload: false})
	if !errors.Is(err, ErrSAM3AssetsMissing) {
		t.Fatalf("expected ErrSAM3AssetsMissing, got %v", err)
	}
	if eng.ensureCalls != 0 || eng.detectCalls != 0 {
		t.Fatalf("unexpected calls when AllowDownload=false: ensure=%d detect=%d", eng.ensureCalls, eng.detectCalls)
	}

	if _, err := a.SAM3Detect(SAM3DetectRequest{AllowDownload: true}); err != nil {
		t.Fatalf("SAM3Detect(AllowDownload=true): %v", err)
	}
	if eng.ensureCalls != 1 || eng.detectCalls != 1 {
		t.Fatalf("expected 1 ensure + 1 detect call, got ensure=%d detect=%d", eng.ensureCalls, eng.detectCalls)
	}
}

func TestSAM3SettingsSanitize(t *testing.T) {
	s := sanitizeSettings(AllSettings{
		SAM3Prompts:       "   ",
		SAM3Confidence:    2,
		SAM3Margin:        999,
		SAM3NonRectMargin: -3,
	})
	if s.SAM3Prompts != defaultSAM3PromptsSetting {
		t.Errorf("SAM3Prompts = %q, want default", s.SAM3Prompts)
	}
	if s.SAM3Confidence != defaultSAM3ConfidencePct {
		t.Errorf("SAM3Confidence = %d, want %d", s.SAM3Confidence, defaultSAM3ConfidencePct)
	}
	if s.SAM3Margin != 0 {
		t.Errorf("SAM3Margin = %d, want 0", s.SAM3Margin)
	}
	if s.SAM3NonRectMargin != defaultSAM3NonRectMarginPct {
		t.Errorf("SAM3NonRectMargin = %.1f, want %.1f", s.SAM3NonRectMargin, defaultSAM3NonRectMarginPct)
	}
	// Explicit 0% is valid and preserved; fractional values snap to 0.5%.
	if zero := sanitizeSettings(AllSettings{SAM3NonRectMargin: 0}); zero.SAM3NonRectMargin != 0 {
		t.Errorf("explicit 0%% SAM3NonRectMargin = %.1f, want 0", zero.SAM3NonRectMargin)
	}
	if snapped := sanitizeSettings(AllSettings{SAM3NonRectMargin: 2.3}); snapped.SAM3NonRectMargin != 2.5 {
		t.Errorf("snapped SAM3NonRectMargin = %.1f, want 2.5", snapped.SAM3NonRectMargin)
	}
	if p := sanitizeSettings(AllSettings{SAM3Precision: " FP16 "}); p.SAM3Precision != "fp16" {
		t.Errorf("normalized SAM3Precision = %q, want fp16", p.SAM3Precision)
	}
	if bad := sanitizeSettings(AllSettings{SAM3Precision: "bogus"}); bad.SAM3Precision != "q8" {
		t.Errorf("invalid SAM3Precision = %q, want q8", bad.SAM3Precision)
	}
}

func TestSAM3PrecisionChangeResetsEngineAndCache(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())

	const w, h = 400, 300
	rect := segment.RotatedRect{Center: segment.Point{X: 200, Y: 150}, Width: 180, Height: 140}
	eng := &fakeSAM3Engine{
		ready:     true,
		device:    "DirectML",
		precision: "q8",
		instances: []segment.Instance{
			{Label: "photo", Score: 0.9, Grid: makeRectGrid(100, 75, w, h, rect)},
		},
	}
	a := newSAM3TestApp(w, h, eng)
	if _, err := a.SAM3Detect(SAM3DetectRequest{Prompts: []string{"photo"}, Confidence: 0.5}); err != nil {
		t.Fatalf("SAM3Detect: %v", err)
	}
	if len(a.sam3.objects) != 1 {
		t.Fatalf("expected 1 cached object")
	}

	s := a.GetAllSettings()
	s.SAM3Precision = "fp16"
	if err := a.SaveAllSettings(s); err != nil {
		t.Fatalf("SaveAllSettings: %v", err)
	}
	if eng.precision != "fp16" || eng.setPrecisionCalls == 0 {
		t.Fatalf("expected engine precision updated to fp16, got prec=%q calls=%d", eng.precision, eng.setPrecisionCalls)
	}
	if len(a.sam3.objects) != 0 {
		t.Fatalf("changing precision must clear cached SAM3 detections")
	}
	if st := a.SAM3Status(); st.Precision != "fp16" {
		t.Fatalf("SAM3Status().Precision = %q, want fp16", st.Precision)
	}
}

func TestDeleteSAM3ModelsClearsStateAndReportsLockedRuntime(t *testing.T) {
	const w, h = 400, 300
	rect := segment.RotatedRect{Center: segment.Point{X: 200, Y: 150}, Width: 180, Height: 140}
	eng := &fakeSAM3Engine{
		ready:       true,
		orientReady: true,
		device:      "DirectML",
		precision:   "q8",
		cachedBytes: 912 * 1024 * 1024,
		deleteResult: sam3.DeleteResult{
			RemovedBytes:   878 * 1024 * 1024,
			RemainingBytes: 34 * 1024 * 1024,
			RuntimeLocked:  true,
		},
		instances: []segment.Instance{
			{Label: "photo", Score: 0.9, Grid: makeRectGrid(100, 75, w, h, rect)},
		},
	}
	a := newSAM3TestApp(w, h, eng)
	if _, err := a.SAM3Detect(SAM3DetectRequest{Prompts: []string{"photo"}, Confidence: 0.5}); err != nil {
		t.Fatalf("SAM3Detect: %v", err)
	}
	if len(a.sam3.objects) != 1 {
		t.Fatalf("expected 1 cached object")
	}

	res, err := a.DeleteSAM3Models()
	if err != nil {
		t.Fatalf("DeleteSAM3Models: %v", err)
	}
	if eng.deleteCalls != 1 {
		t.Fatalf("deleteCalls = %d, want 1", eng.deleteCalls)
	}
	if len(a.sam3.objects) != 0 {
		t.Fatalf("DeleteSAM3Models must clear cached detections")
	}
	if !res.RuntimeLocked || res.RemovedBytes <= 0 || res.RemainingBytes <= 0 {
		t.Fatalf("unexpected SAM3DeleteResult: %+v", res)
	}
	if !strings.Contains(res.Message, "locked") {
		t.Fatalf("expected locked-runtime notice in message, got %q", res.Message)
	}
	st := a.SAM3Status()
	if st.Ready || st.Loaded || st.OrientReady {
		t.Fatalf("expected Ready/Loaded/OrientReady=false after delete, got %+v", st)
	}
}

func TestSAM3CropSeparateRectAndNonRectMargins(t *testing.T) {
	const w, h = 800, 500
	discGrid := segment.Grid{W: 200, H: 125, Logits: make([]float32, 200*125)}
	for y := 0; y < 125; y++ {
		for x := 0; x < 200; x++ {
			sx := (float64(x) + 0.5) * float64(w) / 200.0
			sy := (float64(y) + 0.5) * float64(h) / 125.0
			if math.Hypot(sx-200, sy-250) <= 100 {
				discGrid.Logits[y*200+x] = 5
			} else {
				discGrid.Logits[y*200+x] = -5
			}
		}
	}
	booklet := segment.RotatedRect{Center: segment.Point{X: 560, Y: 250}, Width: 200, Height: 200}
	eng := &fakeSAM3Engine{
		ready:  true,
		device: "DirectML",
		instances: []segment.Instance{
			{Label: "disc", Score: 0.95, Grid: discGrid},
			{Label: "booklet", Score: 0.94, Grid: makeRectGrid(200, 125, w, h, booklet)},
		},
	}
	a := newSAM3TestApp(w, h, eng)
	res, err := a.SAM3Detect(SAM3DetectRequest{Prompts: []string{"disc", "booklet"}, Confidence: 0.5})
	if err != nil || len(res.Objects) != 2 {
		t.Fatalf("SAM3Detect: len=%d err=%v", len(res.Objects), err)
	}
	if !res.Objects[0].NonRectangular || res.Objects[1].NonRectangular {
		t.Fatalf("NonRectangular flags = (%v, %v), want (true, false)", res.Objects[0].NonRectangular, res.Objects[1].NonRectangular)
	}

	// Disc gets 5% per side (+10% total -> ~220×220) even with rectangular Margin=0.
	discRes, err := a.SAM3Crop(SAM3CropRequest{Index: 0, Margin: 0, NonRectMarginPct: 5.0})
	if err != nil {
		t.Fatalf("SAM3Crop(disc): %v", err)
	}
	if math.Abs(float64(discRes.Width)-220) > 12 || math.Abs(float64(discRes.Height)-220) > 12 {
		t.Fatalf("disc crop with 5%% non-rect margin = %dx%d, want ≈ 220×220", discRes.Width, discRes.Height)
	}

	// Booklet uses rectangular Margin=0 (stays ~200×200), ignoring NonRectMarginPct=5.0.
	if _, err := a.ResetSAM3(); err != nil {
		t.Fatalf("ResetSAM3: %v", err)
	}
	bookletRes, err := a.SAM3Crop(SAM3CropRequest{Index: 1, Margin: 0, NonRectMarginPct: 5.0})
	if err != nil {
		t.Fatalf("SAM3Crop(booklet): %v", err)
	}
	if math.Abs(float64(bookletRes.Width)-200) > 10 || math.Abs(float64(bookletRes.Height)-200) > 10 {
		t.Fatalf("booklet crop should ignore non-rect margin: got %dx%d, want ≈ 200×200", bookletRes.Width, bookletRes.Height)
	}

	// Booklet honors rectangular Margin=15 (+30 px total -> ~230×230); disc ignores it when NonRectMarginPct=0.
	if _, err := a.ResetSAM3(); err != nil {
		t.Fatalf("ResetSAM3: %v", err)
	}
	bookletWide, err := a.SAM3Crop(SAM3CropRequest{Index: 1, Margin: 15, NonRectMarginPct: 0})
	if err != nil {
		t.Fatalf("SAM3Crop(booklet +15px): %v", err)
	}
	if math.Abs(float64(bookletWide.Width)-230) > 10 || math.Abs(float64(bookletWide.Height)-230) > 10 {
		t.Fatalf("booklet crop with +15px rect margin = %dx%d, want ≈ 230×230", bookletWide.Width, bookletWide.Height)
	}

	if _, err := a.ResetSAM3(); err != nil {
		t.Fatalf("ResetSAM3: %v", err)
	}
	discFlush, err := a.SAM3Crop(SAM3CropRequest{Index: 0, Margin: 15, NonRectMarginPct: 0})
	if err != nil {
		t.Fatalf("SAM3Crop(disc 0%%): %v", err)
	}
	if math.Abs(float64(discFlush.Width)-200) > 10 || math.Abs(float64(discFlush.Height)-200) > 10 {
		t.Fatalf("disc crop should ignore rectangular margin: got %dx%d, want ≈ 200×200", discFlush.Width, discFlush.Height)
	}
}

func TestSAM3CropAutoRotateDiscAndRect(t *testing.T) {
	const w, h = 600, 400
	// Object 0: circular disc on the left; Object 1: portrait rectangle on the right.
	discGrid := segment.Grid{W: 150, H: 100, Logits: make([]float32, 150*100)}
	for y := 0; y < 100; y++ {
		for x := 0; x < 150; x++ {
			sx := (float64(x) + 0.5) * float64(w) / 150.0
			sy := (float64(y) + 0.5) * float64(h) / 100.0
			if math.Hypot(sx-160, sy-200) <= 100 {
				discGrid.Logits[y*150+x] = 5
			} else {
				discGrid.Logits[y*150+x] = -5
			}
		}
	}
	rectShape := segment.RotatedRect{Center: segment.Point{X: 440, Y: 200}, Width: 140, Height: 220, Angle: 0}
	eng := &fakeSAM3Engine{
		ready:       true,
		orientReady: false,
		device:      "DirectML",
		instances: []segment.Instance{
			{Label: "disc", Score: 0.95, Grid: discGrid},
			{Label: "booklet", Score: 0.92, Grid: makeRectGrid(150, 100, w, h, rectShape)},
		},
	}
	a := newSAM3TestApp(w, h, eng)

	// Detect without auto-rotate does not need orient models.
	res, err := a.SAM3Detect(SAM3DetectRequest{Prompts: []string{"disc", "booklet"}, Confidence: 0.5})
	if err != nil {
		t.Fatalf("SAM3Detect: %v", err)
	}
	if len(res.Objects) != 2 {
		t.Fatalf("got %d objects, want 2", len(res.Objects))
	}

	// Auto-rotate crop gates download when OrientReady is false and AllowDownload is false.
	if _, err := a.SAM3Crop(SAM3CropRequest{Index: 0, AutoRotate: true, AllowDownload: false}); !errors.Is(err, ErrSAM3OrientAssetsMissing) {
		t.Fatalf("expected ErrSAM3OrientAssetsMissing, got %v", err)
	}
	if eng.orientCalls != 0 {
		t.Fatalf("Orient must not run before download confirmation")
	}

	// With AllowDownload=true, disc uses text-driven rotation + 180° flip.
	eng.orientResult = sam3.OrientResult{
		Angle:        25,
		TextDriven:   true,
		QuarterTurns: 2,
		Confidence:   0.95,
		TextBoxes:    3,
		TextInliers:  3,
	}
	discCrop, err := a.SAM3Crop(SAM3CropRequest{Index: 0, AutoRotate: true, AllowDownload: true})
	if err != nil {
		t.Fatalf("SAM3Crop(disc, autoRotate): %v", err)
	}
	if eng.ensureOrientCalls != 1 || eng.orientCalls != 1 {
		t.Fatalf("expected 1 ensureOrient + 1 orient call, got %d/%d", eng.ensureOrientCalls, eng.orientCalls)
	}
	if !eng.orientLastInput.UseText {
		t.Fatal("expected UseText=true for circular disc")
	}
	if !math.IsNaN(0) && (discCrop.Width < 180 || discCrop.Width > 220) {
		t.Fatalf("unexpected disc crop dims: %dx%d", discCrop.Width, discCrop.Height)
	}

	// Reset and crop the portrait rectangle with AutoRotate returning 1 CW quarter-turn (90° CW):
	// portrait 140×220 becomes landscape ~220×140.
	if _, err := a.ResetSAM3(); err != nil {
		t.Fatalf("ResetSAM3: %v", err)
	}
	eng.orientResult = sam3.OrientResult{
		Angle:        0,
		TextDriven:   false,
		QuarterTurns: 1,
		Confidence:   0.99,
	}
	rectCrop, err := a.SAM3Crop(SAM3CropRequest{Index: 1, AutoRotate: true, AllowDownload: false})
	if err != nil {
		t.Fatalf("SAM3Crop(rect, autoRotate): %v", err)
	}
	if eng.orientLastInput.UseText {
		t.Fatal("expected UseText=false for rectangular booklet")
	}
	if rectCrop.Width <= rectCrop.Height {
		t.Fatalf("expected 90° CW turn to swap portrait 140×220 into landscape, got %dx%d", rectCrop.Width, rectCrop.Height)
	}
}

func TestEditorUISAM3Integration(t *testing.T) {
	a, editor := newTestEditorWithBackend(t)
	const w, h = 400, 240
	scan := writeUIIntegrationScanPNG(t, "sam3-ui-int.png", w, h)

	leftRect := segment.RotatedRect{Center: segment.Point{X: 100, Y: 120}, Width: 120, Height: 140, Angle: 8}
	rightRect := segment.RotatedRect{Center: segment.Point{X: 300, Y: 120}, Width: 110, Height: 100, Angle: -6}
	a.sam3.engine = &fakeSAM3Engine{
		ready:  true,
		device: "DirectML",
		instances: []segment.Instance{
			{Label: "photo", Score: 0.91, Grid: makeRectGrid(144, 144, w, h, leftRect)},
			{Label: "card", Score: 0.86, Grid: makeRectGrid(144, 144, w, h, rightRect)},
		},
	}

	editor.SwitchMode("sam3")
	editor.LoadFile(scan)
	if st := editor.State(); st.Mode != "sam3" || st.CanSave {
		t.Fatalf("unexpected pre-detect state: %+v", st)
	}

	// Detect finds 2 objects -> picker opens and no crop is committed yet.
	editor.SAM3Detect()
	st := editor.State()
	if !st.SAM3PickerOpen || st.SAM3ObjectCount != 2 || st.CanSave {
		t.Fatalf("expected picker open with 2 objects before pick: %+v", st)
	}

	// Pick object 0 -> commits deskewed crop to warpedImage.
	editor.SAM3PickObject(0)
	st = editor.State()
	if st.SAM3PickerOpen || !st.CanSave || !st.CanRecrop || !st.UnsavedChanges {
		t.Fatalf("expected post-crop state after pick 0: %+v", st)
	}
	if a.warpedImage == nil {
		t.Fatal("expected warpedImage to be non-nil after SAM3PickObject")
	}

	// Undo restores the uncropped scan AND restores the 2 detected objects.
	editor.Undo()
	st = editor.State()
	if st.CanSave || st.CanRecrop || st.SAM3ObjectCount != 2 {
		t.Fatalf("expected uncropped state with 2 cached objects after Undo: %+v", st)
	}

	// Pick object 1 directly without re-running detection.
	editor.SAM3PickObject(1)
	st = editor.State()
	if !st.CanSave || !st.CanRecrop {
		t.Fatalf("expected post-crop state after pick 1: %+v", st)
	}

	// ResetAction returns to pre-crop with cached objects restored.
	editor.ResetAction()
	st = editor.State()
	if st.CanSave || st.SAM3ObjectCount != 2 {
		t.Fatalf("expected cached objects restored after ResetAction: %+v", st)
	}
	_ = ui.Config{}
}

func TestSAM3EngineLazyInitAndSaveAllSettingsNoRaceOrLostPrecision(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())

	t.Run("concurrent-status-and-save-settings", func(t *testing.T) {
		a := NewApp()
		if a.sam3.engine != nil {
			t.Fatal("expected lazy nil sam3.engine on NewApp")
		}

		var wg sync.WaitGroup
		stop := make(chan struct{})
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						st := a.SAM3Status()
						if st.Precision == "" {
							t.Errorf("SAM3Status returned empty precision")
							return
						}
					}
				}
			}()
		}

		base := a.GetAllSettings()
		precs := []string{"q4f16", "fp16", "fp32", "q8", "fp16"}
		for i := 0; i < 15; i++ {
			s := base
			s.SAM3Precision = precs[i%len(precs)]
			if err := a.SaveAllSettings(s); err != nil {
				close(stop)
				wg.Wait()
				t.Fatalf("SaveAllSettings(%s): %v", s.SAM3Precision, err)
			}
		}
		final := base
		final.SAM3Precision = "fp16"
		if err := a.SaveAllSettings(final); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("SaveAllSettings(final): %v", err)
		}

		close(stop)
		wg.Wait()

		if got := a.SAM3Status().Precision; got != "fp16" {
			t.Fatalf("final SAM3Status().Precision = %q, want fp16 (SetPrecision lost across lazy init)", got)
		}
	})

	t.Run("lazy-init-races-with-get-all-settings", func(t *testing.T) {
		// Persist fp16 settings first so a fresh App loads fp16 from disk.
		seed := NewApp()
		s := seed.GetAllSettings()
		s.SAM3Precision = "fp16"
		if err := seed.SaveAllSettings(s); err != nil {
			t.Fatalf("seed SaveAllSettings: %v", err)
		}

		for iter := 0; iter < 10; iter++ {
			a := NewApp()
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_ = a.SAM3Status()
			}()
			go func() {
				defer wg.Done()
				<-start
				_ = a.GetAllSettings()
			}()
			close(start)
			wg.Wait()

			if got := a.SAM3Status().Precision; got != "fp16" {
				t.Fatalf("iter %d: SAM3Status().Precision = %q, want fp16", iter, got)
			}
		}
	})
}

func TestSAM3CropCancelDuringOutpaintDoesNotCommit(t *testing.T) {
	const w, h = 240, 180
	// Tilted rectangle near the top-left corner so expanding with Margin=40
	// creates out-of-bounds pixels and exercises applyWarpFillContext.
	tilted := segment.RotatedRect{Center: segment.Point{X: 70, Y: 60}, Width: 110, Height: 90, Angle: 18}

	setupApp := func(t *testing.T, orientHook func(a *App) (sam3.OrientResult, error)) *App {
		t.Helper()
		var a *App
		eng := &hookSAM3Engine{
			ready:       true,
			orientReady: true,
			device:      "DirectML",
			instances: []segment.Instance{
				{Label: "photo", Score: 0.94, Grid: makeRectGrid(120, 90, w, h, tilted)},
			},
			onOrient: func(ctx context.Context, in sam3.OrientInput) (sam3.OrientResult, error) {
				if orientHook != nil {
					return orientHook(a)
				}
				return sam3.OrientResult{QuarterTurns: 1, Confidence: 0.99}, nil
			},
		}
		a = newSAM3TestApp(w, h, eng)
		a.warpFillMode = "outpaint"
		if _, err := a.SAM3Detect(SAM3DetectRequest{Prompts: []string{"photo"}, Confidence: 0.5}); err != nil {
			t.Fatalf("SAM3Detect: %v", err)
		}
		return a
	}

	for _, autoRotate := range []bool{false, true} {
		name := "autoRotate=false"
		if autoRotate {
			name = "autoRotate=true"
		}
		t.Run("cancel-in-outpaint/"+name, func(t *testing.T) {
			a := setupApp(t, nil)

			origFill := patchMatchFill
			t.Cleanup(func() { patchMatchFill = origFill })
			entered := make(chan struct{}, 1)
			patchMatchFill = func(ctx context.Context, src *image.NRGBA, mask *image.Alpha, _, _ int) (*image.NRGBA, error) {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}

			errCh := make(chan error, 1)
			go func() {
				_, err := a.SAM3Crop(SAM3CropRequest{Index: 0, Margin: 40, AutoRotate: autoRotate})
				errCh <- err
			}()

			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for SAM3Crop to enter patchMatchFill")
			}

			if !a.CancelSAM3() {
				t.Fatal("expected CancelSAM3() to report active SAM3Crop cancelled")
			}

			select {
			case err := <-errCh:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("SAM3Crop err = %v, want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for cancelled SAM3Crop to return")
			}

			if a.warpedImage != nil {
				t.Fatal("cancelled SAM3Crop must not commit warpedImage")
			}
			if len(a.undoStack) != 0 {
				t.Fatalf("cancelled SAM3Crop must not push undo entry, got %d", len(a.undoStack))
			}
		})
	}

	t.Run("cancel-right-before-orient-returns-does-not-commit", func(t *testing.T) {
		a := setupApp(t, func(a *App) (sam3.OrientResult, error) {
			// Simulate CancelSAM3 landing while uninterruptible ORT inference is
			// finishing and returning a non-error result.
			a.CancelSAM3()
			return sam3.OrientResult{QuarterTurns: 1, Confidence: 0.99}, nil
		})
		a.warpFillMode = "clamp"

		_, err := a.SAM3Crop(SAM3CropRequest{Index: 0, Margin: 10, AutoRotate: true})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SAM3Crop err = %v, want context.Canceled", err)
		}
		if a.warpedImage != nil {
			t.Fatal("cancelled SAM3Crop must not commit warpedImage after Orient")
		}
		if len(a.undoStack) != 0 {
			t.Fatalf("cancelled SAM3Crop must not push undo entry, got %d", len(a.undoStack))
		}
	})

	t.Run("solid-fill-respects-cancelled-context", func(t *testing.T) {
		a := setupApp(t, nil)
		a.warpFillMode = "solid"
		img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
		oob := image.NewAlpha(image.Rect(0, 0, 64, 64))
		oob.SetAlpha(0, 0, color.Alpha{A: 255})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		out, err := a.applyWarpFillContext(ctx, img, oob)
		if !errors.Is(err, context.Canceled) || out != nil {
			t.Fatalf("applyWarpFillContext(cancelled) = (%v, %v), want (nil, context.Canceled)", out, err)
		}
	})
}

// hookSAM3Engine is a thread-safe sam3Engine test double supporting blocking
// Detect/Orient hooks and FIFO synchronization via SetPrecision.
type hookSAM3Engine struct {
	mu          sync.Mutex
	ready       bool
	orientReady bool
	device      string
	precision   string
	instances   []segment.Instance

	detectCalls int
	orientCalls int

	onDetect       func(ctx context.Context, call int) ([]segment.Instance, error)
	onOrient       func(ctx context.Context, in sam3.OrientInput) (sam3.OrientResult, error)
	onSetPrecision func(prec string)
}

func (h *hookSAM3Engine) Status() SAM3Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	prec := h.precision
	if prec == "" {
		prec = defaultSAM3Precision
	}
	return SAM3Status{
		Ready:       h.ready,
		Loaded:      h.ready && h.detectCalls > 0,
		Device:      h.device,
		Precision:   prec,
		Dir:         "/fake/sam3",
		OrientReady: h.orientReady,
	}
}

func (h *hookSAM3Engine) SetPrecision(prec string) {
	h.mu.Lock()
	h.precision = prec
	cb := h.onSetPrecision
	h.mu.Unlock()
	if cb != nil {
		cb(prec)
	}
}

func (h *hookSAM3Engine) Ensure(ctx context.Context, _ func(string, int64, int64)) error {
	h.mu.Lock()
	h.ready = true
	h.mu.Unlock()
	return nil
}

func (h *hookSAM3Engine) EnsureOrient(ctx context.Context, _ func(string, int64, int64)) error {
	h.mu.Lock()
	h.orientReady = true
	h.mu.Unlock()
	return nil
}

func (h *hookSAM3Engine) Detect(ctx context.Context, _ *image.NRGBA, _ []string, _ float64, _ func(string, int64, int64)) ([]segment.Instance, error) {
	h.mu.Lock()
	h.detectCalls++
	call := h.detectCalls
	cb := h.onDetect
	inst := h.instances
	h.mu.Unlock()
	if cb != nil {
		return cb(ctx, call)
	}
	return inst, nil
}

func (h *hookSAM3Engine) Orient(ctx context.Context, in sam3.OrientInput, _ func(string, int64, int64)) (sam3.OrientResult, error) {
	h.mu.Lock()
	h.orientCalls++
	cb := h.onOrient
	h.mu.Unlock()
	if cb != nil {
		return cb(ctx, in)
	}
	return sam3.OrientResult{}, nil
}

func (h *hookSAM3Engine) DeleteAssets() (sam3.DeleteResult, error) {
	h.mu.Lock()
	h.ready = false
	h.orientReady = false
	h.mu.Unlock()
	return sam3.DeleteResult{}, nil
}

func (h *hookSAM3Engine) counts() (detect, orient int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.detectCalls, h.orientCalls
}

func TestSAM3QueuedOpsCancelledBeforeStart(t *testing.T) {
	const w, h = 400, 240
	leftRect := segment.RotatedRect{Center: segment.Point{X: 100, Y: 120}, Width: 120, Height: 140, Angle: 8}
	rightRect := segment.RotatedRect{Center: segment.Point{X: 300, Y: 120}, Width: 110, Height: 100, Angle: -6}
	instances := []segment.Instance{
		{Label: "photo", Score: 0.91, Grid: makeRectGrid(144, 144, w, h, leftRect)},
		{Label: "card", Score: 0.86, Grid: makeRectGrid(144, 144, w, h, rightRect)},
	}

	waitBackendFence := func(t *testing.T, editor *ui.EditorUI, eng *hookSAM3Engine) {
		t.Helper()
		fence := make(chan struct{}, 1)
		eng.mu.Lock()
		eng.onSetPrecision = func(string) {
			select {
			case fence <- struct{}{}:
			default:
			}
		}
		eng.mu.Unlock()
		// SetSAM3AutoDetect queues SaveAllSettings on backendWorker without
		// touching sam3PendingCancel or CancelSAM3, acting as a pure FIFO fence.
		editor.SetSAM3AutoDetect(false)
		select {
		case <-fence:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for backendWorker FIFO fence")
		}
		eng.mu.Lock()
		eng.onSetPrecision = nil
		eng.mu.Unlock()
	}

	t.Run("queued-detect-cancelled-by-beginTransition-never-runs", func(t *testing.T) {
		a, editor := newTestEditorWithBackend(t)
		scan := writeUIIntegrationScanPNG(t, "sam3-q-det.png", w, h)

		op1Entered := make(chan struct{}, 1)
		releaseOp1 := make(chan struct{})
		eng := &hookSAM3Engine{
			ready:       true,
			orientReady: true,
			device:      "DirectML",
			instances:   instances,
			onDetect: func(ctx context.Context, call int) ([]segment.Instance, error) {
				if call == 1 {
					select {
					case op1Entered <- struct{}{}:
					default:
					}
					// Simulate uninterruptible ONNX CreateSession / Session.Run unwinding.
					<-releaseOp1
					return nil, ctx.Err()
				}
				return instances, nil
			},
		}
		a.sam3.mu.Lock()
		a.sam3.engine = eng
		a.sam3.mu.Unlock()

		editor.SwitchMode("sam3")
		editor.LoadFile(scan)

		editor.SetSyncJobs(false)
		// Start Detect #1 and wait until it is blocked on backendWorker.
		editor.SAM3Detect()
		select {
		case <-op1Entered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Detect #1 to start")
		}

		// Cancel #1 via mode switch (beginTransition), switch back to SAM3,
		// queue Detect #2 behind unwinding #1, then cancel #2 via mode switch
		// (beginTransition) BEFORE #1 finishes unwinding.
		editor.SwitchMode("normal")
		editor.SwitchMode("sam3")
		editor.SAM3Detect()
		editor.SwitchMode("normal")

		close(releaseOp1)
		waitBackendFence(t, editor, eng)

		if detCalls, _ := eng.counts(); detCalls != 1 {
			t.Fatalf("detectCalls = %d, want 1 (cancelled queued Detect #2 must not run)", detCalls)
		}
	})

	t.Run("queued-crop-cancelled-by-beginTransition-never-commits", func(t *testing.T) {
		a, editor := newTestEditorWithBackend(t)
		scan := writeUIIntegrationScanPNG(t, "sam3-q-crop.png", w, h)

		op1Entered := make(chan struct{}, 1)
		releaseOp1 := make(chan struct{})
		eng := &hookSAM3Engine{
			ready:       true,
			orientReady: true,
			device:      "DirectML",
			instances:   instances,
			onOrient: func(ctx context.Context, _ sam3.OrientInput) (sam3.OrientResult, error) {
				select {
				case op1Entered <- struct{}{}:
				default:
				}
				<-releaseOp1
				return sam3.OrientResult{QuarterTurns: 1, Confidence: 0.99}, nil
			},
		}
		a.sam3.mu.Lock()
		a.sam3.engine = eng
		a.sam3.mu.Unlock()

		editor.SwitchMode("sam3")
		editor.LoadFile(scan)
		editor.SetSAM3AutoRotate(true)
		editor.SAM3Detect()

		editor.SetSyncJobs(false)
		// Start Crop #1 -> blocks in Orient on backendWorker.
		editor.SAM3PickObject(0)
		select {
		case <-op1Entered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Crop #1 Orient to start")
		}

		// Cancel Crop #1 via beginTransition, switch back to SAM3 (restores
		// cached objects), queue Crop #2 behind unwinding Crop #1, then cancel
		// Crop #2 via beginTransition BEFORE Crop #1 unwinds.
		editor.SwitchMode("normal")
		editor.SwitchMode("sam3")
		editor.SAM3PickObject(1)
		editor.SwitchMode("normal")

		close(releaseOp1)
		waitBackendFence(t, editor, eng)

		if _, oriCalls := eng.counts(); oriCalls != 1 {
			t.Fatalf("orientCalls = %d, want 1 (cancelled queued Crop #2 must not run)", oriCalls)
		}
		if a.warpedImage != nil {
			t.Fatal("cancelled Crop #1 / queued Crop #2 must not leave warpedImage set")
		}
		if len(a.undoStack) != 0 {
			t.Fatalf("cancelled crops must not push undo entries, got %d", len(a.undoStack))
		}
	})

	t.Run("mode-switch-reset-does-not-falsely-cancel-queued-detect", func(t *testing.T) {
		a, editor := newTestEditorWithBackend(t)
		scan := writeUIIntegrationScanPNG(t, "sam3-q-valid.png", w, h)

		eng := &hookSAM3Engine{
			ready:       true,
			orientReady: true,
			device:      "DirectML",
			instances:   instances,
		}
		a.sam3.mu.Lock()
		a.sam3.engine = eng
		a.sam3.mu.Unlock()

		editor.SwitchMode("normal")
		editor.LoadFile(scan)

		editor.SetSyncJobs(false)
		// SwitchMode("sam3") queues ResetNormal (which calls a.CancelSAM3() on
		// backendWorker); immediately queueing SAM3Detect behind it must NOT
		// be falsely cancelled.
		editor.SwitchMode("sam3")
		editor.SAM3Detect()
		waitBackendFence(t, editor, eng)

		if detCalls, _ := eng.counts(); detCalls != 1 {
			t.Fatalf("detectCalls = %d, want 1 (ResetNormal must not falsely cancel queued Detect)", detCalls)
		}
	})
}

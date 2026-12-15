package app

import (
	"context"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"atropos/internal/patchmatch"
	"atropos/internal/raster"
)

func TestMain(m *testing.M) {
	cfgDir, err := os.MkdirTemp("", "atropos-test-config-*")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("AppData", cfgDir)
	_ = os.Setenv("XDG_CONFIG_HOME", cfgDir)
	if runtime.GOOS == "darwin" {
		_ = os.Setenv("HOME", cfgDir)
	}
	code := m.Run()
	_ = os.RemoveAll(cfgDir)
	os.Exit(code)
}

func TestGetAllSettingsPreservesDefaultsForOmittedFields(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("AppData", cfgDir)
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	if runtime.GOOS == "darwin" {
		t.Setenv("HOME", cfgDir)
	}

	path, err := settingsFilePath()
	if err != nil {
		t.Fatalf("settingsFilePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"touchupBackend":"iopaint","iopaintUrl":"http://127.0.0.1:9999"}`), 0o644); err != nil {
		t.Fatalf("WriteFile partial: %v", err)
	}

	a := NewApp()
	s := a.GetAllSettings()
	if !s.TouchupRemainsActive {
		t.Fatal("expected omitted touchupRemainsActive to preserve default true")
	}
	if !s.PatchMatchGradientBlend {
		t.Fatal("expected omitted patchMatchGradientBlend to preserve default true")
	}
	if !s.StraightEdgeRemainsActive {
		t.Fatal("expected omitted straightEdgeRemainsActive to preserve default true")
	}
	if !s.AutoDetectOnModeSwitch {
		t.Fatal("expected omitted autoDetectOnModeSwitch to preserve default true")
	}
	if !s.DiscCenterCutout {
		t.Fatal("expected omitted discCenterCutout to preserve default true")
	}
	if s.DiscCutoutPercent != 11 {
		t.Fatalf("DiscCutoutPercent = %d, want 11", s.DiscCutoutPercent)
	}
	if s.CornerSettingsVersion != 1 {
		t.Fatalf("CornerSettingsVersion = %d, want 1", s.CornerSettingsVersion)
	}
	if !s.Initialized {
		t.Fatal("expected Initialized = true when settings file exists")
	}

	if err := os.WriteFile(path, []byte(`{"touchupRemainsActive":false,"patchMatchGradientBlend":false}`), 0o644); err != nil {
		t.Fatalf("WriteFile explicit false: %v", err)
	}
	s2 := a.GetAllSettings()
	if s2.TouchupRemainsActive {
		t.Fatal("expected explicit touchupRemainsActive=false to be preserved")
	}
	if s2.PatchMatchGradientBlend {
		t.Fatal("expected explicit patchMatchGradientBlend=false to be preserved")
	}
}

func TestGetAllSettingsAppliesBackendStateOnStartup(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("AppData", cfgDir)
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	if runtime.GOOS == "darwin" {
		t.Setenv("HOME", cfgDir)
	}

	path, err := settingsFilePath()
	if err != nil {
		t.Fatalf("settingsFilePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	cfgJSON := `{
  "touchupBackend": "iopaint",
  "iopaintUrl": "http://127.0.0.1:9001/",
  "patchMatchGradientBlend": false,
  "warpFillMode": "fill",
  "warpFillColor": "#112233",
  "discCenterCutout": false,
  "discCutoutPercent": 25
}`
	if err := os.WriteFile(path, []byte(cfgJSON), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	a := NewApp()
	_ = a.GetAllSettings()

	ts := a.GetTouchupSettings()
	if ts.Backend != "iopaint" || ts.IOPaintURL != "http://127.0.0.1:9001/" {
		t.Fatalf("GetTouchupSettings = %+v, want iopaint + http://127.0.0.1:9001/", ts)
	}
	ws := a.GetWarpSettings()
	if ws.FillMode != "fill" || ws.FillColor != "#112233" {
		t.Fatalf("GetWarpSettings = %+v, want fill + #112233", ws)
	}
	ds := a.GetDiscSettings()
	if ds.CenterCutout || ds.CutoutPercent != 25 {
		t.Fatalf("GetDiscSettings = %+v, want CenterCutout=false CutoutPercent=25", ds)
	}
	if a.patchMatchGradientBlend {
		t.Fatal("expected GetAllSettings on startup to apply patchMatchGradientBlend=false to backend")
	}
}

func TestPatchMatchGradientBlendPropagatesToFills(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("AppData", cfgDir)
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	if runtime.GOOS == "darwin" {
		t.Setenv("HOME", cfgDir)
	}

	origFill := patchMatchFill
	t.Cleanup(func() { patchMatchFill = origFill })

	seenCh := make(chan bool, 4)
	patchMatchFill = func(ctx context.Context, src *image.NRGBA, mask *image.Alpha, _, _ int) (*image.NRGBA, error) {
		seenCh <- patchmatch.GradientBlendEnabled(ctx)
		return raster.CloneNRGBA(src), nil
	}

	a := newTestApp(64, 64)
	host := &touchupEventHost{done: make(chan touchUpDoneEvent, 2)}
	a.host = host
	base := a.GetAllSettings()
	base.TouchupBackend = "patchmatch"
	base.WarpFillMode = "outpaint"

	oobMask := image.NewAlpha(image.Rect(0, 0, 16, 16))
	oobMask.SetAlpha(0, 0, color.Alpha{A: 255})
	oobSrc := image.NewNRGBA(image.Rect(0, 0, 16, 16))

	for idx, want := range []bool{false, true} {
		cfg := base
		cfg.PatchMatchGradientBlend = want
		if err := a.SaveAllSettings(cfg); err != nil {
			t.Fatalf("SaveAllSettings(%v): %v", want, err)
		}

		if _, err := a.TouchUpApplyStrokes(TouchUpStrokeRequest{
			RequestID:  uint64(idx + 1),
			Points:     []TouchUpPoint{{X: 20, Y: 20}},
			BrushSize:  8,
			PatchSize:  5,
			Iterations: 1,
		}); err != nil {
			t.Fatalf("TouchUpApplyStrokes(%v): %v", want, err)
		}
		select {
		case ev := <-host.done:
			if ev.Error != "" || ev.Cancelled {
				t.Fatalf("TouchUpApplyStrokes(%v) event = %+v", want, ev)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("TouchUpApplyStrokes(%v) timed out", want)
		}
		select {
		case got := <-seenCh:
			if got != want {
				t.Fatalf("TouchUpApplyStrokes gradientBlend=%v: got %v, want %v", want, got, want)
			}
		default:
			t.Fatalf("TouchUpApplyStrokes gradientBlend=%v: patchMatchFill was not called", want)
		}

		if _, err := a.applyWarpFillContext(context.Background(), oobSrc, oobMask); err != nil {
			t.Fatalf("applyWarpFillContext(%v): %v", want, err)
		}
		select {
		case got := <-seenCh:
			if got != want {
				t.Fatalf("applyWarpFillContext gradientBlend=%v: got %v, want %v", want, got, want)
			}
		default:
			t.Fatalf("applyWarpFillContext gradientBlend=%v: patchMatchFill was not called", want)
		}
	}
}

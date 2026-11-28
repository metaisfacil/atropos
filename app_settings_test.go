package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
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

	if err := os.WriteFile(path, []byte(`{"touchupRemainsActive":false}`), 0o644); err != nil {
		t.Fatalf("WriteFile explicit false: %v", err)
	}
	s2 := a.GetAllSettings()
	if s2.TouchupRemainsActive {
		t.Fatal("expected explicit touchupRemainsActive=false to be preserved")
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
}

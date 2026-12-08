package archlint

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve archlint test path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestRepositoryArchitecturalInvariants(t *testing.T) {
	root := repoRoot(t)
	vs, err := CheckAll(root)
	if err != nil {
		t.Fatalf("archlint failed to run: %v", err)
	}
	for _, v := range vs {
		t.Errorf("%s", v.String())
	}
}

func writeFixture(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestArchlintDetectsViolations verifies that the AST and boundary lint rules
// actually fire on broken fixtures instead of passing vacuously.
func TestArchlintDetectsViolations(t *testing.T) {
	tmp := t.TempDir()
	writeFixture(t, tmp, "go.mod", "module atropos\nrequire gocv.io/x/gocv v0.35.0\n")
	writeFixture(t, tmp, "extra_root.go", "package main\nimport _ \"atropos/internal/imageops\"\n")
	writeFixture(t, tmp, "internal/app/bad.go", `package app
import (
	_ "gioui.org/app"
	"atropos/internal/patchmatch"
)
type App struct{ originalImage, currentImage, warpedImage *int }
func (a *App) BadEdit() { a.originalImage = nil; a.originalImage.SetNRGBA(0, 0, nil) }
func (a *App) SaveImage() { _ = a.currentImage }
func (a *App) SetLevels() { a.saveUndo() }
func (a *App) applyWarpFill() { _, _ = patchmatch.Fill(nil, nil, nil, 0, 0); a.iopaintFill() }
`)
	writeFixture(t, tmp, "internal/app/calibration.go", `package app
func (a *App) CalibrationBad() { _ = a.previewAssets; _ = a.originalImage }
`)
	writeFixture(t, tmp, "ui/bad.go", `package ui
import (
	"image/jpeg"
	"gioui.org/io/key"
	"gioui.org/op/paint"
)
type EditorUI struct{ anyEditorFocused bool; mode string }
func (e *EditorUI) layoutBad() { _ = paint.NewImageOp(nil); _, _ = jpeg.Decode(nil); e.RenderPreviewViewport() }
func (e *EditorUI) layoutRoot() { e.processGlobalShortcuts(); e.layoutSidebar(); e.layoutModals(); e.anyEditorFocused = false }
func (e *EditorUI) processGlobalShortcuts() { _ = key.Filter{Name: "A", Optional: key.ModCtrl} }
func (e *EditorUI) handleModeSwitch(nextMode string) { e.runBackend(func() { e.mode = nextMode }) }
func (e *EditorUI) handleEditorKeyDown(ke key.Event) { _ = ke }
`)

	vs, err := CheckAll(tmp)
	if err != nil {
		t.Fatalf("CheckAll(fixture): %v", err)
	}
	gotRules := map[string]bool{}
	for _, v := range vs {
		gotRules[v.Rule] = true
	}
	expectedRules := []string{
		"PackageBoundaries",
		"ThinMainPackage",
		"PureGoImageDeps",
		"OriginalImageImmutable",
		"SaveImageReadsOnlyWarpedImage",
		"CalibrationIsolation",
		"PatchMatchIndirectionAndWarpFill",
		"SetLevelsNeverCallsSaveUndo",
		"ResetPathsCancelAndClear",
		"NoPerFrameNewImageOp",
		"InProcessPreviewResolution",
		"LayoutRootOrder",
		"ShortcutFilterOptionalModifiers",
		"ModeSwitchSyncModeUpdate",
		"HandleEditorKeyDownGuardsEntry",
	}
	for _, rule := range expectedRules {
		if !gotRules[rule] {
			var lines []string
			for _, v := range vs {
				lines = append(lines, v.String())
			}
			t.Errorf("expected violation for rule %s; got:\n%s", rule, strings.Join(lines, "\n"))
		}
	}
}

func TestArchlintClosesFalseNegativeGaps(t *testing.T) {
	tmp := t.TempDir()
	writeFixture(t, tmp, "internal/app/gaps.go", `package app
import "image/draw"
type img struct{ Pix []byte }
type App struct {
	originalImage *img
	warpedImage, levelsBaseImage, descreenBaseImage, descreenResultImage, undoStack, redoStack *int
}
func (a *App) BadCopy() { copy(a.originalImage.Pix, []byte{1}) }
func (a *App) BadDraw() { draw.Draw(a.originalImage, nil, nil, nil, 0) }
func (a *App) SetLevels() { a.levelsHelper() }
func (a *App) levelsHelper() { a.saveUndo() }
func (a *App) SkipCrop() {
	a.redoStack = nil
	a.cancelTouchup()
	a.CancelCornerDetect()
	a.CancelSAM3()
	a.descreenBaseImage = nil
	a.descreenResultImage = nil
}
`)
	writeFixture(t, tmp, "ui/gaps.go", `package ui
import "gioui.org/io/key"
type EditorUI struct{}
func (e *EditorUI) hasOpenModal() bool { return false }
func (e *EditorUI) handleEditorKeyDown(ke key.Event) {
	if ke.State == key.Press && !e.hasOpenModal() {
		return
	}
}
`)

	vsOrig, err := CheckOriginalImageImmutable(tmp)
	if err != nil || len(vsOrig) != 2 {
		t.Fatalf("CheckOriginalImageImmutable: want 2 violations (copy + draw.Draw), got %d (err=%v): %v", len(vsOrig), err, vsOrig)
	}
	vsLevels, err := CheckSetLevelsNeverCallsSaveUndo(tmp)
	if err != nil || len(vsLevels) != 1 {
		t.Fatalf("CheckSetLevelsNeverCallsSaveUndo: want 1 helper violation, got %d (err=%v): %v", len(vsLevels), err, vsLevels)
	}
	vsReset, err := CheckResetPathsCancelAndClear(tmp)
	if err != nil {
		t.Fatalf("CheckResetPathsCancelAndClear: %v", err)
	}
	foundOrder, foundLevelsBase := false, false
	for _, v := range vsReset {
		if strings.Contains(v.Message, "SkipCrop must call cancelTouchup() before mutating redoStack") {
			foundOrder = true
		}
		if strings.Contains(v.Message, "SkipCrop must clear levelsBaseImage to nil") {
			foundLevelsBase = true
		}
	}
	if !foundOrder || !foundLevelsBase {
		t.Fatalf("CheckResetPathsCancelAndClear missed ordering/levelsBaseImage on SkipCrop: %v", vsReset)
	}
	vsKey, err := CheckHandleEditorKeyDownGuardsEntry(tmp)
	if err != nil || len(vsKey) != 2 {
		t.Fatalf("CheckHandleEditorKeyDownGuardsEntry: inverted/AND guard must trigger 2 violations, got %d (err=%v): %v", len(vsKey), err, vsKey)
	}
}

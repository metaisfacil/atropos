// Package archlint implements static AST and package-dependency checks that
// enforce Atropos's architectural invariants as executable tests rather than
// unstructured prose.
package archlint

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Violation describes a single architectural lint failure.
type Violation struct {
	Rule    string
	File    string
	Line    int
	Message string
}

func (v Violation) String() string {
	if v.Line > 0 {
		return fmt.Sprintf("%s:%d: [%s] %s", v.File, v.Line, v.Rule, v.Message)
	}
	if v.File != "" {
		return fmt.Sprintf("%s: [%s] %s", v.File, v.Rule, v.Message)
	}
	return fmt.Sprintf("[%s] %s", v.Rule, v.Message)
}

type parsedFile struct {
	relPath string
	fset    *token.FileSet
	file    *ast.File
}

// CheckAll runs every architectural lint rule against the repository rooted at root.
func CheckAll(root string) ([]Violation, error) {
	var all []Violation
	checks := []func(string) ([]Violation, error){
		CheckPackageBoundaries,
		CheckThinMainPackage,
		CheckPureGoImageDeps,
		CheckOriginalImageImmutable,
		CheckSaveImageReadsOnlyWarpedImage,
		CheckCalibrationIsolation,
		CheckPatchMatchIndirectionAndWarpFill,
		CheckSetLevelsNeverCallsSaveUndo,
		CheckResetPathsCancelAndClear,
		CheckNoPerFrameNewImageOp,
		CheckInProcessPreviewResolution,
		CheckLayoutRootOrder,
		CheckShortcutFilterOptionalModifiers,
		CheckModeSwitchSyncModeUpdate,
		CheckHandleEditorKeyDownGuardsEntry,
	}
	for _, fn := range checks {
		vs, err := fn(root)
		if err != nil {
			return nil, err
		}
		all = append(all, vs...)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].File != all[j].File {
			return all[i].File < all[j].File
		}
		if all[i].Line != all[j].Line {
			return all[i].Line < all[j].Line
		}
		return all[i].Rule < all[j].Rule
	})
	return all, nil
}

func hasOptInBuildTag(f *ast.File) bool {
	for _, cg := range f.Comments {
		if cg.Pos() > f.Package {
			break
		}
		for _, c := range cg.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}
			expr, err := constraint.Parse(c.Text)
			if err != nil {
				continue
			}
			// Check whether the file is active under at least one standard OS/arch
			// combination without any custom opt-in build tags.
			active := false
			for _, osTag := range []string{"windows", "linux", "darwin"} {
				for _, archTag := range []string{"amd64", "arm64"} {
					if expr.Eval(func(tag string) bool {
						if tag == osTag || tag == archTag || strings.HasPrefix(tag, "go1.") {
							return true
						}
						if tag == "unix" && (osTag == "linux" || osTag == "darwin") {
							return true
						}
						return false
					}) {
						active = true
						break
					}
				}
				if active {
					break
				}
			}
			if !active {
				return true
			}
		}
	}
	return false
}

func parseDirNonTest(root, relDir string) ([]parsedFile, error) {
	absDir := filepath.Join(root, filepath.FromSlash(relDir))
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return nil, err
	}
	var out []parsedFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		full := filepath.Join(absDir, e.Name())
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, full, nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", full, err)
		}
		if hasOptInBuildTag(af) {
			continue
		}
		rel := filepath.ToSlash(filepath.Join(relDir, e.Name()))
		out = append(out, parsedFile{relPath: rel, fset: fset, file: af})
	}
	return out, nil
}

func walkNonTestGo(root, relRoot string) ([]parsedFile, error) {
	absRoot := filepath.Join(root, filepath.FromSlash(relRoot))
	var out []parsedFile
	err := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if hasOptInBuildTag(af) {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		out = append(out, parsedFile{relPath: filepath.ToSlash(rel), fset: fset, file: af})
		return nil
	})
	return out, err
}

func importPath(spec *ast.ImportSpec) string {
	s, err := strconv.Unquote(spec.Path.Value)
	if err != nil {
		return strings.Trim(spec.Path.Value, `"`)
	}
	return s
}

func lineOf(fset *token.FileSet, pos token.Pos) int {
	if pos == token.NoPos {
		return 0
	}
	return fset.Position(pos).Line
}

// CheckPackageBoundaries ensures backend and image-processing packages remain
// decoupled from Gio, zenity, and package ui, and that pure internal packages
// do not import internal/app.
func CheckPackageBoundaries(root string) ([]Violation, error) {
	files, err := walkNonTestGo(root, "internal")
	if err != nil {
		return nil, err
	}
	var vs []Violation
	for _, pf := range files {
		pkgDir := filepath.ToSlash(filepath.Dir(pf.relPath))
		for _, imp := range pf.file.Imports {
			p := importPath(imp)
			if strings.HasPrefix(p, "gioui.org/") || p == "gioui.org" ||
				strings.HasPrefix(p, "github.com/ncruces/zenity") ||
				p == "atropos/ui" || strings.HasPrefix(p, "atropos/ui/") {
				vs = append(vs, Violation{
					Rule:    "PackageBoundaries",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, imp.Pos()),
					Message: fmt.Sprintf("internal package must not import UI/dialog dependency %q; interact through AppHost", p),
				})
			}
			if pkgDir != "internal/app" && pkgDir != "internal/archlint" &&
				(p == "atropos/internal/app" || strings.HasPrefix(p, "atropos/internal/app/")) {
				vs = append(vs, Violation{
					Rule:    "PackageBoundaries",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, imp.Pos()),
					Message: fmt.Sprintf("decoupled package %s must not import %q", pkgDir, p),
				})
			}
		}
	}
	return vs, nil
}

// CheckThinMainPackage ensures the root package main stays a thin composition
// layer containing only main.go and assets_embed.go with no processing imports.
func CheckThinMainPackage(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, ".")
	if err != nil {
		return nil, err
	}
	allowedFiles := map[string]bool{
		"main.go":         true,
		"assets_embed.go": true,
	}
	allowedInternal := map[string]bool{
		"atropos/internal/app": true,
	}
	var vs []Violation
	for _, pf := range files {
		base := filepath.Base(pf.relPath)
		if !allowedFiles[base] {
			vs = append(vs, Violation{
				Rule:    "ThinMainPackage",
				File:    pf.relPath,
				Line:    1,
				Message: fmt.Sprintf("unexpected root package file %q; put backend logic under internal/", base),
			})
		}
		for _, imp := range pf.file.Imports {
			p := importPath(imp)
			if strings.HasPrefix(p, "atropos/internal/") && !allowedInternal[p] {
				vs = append(vs, Violation{
					Rule:    "ThinMainPackage",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, imp.Pos()),
					Message: fmt.Sprintf("package main must not import internal processing package %q directly", p),
				})
			}
		}
	}
	return vs, nil
}

// CheckPureGoImageDeps ensures go.mod does not pull in OpenCV or third-party
// image-processing libraries, and restricts golang.org/x/image to internal/app I/O.
func CheckPureGoImageDeps(root string) ([]Violation, error) {
	var vs []Violation
	modBytes, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	forbiddenModules := []string{
		"gocv.io/",
		"github.com/h2non/bimg",
		"github.com/davidbyttow/govips",
		"github.com/disintegration/imaging",
		"github.com/fogleman/gg",
		"github.com/nfnt/resize",
		"github.com/anthonynsimon/bild",
		"gopkg.in/gographics/imagick",
	}
	lines := strings.Split(string(modBytes), "\n")
	for i, line := range lines {
		for _, mod := range forbiddenModules {
			if strings.Contains(line, mod) {
				vs = append(vs, Violation{
					Rule:    "PureGoImageDeps",
					File:    "go.mod",
					Line:    i + 1,
					Message: fmt.Sprintf("forbidden external image library %q", mod),
				})
			}
		}
	}

	files, err := walkNonTestGo(root, "internal")
	if err != nil {
		return nil, err
	}
	for _, pf := range files {
		pkgDir := filepath.ToSlash(filepath.Dir(pf.relPath))
		if pkgDir == "internal/app" {
			continue
		}
		for _, imp := range pf.file.Imports {
			p := importPath(imp)
			if strings.HasPrefix(p, "golang.org/x/image/") {
				vs = append(vs, Violation{
					Rule:    "PureGoImageDeps",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, imp.Pos()),
					Message: fmt.Sprintf("golang.org/x/image is restricted to BMP/TIFF codec I/O in internal/app, not %s", pkgDir),
				})
			}
		}
	}
	return vs, nil
}

func isSelectorNamed(expr ast.Expr, field string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == field
}

// CheckOriginalImageImmutable verifies that App.originalImage is only assigned
// inside the document-load/promote methods and is never mutated in place.
func CheckOriginalImageImmutable(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "internal/app")
	if err != nil {
		return nil, err
	}
	allowedAssigners := map[string]bool{
		"LoadImage":              true,
		"LoadImageBytes":         true,
		"LoadImageFromClipboard": true,
		"RecropImage":            true,
		"CompositorLoadResult":   true,
	}
	var vs []Violation
	for _, pf := range files {
		for _, decl := range pf.file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fnName := fd.Name.Name
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.AssignStmt:
					for _, lhs := range node.Lhs {
						if isSelectorNamed(lhs, "originalImage") && !allowedAssigners[fnName] {
							vs = append(vs, Violation{
								Rule:    "OriginalImageImmutable",
								File:    pf.relPath,
								Line:    lineOf(pf.fset, lhs.Pos()),
								Message: fmt.Sprintf("%s must not assign originalImage", fnName),
							})
						}
						if idx, ok := lhs.(*ast.IndexExpr); ok {
							if sel, ok := idx.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Pix" && isSelectorNamed(sel.X, "originalImage") {
								vs = append(vs, Violation{
									Rule:    "OriginalImageImmutable",
									File:    pf.relPath,
									Line:    lineOf(pf.fset, lhs.Pos()),
									Message: fmt.Sprintf("%s must not mutate originalImage.Pix in place", fnName),
								})
							}
						}
					}
				case *ast.CallExpr:
					if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
						if strings.HasPrefix(sel.Sel.Name, "Set") && isSelectorNamed(sel.X, "originalImage") {
							vs = append(vs, Violation{
								Rule:    "OriginalImageImmutable",
								File:    pf.relPath,
								Line:    lineOf(pf.fset, node.Pos()),
								Message: fmt.Sprintf("%s must not call %s on originalImage", fnName, sel.Sel.Name),
							})
						}
						// Catch draw.Draw(a.originalImage, ...) / draw.DrawMask(a.originalImage, ...).
						if (sel.Sel.Name == "Draw" || sel.Sel.Name == "DrawMask") && len(node.Args) > 0 && isSelectorNamed(node.Args[0], "originalImage") {
							vs = append(vs, Violation{
								Rule:    "OriginalImageImmutable",
								File:    pf.relPath,
								Line:    lineOf(pf.fset, node.Pos()),
								Message: fmt.Sprintf("%s must not draw into originalImage", fnName),
							})
						}
					}
					// Catch copy(a.originalImage.Pix[...], ...) and clear(a.originalImage.Pix[...]).
					if id, ok := node.Fun.(*ast.Ident); ok && (id.Name == "copy" || id.Name == "clear") && len(node.Args) > 0 && isOriginalImagePixExpr(node.Args[0]) {
						vs = append(vs, Violation{
							Rule:    "OriginalImageImmutable",
							File:    pf.relPath,
							Line:    lineOf(pf.fset, node.Pos()),
							Message: fmt.Sprintf("%s must not mutate originalImage.Pix via %s()", fnName, id.Name),
						})
					}
				}
				return true
			})
		}
	}
	return vs, nil
}

func isOriginalImagePixExpr(expr ast.Expr) bool {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.SliceExpr:
			expr = e.X
		case *ast.SelectorExpr:
			return e.Sel.Name == "Pix" && isSelectorNamed(e.X, "originalImage")
		default:
			return false
		}
	}
}

func findAppMethod(files []parsedFile, name string) (parsedFile, *ast.FuncDecl, bool) {
	for _, pf := range files {
		for _, decl := range pf.file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Name.Name != name || fd.Recv == nil {
				continue
			}
			return pf, fd, true
		}
	}
	return parsedFile{}, nil, false
}

// CheckSaveImageReadsOnlyWarpedImage verifies SaveImage reads warpedImage and
// never falls back to currentImage, originalImage, or workingImage().
func CheckSaveImageReadsOnlyWarpedImage(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "internal/app")
	if err != nil {
		return nil, err
	}
	pf, fd, ok := findAppMethod(files, "SaveImage")
	if !ok {
		return []Violation{{Rule: "SaveImageReadsOnlyWarpedImage", Message: "(*App).SaveImage not found"}}, nil
	}
	var vs []Violation
	readsWarped := false
	forbidden := map[string]bool{
		"currentImage":  true,
		"originalImage": true,
		"workingImage":  true,
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if sel.Sel.Name == "warpedImage" {
			readsWarped = true
		}
		if forbidden[sel.Sel.Name] {
			vs = append(vs, Violation{
				Rule:    "SaveImageReadsOnlyWarpedImage",
				File:    pf.relPath,
				Line:    lineOf(pf.fset, sel.Pos()),
				Message: fmt.Sprintf("SaveImage must read only warpedImage, not %s", sel.Sel.Name),
			})
		}
		return true
	})
	if !readsWarped {
		vs = append(vs, Violation{
			Rule:    "SaveImageReadsOnlyWarpedImage",
			File:    pf.relPath,
			Line:    lineOf(pf.fset, fd.Pos()),
			Message: "SaveImage must read warpedImage",
		})
	}
	return vs, nil
}

// CheckCalibrationIsolation ensures calibration.go never touches active
// document state or registers scans into the main previewAssets store.
func CheckCalibrationIsolation(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "internal/app")
	if err != nil {
		return nil, err
	}
	forbidden := map[string]bool{
		"originalImage":       true,
		"currentImage":        true,
		"warpedImage":         true,
		"previewAssets":       true,
		"imagePreviewURL":     true,
		"undoStack":           true,
		"redoStack":           true,
		"levelsBaseImage":     true,
		"descreenBaseImage":   true,
		"descreenResultImage": true,
		"discBaseImage":       true,
		"detectedCorners":     true,
		"selectedCorners":     true,
		"lines":               true,
		"sam3":                true,
	}
	var vs []Violation
	for _, pf := range files {
		if filepath.Base(pf.relPath) != "calibration.go" {
			continue
		}
		ast.Inspect(pf.file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if forbidden[sel.Sel.Name] {
				vs = append(vs, Violation{
					Rule:    "CalibrationIsolation",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, sel.Pos()),
					Message: fmt.Sprintf("calibration.go must remain isolated from active state field/method %q", sel.Sel.Name),
				})
			}
			return true
		})
	}
	return vs, nil
}

// CheckPatchMatchIndirectionAndWarpFill enforces that internal/app invokes
// PatchMatch only through the patchMatchFill variable and that applyWarpFill
// never routes out-of-bounds warp fill to IOPaint.
func CheckPatchMatchIndirectionAndWarpFill(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "internal/app")
	if err != nil {
		return nil, err
	}
	var vs []Violation
	for _, pf := range files {
		ast.Inspect(pf.file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "patchmatch" &&
				(sel.Sel.Name == "Fill" || sel.Sel.Name == "FillBounds" || sel.Sel.Name == "FillROI") {
				vs = append(vs, Violation{
					Rule:    "PatchMatchIndirectionAndWarpFill",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, call.Pos()),
					Message: fmt.Sprintf("do not call patchmatch.%s directly from internal/app; call through patchMatchFill", sel.Sel.Name),
				})
			}
			return true
		})
	}
	if pf, fd, ok := findAppMethod(files, "applyWarpFill"); ok {
		calledPatchMatch := false
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "patchMatchFill" {
				calledPatchMatch = true
			}
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "iopaintFill" {
				vs = append(vs, Violation{
					Rule:    "PatchMatchIndirectionAndWarpFill",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, sel.Pos()),
					Message: "applyWarpFill must use PatchMatch, never iopaintFill",
				})
			}
			return true
		})
		if !calledPatchMatch {
			vs = append(vs, Violation{
				Rule:    "PatchMatchIndirectionAndWarpFill",
				File:    pf.relPath,
				Line:    lineOf(pf.fset, fd.Pos()),
				Message: "applyWarpFill must invoke patchMatchFill for outpaint fill",
			})
		}
	}
	return vs, nil
}

// CheckSetLevelsNeverCallsSaveUndo ensures SetLevels remains non-committing so
// slider drags cannot flood undo history (including via (*App) helpers, except
// discSelectionLevels which intentionally bakes whole-disc levels once per
// selection transition before clearing postDiscBlack/White).
func CheckSetLevelsNeverCallsSaveUndo(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "internal/app")
	if err != nil {
		return nil, err
	}
	pf, fd, ok := findAppMethod(files, "SetLevels")
	if !ok {
		return []Violation{{Rule: "SetLevelsNeverCallsSaveUndo", Message: "(*App).SetLevels not found"}}, nil
	}
	// discSelectionLevels is the single guarded once-per-bake transition from
	// whole-disc levels into a selection-scoped levels edit.
	allowedHelpers := map[string]bool{
		"discSelectionLevels": true,
	}
	var vs []Violation
	visited := map[string]bool{"SetLevels": true}
	var walk func(curPF parsedFile, curFD *ast.FuncDecl)
	walk = func(curPF parsedFile, curFD *ast.FuncDecl) {
		curName := curFD.Name.Name
		recvName := methodRecvName(curFD)
		ast.Inspect(curFD.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			recvID, ok := sel.X.(*ast.Ident)
			if !ok || recvID.Name != recvName {
				return true
			}
			target := sel.Sel.Name
			if target == "saveUndo" || target == "saveDiscRotationUndo" {
				via := ""
				if curName != "SetLevels" {
					via = fmt.Sprintf(" via helper %s", curName)
				}
				vs = append(vs, Violation{
					Rule:    "SetLevelsNeverCallsSaveUndo",
					File:    curPF.relPath,
					Line:    lineOf(curPF.fset, call.Pos()),
					Message: fmt.Sprintf("SetLevels must not call %s%s (slider ticks would flood undoStack)", target, via),
				})
				return true
			}
			if !allowedHelpers[target] && !visited[target] {
				if hPF, hFD, found := findAppMethod(files, target); found {
					visited[target] = true
					walk(hPF, hFD)
				}
			}
			return true
		})
	}
	walk(pf, fd)
	return vs, nil
}

func methodRecvName(fd *ast.FuncDecl) string {
	if fd == nil || fd.Recv == nil || len(fd.Recv.List) == 0 || len(fd.Recv.List[0].Names) == 0 {
		return ""
	}
	return fd.Recv.List[0].Names[0].Name
}

func firstMethodCallPos(body *ast.BlockStmt, name string) token.Pos {
	pos := token.NoPos
	ast.Inspect(body, func(n ast.Node) bool {
		if pos != token.NoPos {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
			pos = call.Pos()
			return false
		}
		return true
	})
	return pos
}

func firstFieldAssignPos(body *ast.BlockStmt, field string) token.Pos {
	pos := token.NoPos
	ast.Inspect(body, func(n ast.Node) bool {
		if pos != token.NoPos {
			return false
		}
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, lhs := range as.Lhs {
			if isSelectorNamed(lhs, field) {
				pos = lhs.Pos()
				return false
			}
		}
		return true
	})
	return pos
}

func bodyCallsMethod(body *ast.BlockStmt, name string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
			found = true
			return false
		}
		return true
	})
	return found
}

func bodyAssignsFieldNil(body *ast.BlockStmt, field string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range as.Lhs {
			if !isSelectorNamed(lhs, field) || i >= len(as.Rhs) {
				continue
			}
			if id, ok := as.Rhs[i].(*ast.Ident); ok && id.Name == "nil" {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// CheckResetPathsCancelAndClear ensures all load, recrop, compositor-load,
// mode-reset, and SkipCrop paths funnel through canonical cancellation and
// session-clearing invariants.
func CheckResetPathsCancelAndClear(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "internal/app")
	if err != nil {
		return nil, err
	}
	var vs []Violation

	for _, loadMethod := range []string{"LoadImage", "LoadImageBytes", "LoadImageFromClipboard", "RecropImage", "CompositorLoadResult"} {
		pf, fd, ok := findAppMethod(files, loadMethod)
		if !ok {
			vs = append(vs, Violation{Rule: "ResetPathsCancelAndClear", Message: fmt.Sprintf("missing load method %s", loadMethod)})
			continue
		}
		if !bodyCallsMethod(fd.Body, "resetPipelineState") {
			vs = append(vs, Violation{
				Rule:    "ResetPathsCancelAndClear",
				File:    pf.relPath,
				Line:    lineOf(pf.fset, fd.Pos()),
				Message: fmt.Sprintf("%s must call resetPipelineState()", loadMethod),
			})
		}
	}

	if pf, fd, ok := findAppMethod(files, "resetPipelineState"); ok {
		for _, reqCall := range []string{"cancelTouchup", "CancelCornerDetect", "CancelSAM3", "clearSAM3Detections", "resetDiscFields"} {
			if !bodyCallsMethod(fd.Body, reqCall) {
				vs = append(vs, Violation{
					Rule:    "ResetPathsCancelAndClear",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, fd.Pos()),
					Message: fmt.Sprintf("resetPipelineState must call %s()", reqCall),
				})
			}
		}
		for _, field := range []string{"warpedImage", "levelsBaseImage", "descreenBaseImage", "descreenResultImage", "undoStack", "redoStack"} {
			if !bodyAssignsFieldNil(fd.Body, field) {
				vs = append(vs, Violation{
					Rule:    "ResetPathsCancelAndClear",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, fd.Pos()),
					Message: fmt.Sprintf("resetPipelineState must clear %s to nil", field),
				})
			}
		}
	} else {
		vs = append(vs, Violation{Rule: "ResetPathsCancelAndClear", Message: "missing (*App).resetPipelineState"})
	}

	for _, resetMethod := range []string{"ResetCorners", "ResetDisc", "ClearLines", "ResetNormal", "ResetSAM3"} {
		pf, fd, ok := findAppMethod(files, resetMethod)
		if !ok {
			vs = append(vs, Violation{Rule: "ResetPathsCancelAndClear", Message: fmt.Sprintf("missing reset method %s", resetMethod)})
			continue
		}
		if !bodyCallsMethod(fd.Body, "resetModeState") {
			vs = append(vs, Violation{
				Rule:    "ResetPathsCancelAndClear",
				File:    pf.relPath,
				Line:    lineOf(pf.fset, fd.Pos()),
				Message: fmt.Sprintf("%s must call resetModeState()", resetMethod),
			})
		}
	}

	if pf, fd, ok := findAppMethod(files, "resetModeState"); ok {
		cancelPos := firstMethodCallPos(fd.Body, "cancelTouchup")
		for _, reqCall := range []string{"cancelTouchup", "CancelCornerDetect", "CancelSAM3"} {
			if !bodyCallsMethod(fd.Body, reqCall) {
				vs = append(vs, Violation{
					Rule:    "ResetPathsCancelAndClear",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, fd.Pos()),
					Message: fmt.Sprintf("resetModeState must call %s()", reqCall),
				})
			}
		}
		for _, field := range []string{"warpedImage", "levelsBaseImage", "descreenBaseImage", "descreenResultImage", "undoStack", "redoStack"} {
			if !bodyAssignsFieldNil(fd.Body, field) {
				vs = append(vs, Violation{
					Rule:    "ResetPathsCancelAndClear",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, fd.Pos()),
					Message: fmt.Sprintf("resetModeState must clear %s to nil", field),
				})
			} else if assignPos := firstFieldAssignPos(fd.Body, field); cancelPos != token.NoPos && assignPos != token.NoPos && assignPos < cancelPos {
				vs = append(vs, Violation{
					Rule:    "ResetPathsCancelAndClear",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, assignPos),
					Message: fmt.Sprintf("resetModeState must call cancelTouchup() before mutating %s", field),
				})
			}
		}
	} else {
		vs = append(vs, Violation{Rule: "ResetPathsCancelAndClear", Message: "missing (*App).resetModeState"})
	}

	if pf, fd, ok := findAppMethod(files, "SkipCrop"); ok {
		cancelPos := firstMethodCallPos(fd.Body, "cancelTouchup")
		for _, reqCall := range []string{"cancelTouchup", "CancelCornerDetect", "CancelSAM3"} {
			if !bodyCallsMethod(fd.Body, reqCall) {
				vs = append(vs, Violation{
					Rule:    "ResetPathsCancelAndClear",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, fd.Pos()),
					Message: fmt.Sprintf("SkipCrop must call %s()", reqCall),
				})
			}
		}
		for _, field := range []string{"levelsBaseImage", "descreenBaseImage", "descreenResultImage", "redoStack"} {
			if !bodyAssignsFieldNil(fd.Body, field) {
				vs = append(vs, Violation{
					Rule:    "ResetPathsCancelAndClear",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, fd.Pos()),
					Message: fmt.Sprintf("SkipCrop must clear %s to nil", field),
				})
			} else if assignPos := firstFieldAssignPos(fd.Body, field); cancelPos != token.NoPos && assignPos != token.NoPos && assignPos < cancelPos {
				vs = append(vs, Violation{
					Rule:    "ResetPathsCancelAndClear",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, assignPos),
					Message: fmt.Sprintf("SkipCrop must call cancelTouchup() before mutating %s", field),
				})
			}
		}
	} else {
		vs = append(vs, Violation{Rule: "ResetPathsCancelAndClear", Message: "missing (*App).SkipCrop"})
	}

	return vs, nil
}

// CheckNoPerFrameNewImageOp forbids calling paint.NewImageOp inside Gio layout
// or draw paths outside explicit cached raster/thumbnail/icon builders.
func CheckNoPerFrameNewImageOp(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "ui")
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{
		"initAppIcon":                true,
		"buildViewportRaster":        true,
		"drawDetectedCornersOverlay": true,
		"buildDiscShiftLiveLayer":    true,
		"computeOverlay":             true,
		"buildSAM3ThumbOps":          true,
		"checkerboardTileOp":         true,
	}
	var vs []Violation
	for _, pf := range files {
		for _, decl := range pf.file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || allowed[fd.Name.Name] {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "NewImageOp" {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "paint" {
						vs = append(vs, Violation{
							Rule:    "NoPerFrameNewImageOp",
							File:    pf.relPath,
							Line:    lineOf(pf.fset, call.Pos()),
							Message: fmt.Sprintf("%s must not call paint.NewImageOp directly; cache ImageOp entries instead", fd.Name.Name),
						})
					}
				}
				return true
			})
		}
	}
	return vs, nil
}

// CheckInProcessPreviewResolution enforces that package ui resolves preview
// *image.NRGBA pointers directly in-process instead of doing JPEG round-trips.
func CheckInProcessPreviewResolution(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "ui")
	if err != nil {
		return nil, err
	}
	var vs []Violation
	for _, pf := range files {
		ast.Inspect(pf.file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "RenderPreviewViewport" || sel.Sel.Name == "RenderCalibrationPreviewViewport" {
				vs = append(vs, Violation{
					Rule:    "InProcessPreviewResolution",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, call.Pos()),
					Message: fmt.Sprintf("ui must use ResolvePreviewImage/ResolveCalibrationImage instead of %s", sel.Sel.Name),
				})
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "jpeg" && sel.Sel.Name == "Decode" {
				vs = append(vs, Violation{
					Rule:    "InProcessPreviewResolution",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, call.Pos()),
					Message: "ui must not decode preview JPEGs; use in-process *image.NRGBA resolution",
				})
			}
			return true
		})
	}
	return vs, nil
}

// CheckLayoutRootOrder enforces that EditorUI.layoutRoot resets
// anyEditorFocused = false at the top of the frame and runs
// processGlobalShortcuts(gtx) after laying out sidebar, viewport, and modals.
func CheckLayoutRootOrder(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "ui")
	if err != nil {
		return nil, err
	}
	pf, fd, ok := findAppMethod(files, "layoutRoot")
	if !ok {
		return []Violation{{Rule: "LayoutRootOrder", Message: "(*EditorUI).layoutRoot not found"}}, nil
	}
	resetPos := token.NoPos
	sidebarPos := token.NoPos
	modalsPos := token.NoPos
	shortcutsPos := token.NoPos

	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if isSelectorNamed(lhs, "anyEditorFocused") && i < len(node.Rhs) {
					if id, ok := node.Rhs[i].(*ast.Ident); ok && id.Name == "false" && resetPos == token.NoPos {
						resetPos = node.Pos()
					}
				}
			}
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "layoutSidebar":
					if sidebarPos == token.NoPos {
						sidebarPos = node.Pos()
					}
				case "layoutModals":
					if modalsPos == token.NoPos {
						modalsPos = node.Pos()
					}
				case "processGlobalShortcuts":
					if shortcutsPos == token.NoPos {
						shortcutsPos = node.Pos()
					}
				}
			}
		}
		return true
	})

	var vs []Violation
	if resetPos == token.NoPos {
		vs = append(vs, Violation{Rule: "LayoutRootOrder", File: pf.relPath, Line: lineOf(pf.fset, fd.Pos()), Message: "layoutRoot must reset anyEditorFocused = false at the top of the frame"})
	}
	if shortcutsPos == token.NoPos {
		vs = append(vs, Violation{Rule: "LayoutRootOrder", File: pf.relPath, Line: lineOf(pf.fset, fd.Pos()), Message: "layoutRoot must call processGlobalShortcuts(gtx)"})
		return vs, nil
	}
	if resetPos != token.NoPos && ((sidebarPos != token.NoPos && resetPos > sidebarPos) || (modalsPos != token.NoPos && resetPos > modalsPos)) {
		vs = append(vs, Violation{Rule: "LayoutRootOrder", File: pf.relPath, Line: lineOf(pf.fset, resetPos), Message: "anyEditorFocused = false must run before laying out sidebar and modals"})
	}
	if sidebarPos != token.NoPos && shortcutsPos < sidebarPos {
		vs = append(vs, Violation{Rule: "LayoutRootOrder", File: pf.relPath, Line: lineOf(pf.fset, shortcutsPos), Message: "processGlobalShortcuts must run after layoutSidebar so focused editors consume keys first"})
	}
	if modalsPos != token.NoPos && shortcutsPos < modalsPos {
		vs = append(vs, Violation{Rule: "LayoutRootOrder", File: pf.relPath, Line: lineOf(pf.fset, shortcutsPos), Message: "processGlobalShortcuts must run after layoutModals so modal editors consume keys first"})
	}
	return vs, nil
}

// CheckShortcutFilterOptionalModifiers ensures every key.Filter in
// processGlobalShortcuts allows ModCtrl | ModCommand | ModShift | ModAlt in
// Optional so modified shortcuts match cleanly across platforms.
func CheckShortcutFilterOptionalModifiers(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "ui")
	if err != nil {
		return nil, err
	}
	pf, fd, ok := findAppMethod(files, "processGlobalShortcuts")
	if !ok {
		return []Violation{{Rule: "ShortcutFilterOptionalModifiers", Message: "(*EditorUI).processGlobalShortcuts not found"}}, nil
	}
	var vs []Violation
	filterCount := 0
	requiredMods := []string{"ModCtrl", "ModCommand", "ModShift", "ModAlt"}

	ast.Inspect(fd.Body, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := lit.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Filter" {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name != "key" {
			return true
		}
		filterCount++
		var optExpr ast.Expr
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Optional" {
				optExpr = kv.Value
			}
		}
		if optExpr == nil {
			vs = append(vs, Violation{
				Rule:    "ShortcutFilterOptionalModifiers",
				File:    pf.relPath,
				Line:    lineOf(pf.fset, lit.Pos()),
				Message: "key.Filter in processGlobalShortcuts must set Optional to ModCtrl | ModCommand | ModShift | ModAlt",
			})
			return true
		}
		present := map[string]bool{}
		ast.Inspect(optExpr, func(m ast.Node) bool {
			if s, ok := m.(*ast.SelectorExpr); ok {
				present[s.Sel.Name] = true
			}
			return true
		})
		for _, mod := range requiredMods {
			if !present[mod] {
				vs = append(vs, Violation{
					Rule:    "ShortcutFilterOptionalModifiers",
					File:    pf.relPath,
					Line:    lineOf(pf.fset, lit.Pos()),
					Message: fmt.Sprintf("key.Filter.Optional is missing key.%s", mod),
				})
			}
		}
		return true
	})
	if filterCount == 0 {
		vs = append(vs, Violation{
			Rule:    "ShortcutFilterOptionalModifiers",
			File:    pf.relPath,
			Line:    lineOf(pf.fset, fd.Pos()),
			Message: "processGlobalShortcuts declares no key.Filter entries",
		})
	}
	return vs, nil
}

// CheckModeSwitchSyncModeUpdate verifies handleModeSwitch updates e.mode
// synchronously before queuing any async backend job.
func CheckModeSwitchSyncModeUpdate(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "ui")
	if err != nil {
		return nil, err
	}
	pf, fd, ok := findAppMethod(files, "handleModeSwitch")
	if !ok {
		return []Violation{{Rule: "ModeSwitchSyncModeUpdate", Message: "(*EditorUI).handleModeSwitch not found"}}, nil
	}
	modeAssignPos := token.NoPos
	runBackendPos := token.NoPos
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if isSelectorNamed(lhs, "mode") && modeAssignPos == token.NoPos {
					modeAssignPos = node.Pos()
				}
			}
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "runBackend" && runBackendPos == token.NoPos {
				runBackendPos = node.Pos()
			}
		}
		return true
	})
	if modeAssignPos == token.NoPos || (runBackendPos != token.NoPos && modeAssignPos > runBackendPos) {
		return []Violation{{
			Rule:    "ModeSwitchSyncModeUpdate",
			File:    pf.relPath,
			Line:    lineOf(pf.fset, fd.Pos()),
			Message: "handleModeSwitch must assign e.mode synchronously before calling runBackend",
		}}, nil
	}
	return nil, nil
}

// CheckHandleEditorKeyDownGuardsEntry verifies (*EditorUI).handleEditorKeyDown
// rejects non-Press events and open modals via leading early-return guards at
// function entry, so direct callers and future shortcut branches cannot bypass
// press-only or modal isolation invariants.
func CheckHandleEditorKeyDownGuardsEntry(root string) ([]Violation, error) {
	files, err := parseDirNonTest(root, "ui")
	if err != nil {
		return nil, err
	}
	pf, fd, ok := findAppMethod(files, "handleEditorKeyDown")
	if !ok {
		return []Violation{{Rule: "HandleEditorKeyDownGuardsEntry", Message: "(*EditorUI).handleEditorKeyDown not found"}}, nil
	}
	hasPressGuard := false
	hasModalGuard := false
	for _, stmt := range fd.Body.List {
		ifStmt, ok := stmt.(*ast.IfStmt)
		if !ok || ifStmt.Else != nil || len(ifStmt.Body.List) != 1 {
			break
		}
		if _, isRet := ifStmt.Body.List[0].(*ast.ReturnStmt); !isRet {
			break
		}
		for _, term := range flattenOrTerms(ifStmt.Cond) {
			if isNotKeyPressTerm(term) {
				hasPressGuard = true
			}
			if isOpenModalTerm(term) {
				hasModalGuard = true
			}
		}
	}
	var vs []Violation
	if !hasPressGuard {
		vs = append(vs, Violation{
			Rule:    "HandleEditorKeyDownGuardsEntry",
			File:    pf.relPath,
			Line:    lineOf(pf.fset, fd.Pos()),
			Message: "handleEditorKeyDown must guard ke.State != key.Press via an early return at function entry",
		})
	}
	if !hasModalGuard {
		vs = append(vs, Violation{
			Rule:    "HandleEditorKeyDownGuardsEntry",
			File:    pf.relPath,
			Line:    lineOf(pf.fset, fd.Pos()),
			Message: "handleEditorKeyDown must guard e.hasOpenModal() via an early return at function entry",
		})
	}
	return vs, nil
}

func unwrapParen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func flattenOrTerms(expr ast.Expr) []ast.Expr {
	expr = unwrapParen(expr)
	if bin, ok := expr.(*ast.BinaryExpr); ok && bin.Op == token.LOR {
		return append(flattenOrTerms(bin.X), flattenOrTerms(bin.Y)...)
	}
	return []ast.Expr{expr}
}

func isNotKeyPressTerm(expr ast.Expr) bool {
	expr = unwrapParen(expr)
	if un, ok := expr.(*ast.UnaryExpr); ok && un.Op == token.NOT {
		bin, ok := unwrapParen(un.X).(*ast.BinaryExpr)
		return ok && bin.Op == token.EQL && isStateAndPressPair(bin.X, bin.Y)
	}
	bin, ok := expr.(*ast.BinaryExpr)
	return ok && bin.Op == token.NEQ && isStateAndPressPair(bin.X, bin.Y)
}

func isStateAndPressPair(a, b ast.Expr) bool {
	isState := func(e ast.Expr) bool {
		sel, ok := unwrapParen(e).(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "State"
	}
	isPress := func(e ast.Expr) bool {
		sel, ok := unwrapParen(e).(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Press"
	}
	return (isState(a) && isPress(b)) || (isState(b) && isPress(a))
}

func isOpenModalTerm(expr ast.Expr) bool {
	expr = unwrapParen(expr)
	if call, ok := expr.(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "hasOpenModal" {
			return true
		}
	}
	return false
}

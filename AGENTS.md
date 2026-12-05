# Atropos — Agent Reference Guide

This file is the agent-facing contract for the Atropos codebase. Read it first before making changes. For deeper implementation details, consult `ARCHITECTURE.md`.

## Non-Negotiable Rules

- `originalImage` is immutable after load.
- `SaveImage` reads only `warpedImage`.
- `workingImage()` must be used for pre-warp paths; do not read `warpedImage` directly.
- The five modes (Corner, Disc, Line, Normal, SAM3) are mutually exclusive; they are not a pipeline.
- Any reset/load path that clears image state must also cancel in-flight touch-up and SAM3 detection.
- Any reset/load path that clears image state must also clear `descreenBaseImage` and `descreenResultImage`.
- Any reset/load path that clears image state must also null `cornerEntry` and `sam3Entry` (see `resetImageState`).
- Leaving corner mode must call `CancelCornerDetect()` and increment `detectGen` before queuing backend work; leaving SAM3 mode must cancel any in-flight SAM3 detection via `CancelSAM3()` and increment `sam3Gen`.
- Any committing operation must preserve undo behavior and mode invariants.
- Corner Calibration loads must remain isolated: never mutate the active image
  state or register calibration scans in the main `previewAssets` store.
- Backend `App` interacts with windowing and native OS dialogs only through `AppHost` (`internal/appapi/types.go`, `internal/app/host.go`, implemented by `gioHost` in `ui/host.go`); avoid coupling image-processing/backend files directly to UI libraries.

## Critical Image State

Understand the image fields before editing anything:

- `originalImage` — immutable source image
- `currentImage` — pre-warp working image
- `warpedImage` — committed result; this is what `SaveImage` writes
- `levelsBaseImage` — snapshot for non-stacking levels edits
- `descreenBaseImage` — snapshot for non-stacking descreen parameter changes
- `descreenResultImage` — tracks the last descreen output pointer for session invalidation
- `discBaseImage` — deterministic source for disc redraws; post-disc pixel edits install an edited copy here (`internal/app/disc_edit.go`)
- `discWorkingCrop` — cached subregion used by disc redraws
- `discNoMaskPreview` — unmasked disc preview used during live drag feedback
- `undoStack` / `redoStack` - shared tiled history, capped at 100 total steps and 1024 MiB

## Mode Model

Corner, Disc, Line, Normal, and SAM3 modes are independent entry points into the same scan. Switching modes always resets warp state. A user may crop one object, save, then switch to a different mode on the same scan.

Mode switching must:
1. cancel any in-flight touch-up
2. reset the mode being left
3. restore cached corner state when valid
4. otherwise auto-detect or refresh preview as appropriate

## Common Pitfalls

### Image State & Field Access

1. Reading `warpedImage` directly instead of `workingImage()` breaks pre-warp paths.
2. Not clearing `warpedImage` in a reset path leaves stale warp state behind.

### Undo System

3. Forgetting `saveUndo()` before a committing operation makes it non-undoable.
4. Calling `saveUndo()` inside `SetLevels` floods the undo stack. Non-committing edits must still clear redo; mode/document resets clear both stacks.

### Reset & Load Paths

5. Not clearing `cornerEntry` in `resetImageState(true)` causes the previous image's preview to flash back when loading a new image while in corner mode.
6. Forgetting to reset tool toggles in `loadFile` leaves tools visually active on the new image.
7. Forgetting `CancelTouchup()` in a new reset or load path allows an in-flight touch-up to mutate cleared state.
8. Omitting disc state from `LoadImage` / `RecropImage` resets can leak stale disc state into later operations. While a disc is live (`discEditing()`), never write `warpedImage` directly: the next redraw discards it. Edit `discBaseImage` via `installDiscSource`, or change a redraw parameter (insets, `rotationAngle`, `discScale`).
9. Forgetting to clear descreen state (`descreenBaseImage` / `descreenResultImage`) in a full image-state reset can make descreen sessions reuse stale baselines.

### Mode Switching

10. Calling `e.mode = m` after async operations instead of synchronously at the top of `handleModeSwitch` causes mode buttons to lag behind all other visual changes.
11. Disc translation must honor current disc rotation in both live preview and backend commit (use `computeDiscShift` in `ui/canvas_input.go` and keep `discRotation` in sync). `DiscShiftPreview` (`internal/app/disc.go`) mirrors the `redrawDisc` pipeline for the live Ctrl+drag layer (`ui/disc_shift_live.go`); change both together or the preview will visibly jump on release.

### UI Layout, Viewport & Shortcuts

12. All visible image-space guides (corners, disc boundary, line endpoints, crop marquee, touch-up cursor/strokes, overlay mask brush stroke) are drawn by `drawCanvasGuides` in `ui/viewport.go` using `viewportLayoutInfo` stage coordinates.
13. Do not zero `FitWidth` while waiting for async viewport rasterization without fallback, and clear `optimisticCrop` inside `OnPresented` only after the replacement source revision is presented.
14. Not clearing UI selection state (`normalRect`, `selectedCornerPts`, `lines`, `adjustmentRect`) in `handleSkipCrop` leaves stale overlays visible.
15. In `EditorUI.layoutRoot` (`ui/controller.go`), reset `anyEditorFocused = false` at the top of the frame and run `processGlobalShortcuts(gtx)` AFTER laying out sidebar/viewport/modal `widget.Editor` inputs so focused text fields consume keystrokes before global shortcuts.
16. Keep `key.Filter` `Optional: key.ModCtrl | key.ModCommand | key.ModShift | key.ModAlt` in `ui/shortcuts.go` so modified shortcuts still match cleanly.

### Host Bridge & Resolution

17. Never call `paint.NewImageOp` per frame inside Gio draw code; cache raster `ImageOp` entries in `viewportState` (or decode embedded icons once at startup like `initAppIcon`).
18. Background rasterization uses in-process `*image.NRGBA` pointers via `ResolvePreviewImage` / `ResolveCalibrationImage` (avoid full-frame JPEG encode round-trips).

### Touch-up & Image Fill

18. Using IOPaint for warp out-of-bounds fill is wrong; PatchMatch is used for `applyWarpFill`. Both PatchMatch call sites go through the `patchMatchFill` variable in `internal/app/touchup.go`; do not call `patchmatch.Fill` directly from app code.
19. `iopaintFill` does NOT send the full source image to the IOPaint server. It crops to the bounding box of the mask (+ 128 px margin), sends that crop as JPEG, then composites only the masked pixels from the response back onto a full clone of the source. The function always returns a full-size `*image.NRGBA`. Do not assume the returned image reflects IOPaint's view of the whole image.
20. Any operation that invalidates an active descreen session should propagate `DescreenReset` so frontend descreen UI state does not drift.

## Technology Stack

- Backend & UI: Go, Gio (`gioui.org v0.10.3`), `github.com/ncruces/zenity` native OS file & color dialogs
- Image processing: pure Go; no OpenCV; no external image libraries except `golang.org/x/image` for BMP/TIFF encode/decode

## Native UI Layout (`ui/`)

`main.go` owns the Gio window event loop and delegates frame rendering and state transitions to `EditorUI` (`ui/controller.go`). All UI code lives in `package ui` under `ui/`, decoupled from the backend (`package app` in `internal/app/`) via `internal/appapi` and the `ui.Backend` interface (`ui/backend.go`).

The root `package main` stays thin: `main.go` (CLI flags, the `-X main.AppVersion` ldflags target, `app.NewApp()` + `Configure(app.Options{...})` with the version forwarded via `app.Options.Version`, window startup) and `assets_embed.go` (`go:embed build/appicon.png`). Do not add backend logic to the root; put it in `internal/app/` or a focused `internal/` package.

Key files:
- `internal/appapi/types.go`, `internal/app/api_aliases.go`, `ui/backend.go` — UI-free shared request/result DTOs, `AppHost` contract, and `ui.Backend` interface
- `internal/app/host.go`, `ui/host.go` — `AppHost` wrapper helpers and `gioHost` (`zenity` + Gio window) implementation
- `ui/platform_windows.go`, `ui/platform_other.go` — OS window icon, `WM_DROPFILES` drag-and-drop, external URL launch, spatial keyboard layout map
- `ui/theme.go`, `ui/widgets.go` — color palette, theme, buttons, commit-on-release sliders, delayed tooltips (1 s hover), dropdowns, inputs, animated accordions
- `ui/viewport.go` — GPU image viewport renderer, LRU `paint.ImageOp` cache, async region downsampler, scrollbars, live disc transform, vector guides
- `ui/canvas_input.go` — pointer hit testing and drag state machines across all 5 modes, adjustments marquee, touch-up brush, and straight edge
- `ui/disc_shift_live.go`, `ui/disc_shift_session.go` — live disc Ctrl+drag preview (content moves under a fixed vignette): rendering, and the multi-drag session lifecycle plus background prewarm
- `ui/shortcuts.go` — global/modal keyboard shortcuts and optimistic W/A/S/D crop helpers
- `ui/controller.go` — `EditorUI` state machine, sequential `backendJobs` worker, UI queue, mode switching, undo/redo, save/close orchestration
- `ui/sidebar.go`, `ui/adjustments.go`, `ui/statusbar.go` — resizable sidebar, mode panels, adjustments panel, toolbar, status bar, loading overlay
- `ui/modals.go`, `ui/options.go` — Error, Confirmation, About, Resize, and 6-tab Options modals
- `ui/compositor.go`, `ui/calibration.go` — Image Compositor (stitch + repeated-scan overlay) and isolated Corner Calibration modals
- `ui/sam3.go` — SAM3 mode sidebar panel, download confirmation, progress card, multi-object picker modal, and canvas polygon hit-testing
- `assets_embed.go` — embedded `build/appicon.png` window & About dialog icon

## Where to Look

- `internal/app/app.go` — top-level backend state, startup, orchestration
- `internal/app/adjust.go` — crop, rotate, levels, auto-contrast, trim borders, undo, working image helpers
- `internal/app/mode.go` — clean preview behavior
- `internal/app/io.go`, `internal/app/clipboard.go` — load, save, recrop, clipboard, file I/O
- `internal/app/corner.go` — corners, warp fill, perspective operations
- `internal/app/disc.go` — disc rendering
- `internal/app/disc_edit.go` — post-disc edits applied to the disc source (`discSourceMap`, edit region, rotated selections, output scale)
- `internal/app/normal.go` — normal rectangle crop
- `internal/app/line.go` — line mode / quadrilateral crop
- `internal/app/sam3.go`, `internal/app/sam3_engine.go` — SAM3 crop mode backend, detection cache, deskew crop commit, and ONNX Runtime adapter
- `internal/onnxrt/` — cgo-free dynamic ONNX Runtime C API binding (`LoadLibraryEx`/`syscall.SyscallN` on Windows, `purego` elsewhere)
- `internal/sam3/` — in-process SAM3 ("sam3-image") inference, optional auto-rotation (PP-OCRv6 DBNet text detector + PP-LCNet textline/doc orientation classifiers), CLIP BPE tokenizer, and HTTP Range asset downloader
- `internal/segment/` — state-free mask post-processing (IoU merge, speck filtering, convex hull, minimum-area deskew rectangle, rotated crop)
- `internal/app/touchup.go`, `internal/app/iopaint.go`, `internal/patchmatch/` — touch-up pipeline
- `internal/app/compositor.go`, `internal/compositor/` — stitching & overlay feature
- `internal/app/calibration.go` — isolated corner-calibration backend
- `internal/imageops/`, `internal/raster/` — state-free image transforms, conversion, resizing, and pixel SIMD kernels
- `internal/cornerdetect/` — Shi-Tomasi and boundary-line corner detection plus scalar/SIMD kernels
- `internal/descreen/` — production descreen pipeline, mixed-radix FFT core, and mask kernels
- `internal/dust/` — software dust-removal engine
- `internal/geometry/` — shared point, homography, and interpolation math
- `internal/preview/`, `internal/app/preview.go` — immutable preview storage plus in-process `ResolvePreviewImage` / `ResolveCalibrationImage`

For precise invariants, field semantics, and operation ordering, read `ARCHITECTURE.md`.

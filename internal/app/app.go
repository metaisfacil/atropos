package app

import (
	"context"
	"image"
	"image/color"
	"log"
	"sync"

	"atropos/internal/compositor"
	"atropos/internal/preview"
	"atropos/internal/sam3"
)

// App struct holds all application state.
type App struct {
	ctx    context.Context
	host   AppHost
	logger *log.Logger
	loadMu sync.Mutex

	// previewAssets serves immutable, versioned full-resolution previews
	// directly to the WebView without carrying image bytes through Wails IPC.
	previewAssets *preview.Store
	// calibrationPreviewAssets is deliberately separate from previewAssets.
	// Loading ground-truth scans must not evict or replace the active document's
	// preview revisions.
	calibrationPreviewAssets *preview.Store
	compositorPreviewAssets  *preview.Store
	calibrationMu            sync.Mutex

	// Image state
	// ----------------
	// `originalImage`:
	//   The full-resolution decoded source image loaded from disk. This image
	//   is treated as immutable after `LoadImage()` — it is never modified in
	//   place. Use this when you need the unmodified source pixels.
	originalImage *image.NRGBA

	// `currentImage`:
	//   A working copy of the source image that holds pre-warp adjustments
	//   (levels, auto-contrast, etc.). This is the image used for most
	//   transient, non-committing edits. When no crop/warp/disc has been
	//   committed, `workingImage()` will return `currentImage`.
	currentImage         *image.NRGBA
	currentImageAdjusted bool

	// `warpedImage`:
	//   The committed output image after a warp/crop/disc operation. Once a
	//   cropping/warp operation completes this field is set and becomes the
	//   authoritative image for subsequent adjustments and for `SaveImage()`.
	//   If `warpedImage` is nil, the app falls back to `currentImage`.
	warpedImage *image.NRGBA
	// cropSkipped distinguishes Skip Crop from a committed geometric crop.
	cropSkipped bool

	// `levelsBaseImage`:
	//   A snapshot captured the first time the user starts dragging the
	//   levels sliders after a committing operation. Slider ticks apply levels
	//   relative to this base so continuous slider motion doesn't stack
	//   repeatedly. This snapshot is cleared by `saveUndo()` so the next
	//   adjustment session starts from the current pixels.
	levelsBaseImage *image.NRGBA
	levelsSelection adjustmentSelectionKey

	// `descreenBaseImage`:
	//   A snapshot captured the first time Descreen is applied after a
	//   committing operation (or after any non-descreen change to warpedImage).
	//   Subsequent descreen calls in the same uninterrupted session apply to
	//   this base so that changing parameters always operates on the same
	//   source image, not the already-processed result. Cleared by saveUndo()
	//   so the next session starts from the then-current pixels.
	descreenBaseImage *image.NRGBA

	// `descreenResultImage`:
	//   Pointer to the *image.NRGBA last written by descreen.Apply. Used to
	//   detect when warpedImage has been modified by a non-descreen operation
	//   (e.g. SetLevels, which does not call saveUndo) so that a re-snapshot
	//   is taken before the next descreen call rather than silently discarding
	//   the intervening adjustment.
	descreenResultImage *image.NRGBA
	descreenSelection   adjustmentSelectionKey

	imageLoaded bool
	undoStack   []undoEntry
	redoStack   []undoEntry
	clipboardMu sync.Mutex
	// Clipboard accessors are injectable so copy/paste behavior can be tested
	// without reading or replacing the developer's real system clipboard.
	clipboardWriter func(*image.NRGBA, image.Rectangle) error
	clipboardReader func() (*image.NRGBA, string, error)

	// Processing state
	detectedCorners []image.Point
	selectedCorners []image.Point
	lines           [][]image.Point
	discCenter      image.Point
	discRadius      int
	rotationAngle   float64

	// discBaseImage is a snapshot of currentImage taken the moment DrawDisc is
	// first called. All redrawDisc calls read from this so that pre-disc
	// adjustments (levels, auto-contrast) are preserved across every subsequent
	// shift / rotate / feather operation.
	discBaseImage *image.NRGBA

	// discNoMaskPreview keeps a versioned preview asset URL for the disc source that does not
	// include the masking/fill overlay; used by real-time translate/rotate drags.
	discNoMaskPreview string

	// discWorkingCrop is a pre-cropped sub-region of discBaseImage centred on
	// the disc with a generous extra margin. redrawDisc crops from this small
	// image instead of the full discBaseImage, avoiding the cache thrashing
	// caused by large image strides. discWorkingCropRect records which rect of
	// discBaseImage was captured (in discBaseImage coords) so we can detect
	// when a shift has moved the disc outside the cached region and refresh.
	discWorkingCrop     *image.NRGBA
	discWorkingCropRect image.Rectangle
	// discCropInsets records edge crops applied to the rendered disc so a
	// subsequent redraw (such as AutoContrast) preserves those trims.
	discCropInsets discCropInsets

	// discScale is the output scale from Resize, applied as the last step of
	// every disc redraw (see disc_edit.go).
	discScale discScale
	// nudgeRun lets consecutive keyboard nudges share one undo step (see ShiftDisc).
	nudgeRun discNudgeRun

	// postDiscBlack / postDiscWhite record any levels stretch applied after the
	// disc was committed. redrawDisc re-applies them at the end of every render
	// so that disc re-renders (shift, rotate, feather) never silently discard a
	// tonal adjustment the user already made.
	postDiscBlack int // default 0   (no stretch)
	postDiscWhite int // default 255 (no stretch)

	// Background color for disc mode
	bgColor color.NRGBA

	// Last loaded file path and image metadata (for save dialog defaults & RecropImage)
	loadedFilePath string
	imageFormat    string
	imageDPIX      float64
	imageDPIY      float64

	// Configuration
	featherSize     int
	undoLimit       int
	undoMemoryLimit int64
	cropAmount      int

	// Build version injected by package main (see Options.Version).
	version string

	// Launch arguments (set before startup)
	launchFilePath string
	launchMode     string // "corner", "disc", or "line"
	// postSaveCmd, when non-empty, overrides persisted frontend settings
	// and will be executed after a successful save (placeholder {path} allowed).
	postSaveCmd string
	// If true, quit the application after launching the CLI post-save command.
	postSaveExit bool

	// Touch-up backend settings
	touchupBackend          string // "patchmatch" or "iopaint"
	iopaintURL              string
	patchMatchGradientBlend bool

	// close flow state
	closeConfirmed bool

	// touchupCancel cancels an in-flight TouchUpApply (PatchMatch or IOPaint).
	// touchupGen identifies the registered operation so an older worker cannot
	// clear or commit over a newer one. Both are protected by touchupMu.
	touchupMu     sync.Mutex
	touchupCancel context.CancelFunc
	touchupGen    uint64

	// cornerDetectCancel cancels an in-flight DetectCorners call.
	// Protected by cornerDetectMu; nil when no operation is running.
	cornerDetectMu     sync.Mutex
	cornerDetectCancel context.CancelFunc
	cornerDetectGen    uint64

	// Warp out-of-bounds fill settings
	warpFillMode  string      // "clamp", "fill", or "outpaint"
	warpFillColor color.NRGBA // used when warpFillMode == "fill"

	// Disc mode settings
	discCenterCutout  bool // if true, a centered hole is cut out to expose the bg colour
	discCutoutPercent int  // diameter of the cutout as a percentage of the disc diameter (1–50)

	// Compositor state
	compositorMu      sync.Mutex
	compositorResult  *image.NRGBA
	compositorOverlay *compositor.OverlaySession

	// SAM3 crop mode: engine, cancellation, progress and detection cache
	// (see sam3.go).
	sam3Precision string
	sam3          sam3State
}

const (
	defaultDiscFeatherSize = 20
)

var defaultDiscBgColor = color.NRGBA{R: 255, G: 255, B: 255, A: 255}

// NewApp creates a new App application struct.
func NewApp() *App {
	app := &App{
		ctx:               context.Background(),
		undoLimit:         defaultUndoLimit,
		featherSize:       defaultDiscFeatherSize,
		cropAmount:        3,
		undoStack:         []undoEntry{},
		clipboardWriter:   copyImageRegionToClipboard,
		clipboardReader:   readImageFromClipboard,
		bgColor:           defaultDiscBgColor,
		postDiscWhite:     255,
		touchupBackend:          "patchmatch",
		iopaintURL:              "http://127.0.0.1:8086/",
		patchMatchGradientBlend: true,
		warpFillMode:      "clamp",
		warpFillColor:     color.NRGBA{R: 255, G: 255, B: 255, A: 255},
		discCenterCutout:  true,
		discCutoutPercent: 11,
		sam3Precision:     normalizeSAM3Precision(sam3.DefaultConfig().Precision),
	}
	app.previewAssets = preview.NewStore(preview.DefaultCacheSize, app.logf)
	app.calibrationPreviewAssets = preview.NewStore(1, app.logf)
	app.compositorPreviewAssets = preview.NewStore(preview.DefaultCacheSize, app.logf)
	return app
}

// Options carries process-level configuration from package main into the
// backend. Apply it with Configure before the UI starts.
type Options struct {
	// Logger enables debug logging when non-nil.
	Logger *log.Logger
	// Version is the build version string (injected into main via -ldflags).
	Version string
	// LaunchFile is an image path passed on the command line.
	LaunchFile string
	// LaunchMode is "corner", "disc", "line", "normal", "sam3", or empty.
	LaunchMode string
	// PostSaveCmd overrides persisted settings and runs after a successful
	// save ({path} placeholder allowed).
	PostSaveCmd string
	// PostSaveExit quits the application after launching PostSaveCmd.
	PostSaveExit bool
}

// Configure applies process-level options. Call it before startup.
func (a *App) Configure(opts Options) {
	a.logger = opts.Logger
	a.version = opts.Version
	a.launchFilePath = opts.LaunchFile
	a.launchMode = opts.LaunchMode
	a.postSaveCmd = opts.PostSaveCmd
	a.postSaveExit = opts.PostSaveExit
}

// logf writes a formatted message to the debug log if enabled.
func (a *App) logf(format string, args ...interface{}) {
	if a.logger != nil {
		a.logger.Printf(format, args...)
	}
}

// Logf writes a formatted message to the backend debug log if enabled.
func (a *App) Logf(format string, args ...interface{}) {
	a.logf(format, args...)
}

// LogFrontend writes a message from the frontend into the debug log file.
func (a *App) LogFrontend(msg string) {
	a.logf("[FE] %s", msg)
}

// ConfirmClose allows the JS close handler to permit the next OnBeforeClose.
func (a *App) ConfirmClose() {
	a.closeConfirmed = true
}

// startup is called when the app starts.
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.logf("startup: context initialized")
}

// shutdown is called when the app is being destroyed.
func (a *App) shutdown(ctx context.Context) {
	a.logf("shutdown: application closing")
}

// GetLaunchArgs returns any CLI-provided file path and mode.
func (a *App) GetLaunchArgs() LaunchArgs {
	return LaunchArgs{
		FilePath:        a.launchFilePath,
		Mode:            a.launchMode,
		Debug:           a.logger != nil,
		PostSaveCommand: a.postSaveCmd,
		PostSaveEnabled: a.postSaveCmd != "",
		PostSaveExit:    a.postSaveExit,
	}
}

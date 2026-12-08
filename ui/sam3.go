package ui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

const (
	defaultSAM3PromptsText      = "photo, document, card, booklet, leaflet, disc"
	defaultSAM3ConfPct          = 50
	defaultSAM3NonRectMarginPct = 2.0
	defaultSAM3Precision        = "q8"
)

// openSAM3FolderFunc opens the SAM3 model storage directory in the OS file
// browser; replaced in unit tests.
var openSAM3FolderFunc = openSystemFolder

// sam3SeqBackend is optionally implemented by Backend (specifically *app.App)
// so queued SAM3 jobs can atomically abort if CancelSAM3 ran before they began
// executing on backendWorker (including cancellations from beginTransition).
type sam3SeqBackend interface {
	SAM3CancelSeq() uint64
	SAM3DetectSeq(req SAM3DetectRequest, cancelSeq uint64) (*SAM3DetectResult, error)
	SAM3CropSeq(req SAM3CropRequest, cancelSeq uint64) (*ProcessResult, error)
}

func (e *EditorUI) setSAM3Status(st SAM3Status) {
	e.optionsState.sam3StatusSeq++
	e.sam3Status = st
	e.sam3StatusLoaded = true
}

// refreshSAM3Status loads SAM3Status off the UI thread so opening Options or
// laying out the SAM3 panel never blocks the Gio event loop.
func (e *EditorUI) refreshSAM3Status() {
	if e.app == nil || e.sam3StatusLoaded {
		return
	}
	e.sam3StatusLoaded = true
	if e.syncJobs {
		e.setSAM3Status(e.app.SAM3Status())
		return
	}
	e.optionsState.sam3StatusSeq++
	reqSeq := e.optionsState.sam3StatusSeq
	app := e.app
	go func() {
		st := app.SAM3Status()
		e.postUI(func() {
			if e.optionsState.sam3StatusSeq != reqSeq {
				return
			}
			e.sam3Status = st
		})
	}()
}

func (e *EditorUI) cancelPendingSAM3Op() {
	if e.optionsState.sam3PendingCancel != nil {
		e.optionsState.sam3PendingCancel.Store(true)
		e.optionsState.sam3PendingCancel = nil
	}
}

func (e *EditorUI) beginPendingSAM3Op() *atomic.Bool {
	e.cancelPendingSAM3Op()
	tok := &atomic.Bool{}
	e.optionsState.sam3PendingCancel = tok
	return tok
}

func sam3PrecisionLabel(prec string) string {
	p := strings.ToLower(strings.TrimSpace(prec))
	if p == "" {
		p = defaultSAM3Precision
	}
	return strings.ToUpper(p)
}

func sam3ModelStatusLine(status SAM3Status, fallbackPrec string, includeAutoRotate bool) string {
	prec := status.Precision
	if prec == "" {
		prec = fallbackPrec
	}
	precLabel := sam3PrecisionLabel(prec)
	switch {
	case status.Loaded && status.Device != "":
		line := fmt.Sprintf("SAM3 %s models loaded (%s)", precLabel, status.Device)
		if includeAutoRotate && !status.OrientReady && status.OrientMissingBytes > 0 {
			line += fmt.Sprintf(" · auto-rotate downloads %s", formatSAM3Bytes(status.OrientMissingBytes))
		}
		return line
	case status.Ready:
		line := fmt.Sprintf("SAM3 %s models cached locally", precLabel)
		if includeAutoRotate && !status.OrientReady && status.OrientMissingBytes > 0 {
			line += fmt.Sprintf(" · auto-rotate downloads %s", formatSAM3Bytes(status.OrientMissingBytes))
		}
		return line
	case status.MissingBytes > 0:
		total := status.MissingBytes
		if includeAutoRotate && !status.OrientReady {
			total += status.OrientMissingBytes
		}
		return fmt.Sprintf("SAM3 %s models not downloaded (%s)", precLabel, formatSAM3Bytes(total))
	default:
		return ""
	}
}

func formatSAM3Bytes(n int64) string {
	if n <= 0 {
		return ""
	}
	mb := float64(n) / (1 << 20)
	if mb >= 1024 {
		return fmt.Sprintf("~%.1f GB", mb/1024.0)
	}
	if mb < 1 {
		return "<1 MB"
	}
	return fmt.Sprintf("~%.0f MB", mb)
}

func formatSAM3BytesNoBreak(n int64) string {
	return strings.ReplaceAll(formatSAM3Bytes(n), " ", "\u00A0")
}

// sam3Palette gives each detected object a distinct, legible overlay color.
var sam3Palette = []color.NRGBA{
	{R: 56, G: 189, B: 248, A: 255}, // sky blue
	{R: 251, G: 191, B: 36, A: 255}, // amber
	{R: 52, G: 211, B: 153, A: 255}, // emerald
	{R: 244, G: 114, B: 182, A: 255}, // pink
	{R: 167, G: 139, B: 250, A: 255}, // violet
	{R: 251, G: 146, B: 60, A: 255},  // orange
}

func sam3ColorFor(index int) color.NRGBA {
	if index < 0 {
		index = 0
	}
	return sam3Palette[index%len(sam3Palette)]
}

// sam3EntryCache mirrors cornerEntryCache so switching away from SAM3 mode or
// resetting/undoing back to the uncropped scan restores detected objects
// without re-running inference.
type sam3EntryCache struct {
	Objects    []SAM3Object
	Thumbs     []paint.ImageOp
	Prompts    string
	Confidence int
	Device     string
}

func parseSAM3PromptsUI(s string) []string {
	f := func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' }
	parts := strings.FieldsFunc(s, f)
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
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
	return out
}

func buildSAM3ThumbOps(objs []SAM3Object) []paint.ImageOp {
	ops := make([]paint.ImageOp, len(objs))
	for i, o := range objs {
		if o.Thumbnail != nil && !o.Thumbnail.Bounds().Empty() {
			ops[i] = paint.NewImageOp(o.Thumbnail)
		}
	}
	return ops
}

func (e *EditorUI) ensureSAM3WidgetSlices(n int) {
	if cap(e.sam3CardBtns) < n {
		e.sam3CardBtns = make([]widget.Clickable, n)
	} else {
		e.sam3CardBtns = e.sam3CardBtns[:n]
	}
	if cap(e.sam3ListBtns) < n {
		e.sam3ListBtns = make([]widget.Clickable, n)
	} else {
		e.sam3ListBtns = e.sam3ListBtns[:n]
	}
}

// SAM3Detect triggers SAM3 object detection (for tests and UI).
func (e *EditorUI) SAM3Detect() {
	e.handleSAM3Detect()
}

// SAM3PickObject commits the crop for the given detected object index.
func (e *EditorUI) SAM3PickObject(index int) {
	e.handleSAM3Crop(index)
}

// SetSAM3AutoRotate updates and persists the SAM3 auto-rotation setting (for tests and UI).
func (e *EditorUI) SetSAM3AutoRotate(enabled bool) {
	e.sam3AutoRotate = enabled
	next := e.settings
	next.SAM3AutoRotate = enabled
	e.saveSettings(next)
}

// SetSAM3AutoDetect updates and persists the SAM3 auto-detect-on-load setting (for tests and UI).
func (e *EditorUI) SetSAM3AutoDetect(enabled bool) {
	e.sam3AutoDetect = enabled
	next := e.settings
	next.SAM3AutoDetect = enabled
	e.saveSettings(next)
}

// SetSAM3Precision updates and persists the SAM3 model quantization ("q4f16",
// "q8", "fp16", "fp32"), clears any cached detections from the previous quant,
// and refreshes SAM3Status once the backend applies the change.
func (e *EditorUI) SetSAM3Precision(prec string) {
	if e.isBusy() {
		return
	}
	prec = strings.ToLower(strings.TrimSpace(prec))
	switch prec {
	case "q4f16", "q8", "fp16", "fp32":
	default:
		prec = defaultSAM3Precision
	}
	next := e.settings
	next.SAM3Precision = prec
	e.settings = next
	e.cancelPendingSAM3Op()
	e.sam3Entry = nil
	e.sam3Objects = nil
	e.sam3Thumbs = nil
	e.sam3HoverIdx = -1
	e.sam3PickerOpen = false
	e.accSAM3SettingsOpen = true
	e.optionsState.sam3Notice = ""

	if e.app == nil {
		return
	}
	cfg := next
	e.runBackend(func() {
		err := e.app.SaveAllSettings(cfg)
		st := e.app.SAM3Status()
		e.postUI(func() {
			e.setSAM3Status(st)
			if err != nil {
				e.showError(err)
			}
		})
	})
}

// openSAM3ModelsFolder ensures the SAM3 asset cache folder exists and opens it
// in the OS file browser.
func (e *EditorUI) openSAM3ModelsFolder() {
	dir := strings.TrimSpace(e.sam3Status.Dir)
	if dir == "" && e.app == nil {
		e.showError(errors.New("SAM3 model cache directory is unavailable"))
		return
	}
	openFn := openSAM3FolderFunc
	app := e.app
	e.runBackend(func() {
		if dir == "" && app != nil {
			st := app.SAM3Status()
			dir = strings.TrimSpace(st.Dir)
			e.postUI(func() { e.setSAM3Status(st) })
		}
		if dir == "" {
			e.postUI(func() { e.showError(errors.New("SAM3 model cache directory is unavailable")) })
			return
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			e.postUI(func() { e.showError(fmt.Errorf("creating SAM3 models folder: %w", err)) })
			return
		}
		if err := openFn(dir); err != nil {
			e.postUI(func() { e.showError(fmt.Errorf("opening SAM3 models folder: %w", err)) })
		}
	})
}

// handleDeleteSAM3Models prompts for confirmation and deletes locally cached
// SAM3 models and runtime libraries.
func (e *EditorUI) handleDeleteSAM3Models() {
	if e.app == nil || e.isBusy() {
		return
	}
	e.optionsState.ddSAM3Precision.open = false
	if e.overlays != nil && e.overlays.activeMenu == &e.optionsState.ddSAM3Precision {
		e.overlays.activeMenu = nil
	}
	status := e.app.SAM3Status()
	e.setSAM3Status(status)

	sizeNote := ""
	if s := formatSAM3BytesNoBreak(status.CachedBytes); s != "" {
		sizeNote = " (" + s + ")"
	}
	msg := fmt.Sprintf("Delete all cached SAM3 models and runtime files%s?\nYou can download them again any time from SAM3 mode.", sizeNote)
	note := ""
	if status.Loaded {
		note = "Loaded ONNX Runtime libraries remain locked until Atropos closes."
	}
	e.confirmDialog = &confirmDialogState{
		Title:       "Delete SAM3 Models",
		Message:     msg,
		DetailLabel: "Cache folder",
		Detail:      status.Dir,
		Note:        note,
		YesLabel:    "Delete",
		CancelLabel: "Cancel",
		YesVariant:  btnDanger,
		OnYes: func() {
			e.confirmDialog = nil
			e.deleteSAM3Models()
		},
		OnCancel: func() {
			e.confirmDialog = nil
		},
	}
	e.invalidate()
}

func (e *EditorUI) deleteSAM3Models() {
	if e.app == nil {
		return
	}
	wasCropping := e.sam3Cropping
	e.sam3Gen++
	e.cancelPendingSAM3Op()
	e.sam3Detecting = false
	e.sam3Cropping = false
	e.sam3Progress = SAM3Progress{}
	if wasCropping {
		e.loading = false
		e.loadingMessage = ""
	}
	e.app.CancelSAM3()
	e.sam3Entry = nil
	e.sam3Objects = nil
	e.sam3Thumbs = nil
	e.sam3HoverIdx = -1
	e.sam3PickerOpen = false
	e.accSAM3SettingsOpen = true
	e.optionsState.sam3Notice = ""

	e.runBackend(func() {
		res, err := e.app.DeleteSAM3Models()
		st := e.app.SAM3Status()
		e.postUI(func() {
			e.setSAM3Status(st)
			if err != nil {
				e.showError(fmt.Errorf("deleting SAM3 models: %w", err))
				return
			}
			if res != nil && res.Message != "" {
				e.showStatus(res.Message)
				e.optionsState.sam3Notice = res.Message
			}
		})
	})
}

func (e *EditorUI) handleSAM3Detect() {
	if e.app == nil || !e.imageLoaded || e.cropSkipped || e.canRecrop || e.isBusy() {
		return
	}
	status := e.app.SAM3Status()
	e.setSAM3Status(status)
	needCore := !status.Ready
	needOrient := e.sam3AutoRotate && !status.OrientReady
	if needCore || needOrient {
		var totalBytes int64
		if needCore {
			totalBytes += status.MissingBytes
		}
		if needOrient {
			totalBytes += status.OrientMissingBytes
		}
		precLabel := status.Precision
		if precLabel == "" {
			precLabel = e.settings.SAM3Precision
		}
		precLabel = sam3PrecisionLabel(precLabel)
		var title, msg string
		switch {
		case needCore && needOrient:
			sizeNote := formatSAM3BytesNoBreak(totalBytes)
			if sizeNote == "" {
				sizeNote = "~910\u00A0MB"
			}
			title = "Download SAM3 Models"
			msg = fmt.Sprintf("Download ONNX Runtime, SAM3 %s, and orientation models (%s)?", precLabel, sizeNote)
		case needCore:
			sizeNote := formatSAM3BytesNoBreak(totalBytes)
			if sizeNote == "" {
				sizeNote = "~890\u00A0MB"
			}
			title = "Download SAM3 Models"
			msg = fmt.Sprintf("Download ONNX Runtime and SAM3 %s models (%s)?", precLabel, sizeNote)
		default:
			sizeNote := formatSAM3BytesNoBreak(totalBytes)
			if sizeNote == "" {
				sizeNote = "~22\u00A0MB"
			}
			title = "Download Auto-Rotation Models"
			msg = fmt.Sprintf("Download text and document orientation models (%s)?", sizeNote)
		}
		e.confirmDialog = &confirmDialogState{
			Title:       title,
			Message:     msg,
			DetailLabel: "Cache folder",
			Detail:      status.Dir,
			YesLabel:    "Download",
			CancelLabel: "Cancel",
			YesVariant:  btnPrimary,
			OnYes: func() {
				e.confirmDialog = nil
				e.startSAM3Detect(true)
			},
			OnCancel: func() {
				e.confirmDialog = nil
			},
		}
		e.invalidate()
		return
	}
	e.startSAM3Detect(false)
}

func (e *EditorUI) startSAM3Detect(allowDownload bool) {
	if e.app == nil || !e.imageLoaded || e.cropSkipped || e.canRecrop || e.isBusy() {
		return
	}
	transGen := e.transitionGen
	e.sam3Gen++
	sGen := e.sam3Gen

	promptsStr := strings.TrimSpace(e.sam3Prompts)
	if promptsStr == "" {
		promptsStr = defaultSAM3PromptsText
		e.sam3Prompts = promptsStr
	}
	confPct := clamp(e.sam3Confidence, 5, 95)
	req := SAM3DetectRequest{
		Prompts:       parseSAM3PromptsUI(promptsStr),
		Confidence:    float64(confPct) / 100.0,
		AllowDownload: allowDownload,
		AutoRotate:    e.sam3AutoRotate,
	}

	e.sam3Detecting = true
	e.sam3PickerOpen = false
	e.sam3Objects = nil
	e.sam3Thumbs = nil
	e.sam3HoverIdx = -1
	e.sam3PickerFocus = 0
	e.sam3Progress = SAM3Progress{Active: true, Stage: "Starting SAM3…"}
	e.showStatus("Running SAM3 detection…")
	e.invalidate()

	opCancelled := e.beginPendingSAM3Op()
	seqApp, hasSeq := e.app.(sam3SeqBackend)
	var cancelSeq uint64
	if hasSeq {
		cancelSeq = seqApp.SAM3CancelSeq()
	}

	e.runBackend(func() {
		if opCancelled.Load() {
			return
		}
		var (
			res *SAM3DetectResult
			err error
		)
		if hasSeq {
			res, err = seqApp.SAM3DetectSeq(req, cancelSeq)
		} else {
			res, err = e.app.SAM3Detect(req)
		}
		if opCancelled.Load() {
			return
		}
		st := e.app.SAM3Status()
		e.postUI(func() {
			if e.transitionGen != transGen || e.sam3Gen != sGen {
				return
			}
			e.sam3Detecting = false
			e.sam3Progress = SAM3Progress{}
			e.setSAM3Status(st)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					e.showStatus("SAM3 detection cancelled")
					return
				}
				e.showError(err)
				return
			}
			if res == nil {
				return
			}
			thumbs := buildSAM3ThumbOps(res.Objects)
			objs := append([]SAM3Object(nil), res.Objects...)
			e.sam3Objects = objs
			e.sam3Thumbs = thumbs
			e.sam3HoverIdx = -1
			e.sam3PickerFocus = 0
			e.sam3Entry = &sam3EntryCache{
				Objects:    objs,
				Thumbs:     thumbs,
				Prompts:    promptsStr,
				Confidence: confPct,
				Device:     res.Device,
			}
			e.ensureSAM3WidgetSlices(len(objs))

			switch len(objs) {
			case 0:
				e.accSAM3SettingsOpen = true
				e.showStatus("No objects found — try different prompts or lower confidence")
			case 1:
				// Single element isolated: collapse settings and crop directly.
				e.accSAM3SettingsOpen = false
				e.handleSAM3Crop(0)
			default:
				// Multiple elements found: collapse settings and prompt to pick one.
				e.accSAM3SettingsOpen = false
				e.sam3PickerOpen = true
				e.sam3PickerFocus = 0
				if res.Message != "" {
					e.showStatus(res.Message)
				} else {
					e.showStatus(fmt.Sprintf("Found %d objects — pick one to crop", len(objs)))
				}
			}
		})
	})
}

func (e *EditorUI) cancelSAM3() {
	if !e.sam3Detecting && !e.sam3Cropping {
		return
	}
	wasCropping := e.sam3Cropping
	e.sam3Gen++
	e.cancelPendingSAM3Op()
	e.sam3Detecting = false
	e.sam3Cropping = false
	e.sam3Progress = SAM3Progress{}
	if wasCropping {
		e.loading = false
		e.loadingMessage = ""
	}
	if e.app != nil {
		e.app.CancelSAM3()
	}
	if wasCropping {
		if e.sam3AutoRotate {
			e.showStatus("SAM3 auto-rotation cancelled")
		} else {
			e.showStatus("SAM3 crop cancelled")
		}
	} else {
		e.showStatus("SAM3 detection cancelled")
	}
	e.invalidate()
}

func (e *EditorUI) handleSAM3Crop(index int) {
	if e.app == nil || !e.imageLoaded || e.isBusy() {
		return
	}
	if index < 0 || index >= len(e.sam3Objects) {
		return
	}
	if e.sam3AutoRotate {
		status := e.app.SAM3Status()
		e.setSAM3Status(status)
		if !status.OrientReady {
			sizeNote := formatSAM3BytesNoBreak(status.OrientMissingBytes)
			if sizeNote == "" {
				sizeNote = "~22\u00A0MB"
			}
			msg := fmt.Sprintf("Download text and document orientation models (%s)?", sizeNote)
			e.sam3PickerOpen = false
			e.confirmDialog = &confirmDialogState{
				Title:       "Download Auto-Rotation Models",
				Message:     msg,
				DetailLabel: "Cache folder",
				Detail:      status.Dir,
				YesLabel:    "Download",
				CancelLabel: "Cancel",
				YesVariant:  btnPrimary,
				OnYes: func() {
					e.confirmDialog = nil
					e.startSAM3Crop(index, true)
				},
				OnCancel: func() {
					e.confirmDialog = nil
				},
			}
			e.invalidate()
			return
		}
	}
	e.startSAM3Crop(index, false)
}

func (e *EditorUI) startSAM3Crop(index int, allowDownload bool) {
	if e.app == nil || !e.imageLoaded || e.isBusy() {
		return
	}
	if index < 0 || index >= len(e.sam3Objects) {
		return
	}
	gen := e.transitionGen
	e.sam3Gen++
	sGen := e.sam3Gen
	margin := clamp(e.sam3Margin, -50, 200)
	nonRectMargin := clampF64(e.sam3NonRectMargin, 0, 15)
	autoRotate := e.sam3AutoRotate
	e.sam3PickerOpen = false
	e.sam3HoverIdx = -1
	e.loading = true
	e.sam3Cropping = true
	if autoRotate {
		e.sam3Progress = SAM3Progress{Active: true, Stage: "Auto-rotating object…"}
		e.loadingMessage = "Auto-rotating object…"
		e.showStatus("Auto-rotating and cropping object…")
	} else {
		e.sam3Progress = SAM3Progress{Active: true, Stage: "Cropping object…"}
		e.loadingMessage = "Cropping object…"
		e.showStatus("Cropping object…")
	}
	e.invalidate()

	opCancelled := e.beginPendingSAM3Op()
	seqApp, hasSeq := e.app.(sam3SeqBackend)
	var cancelSeq uint64
	if hasSeq {
		cancelSeq = seqApp.SAM3CancelSeq()
	}

	e.runBackend(func() {
		if opCancelled.Load() {
			return
		}
		req := SAM3CropRequest{
			Index:            index,
			Margin:           margin,
			NonRectMarginPct: nonRectMargin,
			AutoRotate:       autoRotate,
			AllowDownload:    allowDownload,
		}
		var (
			res *ProcessResult
			err error
		)
		if hasSeq {
			res, err = seqApp.SAM3CropSeq(req, cancelSeq)
		} else {
			res, err = e.app.SAM3Crop(req)
		}
		if opCancelled.Load() {
			return
		}
		st := e.app.SAM3Status()
		e.postUI(func() {
			if e.transitionGen != gen || e.sam3Gen != sGen {
				return
			}
			e.loading = false
			e.loadingMessage = ""
			e.sam3Cropping = false
			e.sam3Progress = SAM3Progress{}
			e.setSAM3Status(st)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					if autoRotate {
						e.showStatus("SAM3 auto-rotation cancelled")
					} else {
						e.showStatus("SAM3 crop cancelled")
					}
					return
				}
				e.showError(err)
				return
			}
			e.sam3Objects = nil
			e.sam3Thumbs = nil
			e.sam3HoverIdx = -1
			e.canRecrop = true
			e.blackPoint = 0
			e.whitePoint = 255
			e.wholeBlackPoint = 0
			e.wholeWhitePoint = 255
			e.unsavedChanges = true
			if res != nil {
				e.setPreview(res.Preview)
				if res.Width > 0 && res.Height > 0 {
					e.realImageDims = image.Pt(res.Width, res.Height)
				}
				if res.DescreenReset {
					e.useDescreenTool = false
				}
				e.showStatus(res.Message)
			}
			e.flushPendingSave()
		})
	})
}

func (e *EditorUI) restoreSAM3FromCache() {
	if e.sam3Entry == nil || len(e.sam3Entry.Objects) == 0 {
		return
	}
	e.sam3Objects = append([]SAM3Object(nil), e.sam3Entry.Objects...)
	e.sam3Thumbs = append([]paint.ImageOp(nil), e.sam3Entry.Thumbs...)
	e.sam3HoverIdx = -1
	e.sam3PickerFocus = 0
	e.ensureSAM3WidgetSlices(len(e.sam3Objects))
}

func (e *EditorUI) layoutSAM3Panel(gtx layout.Context) layout.Dimensions {
	sam3Active := e.sam3Detecting || e.sam3Cropping
	if sam3Active && e.app != nil {
		e.sam3Progress = e.app.SAM3Progress()
		if e.sam3Cropping && e.sam3Progress.Stage != "" {
			e.loadingMessage = e.sam3Progress.Stage
		}
		gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(100 * time.Millisecond)})
	}
	if !e.sam3StatusLoaded && e.app != nil {
		e.refreshSAM3Status()
	}

	if sam3Active && e.btnSAM3Cancel.Clicked(gtx) {
		e.cancelSAM3()
		sam3Active = false
	}

	preCrop := !e.cropSkipped && !e.canRecrop
	enabled := preCrop && !e.isBusy()
	autoDetectEnabled := !e.isBusy()
	if e.chkSAM3AutoDetect.Clicked(gtx) && autoDetectEnabled {
		e.SetSAM3AutoDetect(!e.sam3AutoDetect)
	}
	if e.chkSAM3AutoRotate.Clicked(gtx) && enabled {
		e.SetSAM3AutoRotate(!e.sam3AutoRotate)
	}
	e.sam3PromptsIn.SyncExternal(gtx, e.sam3Prompts)

	infoMsg := "Segments objects with SAM3 text prompts (sam3-fg) and deskews the crop."
	if e.canRecrop || e.cropSkipped {
		infoMsg = "Object cropped. Adjust, save, or click Reset to choose another detected object."
	} else if len(e.sam3Objects) > 1 {
		infoMsg = fmt.Sprintf("%d objects found. Click one on the image, pick from the list below, or open the visual picker.", len(e.sam3Objects))
	}

	settingsTip := "Show SAM3 settings"
	if e.accSAM3SettingsOpen {
		settingsTip = "Hide SAM3 settings"
	}

	children := []layout.FlexChild{
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Bottom: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return e.layoutInfoBox(gtx, infoMsg)
			})
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			handleWrap := func(gtx layout.Context, w layout.Widget) layout.Dimensions {
				return e.tooltips.Wrap(gtx, "acc_sam3_settings", settingsTip, w)
			}
			return e.accSAM3Settings.LayoutHeaderless(gtx, e.th, e.accSAM3SettingsOpen, handleWrap, func() {
				e.accSAM3SettingsOpen = !e.accSAM3SettingsOpen
			}, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(12)}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Bottom: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(5)}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return e.tooltips.Wrap(gtx, "sam3_prompts", "Comma-separated object concepts passed to SAM3 (sam3-fg)", func(gtx layout.Context) layout.Dimensions {
										lbl := material.Label(e.th, unit.Sp(12), "Object Prompts")
										lbl.Color = colTextSubtle
										return lbl.Layout(gtx)
									})
								}),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return e.sam3PromptsIn.Layout(gtx, e.th, defaultSAM3PromptsText, enabled, &e.anyEditorFocused,
										func(v string) {
											e.sam3Prompts = v
											next := e.settings
											next.SAM3Prompts = v
											e.saveSettings(next)
										},
										func(_ string) {
											if e.imageLoaded && enabled {
												e.handleSAM3Detect()
											}
										},
									)
								}),
							)
						})
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Top: unit.Dp(2), Bottom: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(12)}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return e.layoutLabeledSlider(gtx, "Confidence", "sld_sam3_conf",
										"Minimum SAM3 detection score (5–95%)",
										func(gtx layout.Context) layout.Dimensions {
											return e.sldSAM3Confidence.LayoutInt(gtx, e.th, e.sam3Confidence, 5, 95, "%", unit.Dp(44), enabled,
												func(v int) { e.sam3Confidence = v },
												func(v int) {
													e.sam3Confidence = v
													next := e.settings
													next.SAM3Confidence = v
													e.saveSettings(next)
												},
											)
										})
								}),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return e.layoutLabeledSlider(gtx, "Rectangular Margin", "sld_sam3_margin",
										"Expand (+) or tighten (−) rectangular crops (booklets, cards, photos) in source pixels",
										func(gtx layout.Context) layout.Dimensions {
											return e.sldSAM3Margin.LayoutInt(gtx, e.th, e.sam3Margin, -50, 200, "px", unit.Dp(50), enabled,
												func(v int) { e.sam3Margin = v },
												func(v int) {
													e.sam3Margin = v
													next := e.settings
													next.SAM3Margin = v
													e.saveSettings(next)
												},
											)
										})
								}),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return e.layoutLabeledSlider(gtx, "Non-rectangular Margin", "sld_sam3_nonrect_margin",
										"Extra per-side padding (%) around discs, irregular shapes, and holed objects",
										func(gtx layout.Context) layout.Dimensions {
											val := clampF64(e.sam3NonRectMargin, 0, 15)
											return e.sldSAM3NonRectMargin.LayoutFloat(gtx, e.th, val, 0, 15, 0.5,
												fmt.Sprintf("%.1f%%", val), unit.Dp(50), enabled,
												func(v float64) { e.sam3NonRectMargin = v },
												func(v float64) {
													e.sam3NonRectMargin = v
													next := e.settings
													next.SAM3NonRectMargin = v
													e.saveSettings(next)
												},
											)
										})
								}),
							)
						})
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Top: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(12)}.Layout(gtx,
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return layout.Inset{Top: unit.Dp(2), Bottom: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
										return e.tooltips.Wrap(gtx, "chk_sam3_autodetect",
											"Automatically run SAM3 object detection as soon as an image is loaded or dragged in",
											func(gtx layout.Context) layout.Dimensions {
												return layoutCheckbox(gtx, e.th, &e.chkSAM3AutoDetect, e.sam3AutoDetect, "Auto-detect", "", autoDetectEnabled)
											})
									})
								}),
								layout.Rigid(func(gtx layout.Context) layout.Dimensions {
									return layout.Inset{Top: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
										return e.tooltips.Wrap(gtx, "chk_sam3_autorotate",
											"Detect text angle on discs/irregular shapes and 0°/90°/180°/270° upright orientation on rectangular crops",
											func(gtx layout.Context) layout.Dimensions {
												return layoutCheckbox(gtx, e.th, &e.chkSAM3AutoRotate, e.sam3AutoRotate, "Auto-rotate", "", enabled)
											})
									})
								}),
							)
						})
					}),
				)
			})
		}),
	}

	// Active progress card with cancel button during download / inference.
	if sam3Active {
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: unit.Dp(4)}.Layout(gtx, e.layoutSAM3ProgressCard)
		}))
	} else {
		// Compact runtime / asset status hint.
		if statusLine := sam3ModelStatusLine(e.sam3Status, e.settings.SAM3Precision, e.sam3AutoRotate); statusLine != "" {
			children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					lbl := material.Label(e.th, unit.Sp(11), statusLine)
					lbl.Color = colTextMuted
					return lbl.Layout(gtx)
				})
			}))
		}
	}

	// Quick object list in the sidebar when multiple objects are available on
	// the canvas (e.g. after dismissing the picker modal).
	if preCrop && len(e.sam3Objects) > 0 && !sam3Active {
		e.ensureSAM3WidgetSlices(len(e.sam3Objects))
		if e.btnSAM3OpenPicker.Clicked(gtx) && !e.isBusy() {
			e.sam3PickerOpen = true
		}
		for i := range e.sam3Objects {
			if e.sam3ListBtns[i].Clicked(gtx) && !e.isBusy() {
				e.handleSAM3Crop(i)
				break
			}
		}
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: unit.Dp(6)}.Layout(gtx, e.layoutSAM3SidebarList)
		}))
	}

	return layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(12)}.Layout(gtx, children...)
}

func (e *EditorUI) layoutSAM3ProgressCard(gtx layout.Context) layout.Dimensions {
	prog := e.sam3Progress
	stage := prog.Stage
	if stage == "" {
		stage = "Running SAM3…"
	}
	detail := ""
	frac := float32(-1)
	if prog.Total > 0 {
		frac = float32(clampF64(float64(prog.Done)/float64(prog.Total), 0, 1))
		if prog.Total > 1024*1024 {
			detail = fmt.Sprintf("%.1f / %.1f MB (%.0f%%)", float64(prog.Done)/(1<<20), float64(prog.Total)/(1<<20), frac*100)
		} else {
			detail = fmt.Sprintf("%d / %d", prog.Done, prog.Total)
		}
	}

	macro := op.Record(gtx.Ops)
	dims := layout.UniformInset(unit.Dp(10)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		rows := []layout.FlexChild{
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle, Gap: gtx.Dp(8)}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return drawSpinner(gtx, unit.Dp(14), unit.Dp(2), colBorder, colPrimary)
					}),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						lbl := material.Label(e.th, unit.Sp(12), stage)
						lbl.Color = colText
						return lbl.Layout(gtx)
					}),
				)
			}),
		}
		if frac >= 0 {
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				h := max(4, gtx.Dp(6))
				w := gtx.Constraints.Max.X
				track := image.Rect(0, 0, w, h)
				fillRRect(gtx.Ops, track, h/2, colBorder)
				fillW := int(math.Round(float64(w) * float64(frac)))
				if fillW > 0 {
					fillRRect(gtx.Ops, image.Rect(0, 0, fillW, h), h/2, colPrimary)
				}
				return layout.Dimensions{Size: image.Pt(w, h)}
			}))
		}
		if detail != "" {
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				lbl := material.Label(e.th, unit.Sp(11), detail)
				lbl.Color = colTextMuted
				return lbl.Layout(gtx)
			}))
		}
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			st := defaultButtonStyle(btnSecondary, "Cancel")
			st.FontSize = unit.Sp(11.5)
			st.Pad = layout.Inset{Top: unit.Dp(5), Bottom: unit.Dp(5), Left: unit.Dp(10), Right: unit.Dp(10)}
			return layoutButton(gtx, e.th, &e.btnSAM3Cancel, st)
		}))
		return layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(6)}.Layout(gtx, rows...)
	})
	call := macro.Stop()
	if gtx.Constraints.Max.X > dims.Size.X {
		dims.Size.X = gtx.Constraints.Max.X
	}
	rect := image.Rectangle{Max: dims.Size}
	fillRRect(gtx.Ops, rect, gtx.Dp(6), colSurface)
	strokeRRect(gtx.Ops, rect, gtx.Dp(6), float32(gtx.Dp(1)), colBorder)
	call.Add(gtx.Ops)
	return dims
}

func (e *EditorUI) layoutSAM3SidebarList(gtx layout.Context) layout.Dimensions {
	rows := []layout.FlexChild{
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					lbl := material.Label(e.th, unit.Sp(12), fmt.Sprintf("Detected Objects (%d)", len(e.sam3Objects)))
					lbl.Color = colTextSubtle
					lbl.Font.Weight = font.SemiBold
					return lbl.Layout(gtx)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					st := defaultButtonStyle(btnSecondary, "Visual picker")
					st.FontSize = unit.Sp(11)
					st.Pad = layout.Inset{Top: unit.Dp(4), Bottom: unit.Dp(4), Left: unit.Dp(8), Right: unit.Dp(8)}
					st.Enabled = !e.isBusy()
					return layoutButton(gtx, e.th, &e.btnSAM3OpenPicker, st)
				}),
			)
		}),
	}
	sidebarHovered := false
	for i, obj := range e.sam3Objects {
		i, obj := i, obj
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			clk := &e.sam3ListBtns[i]
			hovered := clk.Hovered()
			if hovered {
				sidebarHovered = true
				e.sam3HoverIdx = i
			}
			col := sam3ColorFor(i)
			label := obj.Label
			if label == "" {
				label = "object"
			}
			title := fmt.Sprintf("#%d  %s  (%d%%)", i+1, label, int(math.Round(obj.Score*100)))
			meta := fmt.Sprintf("%d×%d", obj.Width, obj.Height)
			if math.Abs(obj.Angle) >= 0.1 {
				meta += fmt.Sprintf("  %.1f°", obj.Angle)
			}

			return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				if hovered {
					pointer.CursorPointer.Add(gtx.Ops)
				}
				macro := op.Record(gtx.Ops)
				dims := layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6), Left: unit.Dp(8), Right: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle, Gap: gtx.Dp(8)}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							sz := gtx.Dp(10)
							fillRRect(gtx.Ops, image.Rect(0, 0, sz, sz), sz/2, col)
							return layout.Dimensions{Size: image.Pt(sz, sz)}
						}),
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							lbl := material.Label(e.th, unit.Sp(11.5), title)
							lbl.Color = colText
							lbl.MaxLines = 1
							return lbl.Layout(gtx)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							lbl := material.Label(e.th, unit.Sp(10.5), meta)
							lbl.Color = colTextMuted
							lbl.MaxLines = 1
							return lbl.Layout(gtx)
						}),
					)
				})
				call := macro.Stop()
				if gtx.Constraints.Max.X > dims.Size.X {
					dims.Size.X = gtx.Constraints.Max.X
				}
				bg := colSurface
				border := colBorder
				if hovered || e.sam3HoverIdx == i {
					bg = colSurfaceHover
					border = col
				}
				rect := image.Rectangle{Max: dims.Size}
				fillRRect(gtx.Ops, rect, gtx.Dp(4), bg)
				strokeRRect(gtx.Ops, rect, gtx.Dp(4), float32(gtx.Dp(1)), border)
				call.Add(gtx.Ops)
				return dims
			})
		}))
	}
	dims := layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(5)}.Layout(gtx, rows...)
	if sidebarHovered {
		e.sam3SidebarHovered = true
	} else if e.sam3SidebarHovered {
		e.sam3SidebarHovered = false
		e.sam3HoverIdx = -1
	}
	return dims
}

// layoutSAM3PickerModal prompts the user to choose one object when SAM3
// detected multiple distinct elements.
func (e *EditorUI) layoutSAM3PickerModal(gtx layout.Context) {
	if !e.sam3PickerOpen || len(e.sam3Objects) == 0 {
		e.sam3PickerOpen = false
		e.sam3HoverIdx = -1
		return
	}
	e.ensureSAM3WidgetSlices(len(e.sam3Objects))
	e.sam3PickerList.Axis = layout.Vertical

	if e.btnSAM3PickerClose.Clicked(gtx) {
		e.sam3PickerOpen = false
		e.sam3HoverIdx = -1
		return
	}
	for i := range e.sam3Objects {
		if e.sam3CardBtns[i].Clicked(gtx) {
			e.handleSAM3Crop(i)
			return
		}
	}

	layoutCenteredModal(gtx, &e.sam3PickerModalTags, colBackdropDark, unit.Dp(660), unit.Dp(560), func() {
		e.sam3PickerOpen = false
		e.sam3HoverIdx = -1
	}, func(gtx layout.Context) layout.Dimensions {
		return layout.UniformInset(unit.Dp(18)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			cols := 3
			if gtx.Constraints.Max.X < gtx.Dp(460) {
				cols = 2
			}
			rowCount := (len(e.sam3Objects) + cols - 1) / cols

			return layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(12)}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(3)}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							lbl := material.Label(e.th, unit.Sp(15), "Select Object to Crop")
							lbl.Color = colWhite
							lbl.Font.Weight = font.Bold
							return lbl.Layout(gtx)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							lbl := material.Label(e.th, unit.Sp(12), fmt.Sprintf("SAM3 detected %d objects. Click an object to isolate and deskew it, or press 1–%d.", len(e.sam3Objects), min(9, len(e.sam3Objects))))
							lbl.Color = colTextMuted
							return lbl.Layout(gtx)
						}),
					)
				}),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					return styledList(e.th, &e.sam3PickerList).Layout(gtx, rowCount, func(gtx layout.Context, rowIdx int) layout.Dimensions {
						start := rowIdx * cols
						rowChildren := make([]layout.FlexChild, 0, cols)
						for c := 0; c < cols; c++ {
							idx := start + c
							if idx >= len(e.sam3Objects) {
								rowChildren = append(rowChildren, layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
									return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
								}))
								continue
							}
							rowChildren = append(rowChildren, layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
								return e.layoutSAM3ObjectCard(gtx, idx)
							}))
						}
						return layout.Inset{Bottom: unit.Dp(10), Right: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layout.Flex{Axis: layout.Horizontal, Gap: gtx.Dp(10)}.Layout(gtx, rowChildren...)
						})
					})
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle, Gap: gtx.Dp(8)}.Layout(gtx,
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							lbl := material.Label(e.th, unit.Sp(11), "Tip: click \"Pick on image\" to inspect overlays directly on the full scan.")
							lbl.Color = colTextMuted
							return lbl.Layout(gtx)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							st := defaultButtonStyle(btnSecondary, "Pick on image")
							return layoutButton(gtx, e.th, &e.btnSAM3PickerClose, st)
						}),
					)
				}),
			)
		})
	})
}

func (e *EditorUI) layoutSAM3ObjectCard(gtx layout.Context, idx int) layout.Dimensions {
	obj := e.sam3Objects[idx]
	clk := &e.sam3CardBtns[idx]
	hovered := clk.Hovered()
	if hovered {
		e.sam3PickerFocus = idx
		e.sam3HoverIdx = idx
	}
	focused := idx == e.sam3PickerFocus
	accent := sam3ColorFor(idx)

	label := obj.Label
	if label == "" {
		label = "object"
	}
	title := fmt.Sprintf("#%d  %s", idx+1, label)
	meta := fmt.Sprintf("%d%% · %d×%d", int(math.Round(obj.Score*100)), obj.Width, obj.Height)
	if math.Abs(obj.Angle) >= 0.1 {
		meta += fmt.Sprintf(" · %.1f°", obj.Angle)
	}

	return clk.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		if hovered {
			pointer.CursorPointer.Add(gtx.Ops)
		}
		macro := op.Record(gtx.Ops)
		dims := layout.UniformInset(unit.Dp(8)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			thumbH := gtx.Dp(124)
			return layout.Flex{Axis: layout.Vertical, Gap: gtx.Dp(6)}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					w := max(1, gtx.Constraints.Max.X)
					box := image.Rect(0, 0, w, thumbH)
					fillRRect(gtx.Ops, box, gtx.Dp(4), colCanvasBg)
					if idx < len(e.sam3Thumbs) && e.sam3Thumbs[idx].Size() != (image.Point{}) {
						cg := gtx
						cg.Constraints = layout.Exact(image.Pt(w, thumbH))
						layout.UniformInset(unit.Dp(4)).Layout(cg, func(gtx layout.Context) layout.Dimensions {
							return widget.Image{Src: e.sam3Thumbs[idx], Fit: widget.Contain, Position: layout.Center}.Layout(gtx)
						})
					}
					// Number badge in top-left corner of thumbnail.
					badgePad := gtx.Dp(4)
					call, tsz := measureOverlayLabel(gtx, e.th, unit.Sp(11), fmt.Sprintf("#%d", idx+1), font.Bold, colWhite)
					bw := tsz.X + gtx.Dp(10)
					bh := max(gtx.Dp(18), tsz.Y+gtx.Dp(4))
					off := op.Offset(image.Pt(badgePad, badgePad)).Push(gtx.Ops)
					fillRRect(gtx.Ops, image.Rect(0, 0, bw, bh), gtx.Dp(4), color.NRGBA{R: accent.R, G: accent.G, B: accent.B, A: 220})
					to := op.Offset(image.Pt((bw-tsz.X)/2, (bh-tsz.Y)/2)).Push(gtx.Ops)
					call.Add(gtx.Ops)
					to.Pop()
					off.Pop()
					return layout.Dimensions{Size: image.Pt(w, thumbH)}
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := material.Label(e.th, unit.Sp(12), title)
					lbl.Color = colWhite
					lbl.Font.Weight = font.SemiBold
					lbl.MaxLines = 1
					return lbl.Layout(gtx)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := material.Label(e.th, unit.Sp(10.5), meta)
					lbl.Color = colTextMuted
					lbl.MaxLines = 1
					return lbl.Layout(gtx)
				}),
			)
		})
		call := macro.Stop()
		if gtx.Constraints.Max.X > dims.Size.X {
			dims.Size.X = gtx.Constraints.Max.X
		}
		rect := image.Rectangle{Max: dims.Size}
		bg := colCanvasBg
		border := colBorder
		borderW := float32(gtx.Dp(1))
		if hovered || focused {
			bg = colSurfaceHover
			border = accent
			borderW = float32(max(2, gtx.Dp(2)))
		}
		fillRRect(gtx.Ops, rect, gtx.Dp(6), bg)
		strokeRRect(gtx.Ops, rect, gtx.Dp(6), borderW, border)
		call.Add(gtx.Ops)
		return dims
	})
}

// hitTestSAM3Object returns the index of the smallest detected object whose
// hull or rotated crop box contains pt, or -1 if none match.
func hitTestSAM3Object(objs []SAM3Object, pt image.Point) int {
	fx, fy := float64(pt.X)+0.5, float64(pt.Y)+0.5
	best := -1
	bestArea := math.Inf(1)
	for i, o := range objs {
		inside := false
		if len(o.Hull) >= 3 {
			inside = pointInSAM3Poly(fx, fy, o.Hull)
		}
		if !inside {
			inside = pointInSAM3Poly(fx, fy, o.Corners[:])
		}
		if !inside {
			continue
		}
		area := float64(max(1, o.Width) * max(1, o.Height))
		if area < bestArea {
			bestArea = area
			best = i
		}
	}
	return best
}

func pointInSAM3Poly(x, y float64, poly []SAM3Point) bool {
	inside := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		a, b := poly[i], poly[j]
		if (a.Y > y) != (b.Y > y) {
			ix := a.X + (y-a.Y)*(b.X-a.X)/(b.Y-a.Y)
			if x < ix {
				inside = !inside
			}
		}
	}
	return inside
}

func formatSAM3Center(corners [4]SAM3Point) f32.Point {
	var sx, sy float64
	for _, c := range corners {
		sx += c.X
		sy += c.Y
	}
	return f32.Pt(float32(sx/4), float32(sy/4))
}

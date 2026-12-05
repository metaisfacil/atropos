package app

import "fmt"

// resetModeState clears warp, history, and adjustment-session state shared by
// every mode reset and cancels all in-flight asynchronous work (touch-up,
// corner detection, and SAM3 detection). Callers perform any mode-specific
// field cleanup (such as selectedCorners, disc fields, or lines) alongside it.
func (a *App) resetModeState() (descreenReset bool) {
	a.cancelTouchup()
	a.CancelCornerDetect()
	a.CancelSAM3()
	a.redoStack = nil
	a.undoStack = nil
	descreenReset = a.descreenResultImage != nil
	a.levelsBaseImage = nil
	a.levelsSelection = adjustmentSelectionKey{}
	a.descreenBaseImage = nil
	a.descreenResultImage = nil
	a.descreenSelection = adjustmentSelectionKey{}
	a.warpedImage = nil
	a.cropSkipped = false
	a.restorePreWarpCurrentImage()
	return descreenReset
}

// GetCleanPreview returns the current working image with no mode-specific
// overlay (no corner dots, no line guides). Called when switching modes so
// residual decorations from the departing mode do not bleed into the new one.
// In-progress corner selections are cleared while detectedCorners are kept for
// cached overlay restoration.
func (a *App) GetCleanPreview() (*ProcessResult, error) {
	a.cancelTouchup()
	a.redoStack = nil
	a.undoStack = nil
	a.logf("GetCleanPreview")

	// Clear in-progress selections; detected corners are preserved so the
	// frontend can restore the overlay when the user returns to corner mode.
	a.selectedCorners = nil

	img := a.workingImage()
	if img == nil {
		return nil, fmt.Errorf("no image loaded")
	}
	preview, err := a.imagePreviewURL(img)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	return &ProcessResult{
		Preview: preview,
		Width:   b.Dx(),
		Height:  b.Dy(),
		Message: "Ready",
	}, nil
}

package appapi

// Canonical editor mode identifiers. The five crop modes are mutually exclusive
// entry points into a scan rather than a chained pipeline.
const (
	ModeCorner = "corner"
	ModeDisc   = "disc"
	ModeLine   = "line"
	ModeNormal = "normal"
	ModeSAM3   = "sam3"
)

// AllModes returns every valid editor mode in display order.
func AllModes() []string {
	return []string{ModeCorner, ModeDisc, ModeLine, ModeNormal, ModeSAM3}
}

// IsValidMode reports whether mode is one of the five supported editor modes.
func IsValidMode(mode string) bool {
	switch mode {
	case ModeCorner, ModeDisc, ModeLine, ModeNormal, ModeSAM3:
		return true
	default:
		return false
	}
}

// Canonical warp fill modes, touch-up backends, and edge-crop directions.
const (
	WarpFillClamp    = "clamp"
	WarpFillSolid    = "fill"
	WarpFillOutpaint = "outpaint"

	TouchupBackendPatchMatch = "patchmatch"
	TouchupBackendIOPaint    = "iopaint"

	CropDirectionTop    = "top"
	CropDirectionBottom = "bottom"
	CropDirectionLeft   = "left"
	CropDirectionRight  = "right"
)

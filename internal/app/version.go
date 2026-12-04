package app

// defaultVersion is reported when package main did not supply a version
// (local `go run` sessions without -ldflags, and tests).
const defaultVersion = "dev"

// GetVersion returns the build version string supplied via Options.Version.
func (a *App) GetVersion() string {
	if a.version == "" {
		return defaultVersion
	}
	return a.version
}

// baseTitle returns the window title prefix used throughout the app.
// Format: "Atropos YYYYMMDD-xxxxxx" (or "Atropos dev" locally).
func (a *App) baseTitle() string {
	return "Atropos " + a.GetVersion()
}

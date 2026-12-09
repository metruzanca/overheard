package overheard

import (
	"os"
	"path/filepath"

	"codeberg.org/puregotk/puregotk/v4/glib"
)

// DefaultSessionsDir is <music>/overheard/sessions unless overridden. The
// recordings are media, so they live with the user's music rather than in an
// application data directory.
func DefaultSessionsDir() string {
	if v := os.Getenv("OVERHEARD_SESSIONS_DIR"); v != "" {
		return v
	}
	if dir := musicDir(); dir != "" {
		return filepath.Join(dir, "overheard", "sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "sessions"
	}
	return filepath.Join(home, "Music", "overheard", "sessions")
}

// musicDir asks the desktop for the localized music directory. A Flatpak
// sandbox only exposes the path it was granted, and that path loses its
// English name in localized sessions.
func musicDir() string {
	if v := os.Getenv("XDG_MUSIC_DIR"); v != "" {
		return v
	}
	return glib.GetUserSpecialDir(glib.GUserDirectoryMusicValue)
}

// DefaultModelsDir keeps downloaded models out of the recordings folder;
// models are application data.
func DefaultModelsDir() string {
	if v := os.Getenv("OVERHEARD_MODELS_DIR"); v != "" {
		return v
	}
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "models"
		}
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "overheard", "models")
}

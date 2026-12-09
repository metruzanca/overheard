package overheard

import (
	"os"
	"path/filepath"
)

// DefaultSessionsDir is ~/Music/overheard/sessions unless overridden. The
// recordings are media, so they live with the user's music rather than in an
// application data directory.
func DefaultSessionsDir() string {
	if v := os.Getenv("OVERHEARD_SESSIONS_DIR"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "sessions"
	}
	return filepath.Join(home, "Music", "overheard", "sessions")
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

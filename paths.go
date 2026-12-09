package main

import (
	"os"
	"path/filepath"
)

// defaultSessionsDir is ~/Music/overheard/sessions unless overridden. The
// recordings are media, so they live with the user's music rather than in an
// application data directory.
func defaultSessionsDir() string {
	if v := os.Getenv("OVERHEARD_SESSIONS_DIR"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "sessions"
	}
	return filepath.Join(home, "Music", "overheard", "sessions")
}

// defaultModelsDir keeps downloaded models out of the recordings folder;
// models are application data.
func defaultModelsDir() string {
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

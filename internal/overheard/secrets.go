package overheard

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// secrets holds values that must not cross the D-Bus boundary to the window
// and must not sit in settings.json, which both processes rewrite.
type secrets struct {
	SummaryAPIKey string `json:"summary_api_key,omitempty"`
}

func secretsPath() (string, error) {
	path, err := settingsPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "secrets.json"), nil
}

func loadSecrets() secrets {
	var s secrets
	path, err := secretsPath()
	if err != nil {
		return s
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	_ = json.Unmarshal(data, &s)
	return s
}

func (s secrets) save() error {
	path, err := secretsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return err
	}
	// WriteFile only applies the mode when it creates the file.
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	return nil
}

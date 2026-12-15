package overheard

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// settings is the small amount of state that must survive between runs.
type settings struct {
	OpenOnStartup        bool   `json:"open_on_startup"`
	MicSource            string `json:"mic_source,omitempty"`
	SystemSink           string `json:"system_sink,omitempty"`
	ModelID              string `json:"model_id,omitempty"`
	Language             string `json:"language,omitempty"`
	Diarize              bool   `json:"diarize"`
	DisableEchoReduction bool   `json:"disable_echo_reduction,omitempty"`

	// Summaries are opt-in. BaseURL and Model must both be set before the
	// feature does anything; the API key stays in secrets.json.
	SummaryBaseURL   string            `json:"summary_base_url,omitempty"`
	SummaryModel     string            `json:"summary_model,omitempty"`
	SummaryTemplate  string            `json:"summary_template,omitempty"`
	SummaryTemplates []summaryTemplate `json:"summary_templates,omitempty"`
}

// diarizationEnabled reports whether speaker identification should run. The
// saved setting is ignored while the global feature flag is off.
func (s settings) diarizationEnabled() bool {
	return speakerIdentificationEnabled && s.Diarize
}

func settingsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "overheard", "settings.json"), nil
}

func loadSettings() settings {
	var s settings
	path, err := settingsPath()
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

func (s settings) save() error {
	path, err := settingsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

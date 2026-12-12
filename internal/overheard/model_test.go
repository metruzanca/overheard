package overheard

import (
	"strings"
	"testing"
)

func TestModelCatalog(t *testing.T) {
	seen := map[string]bool{}
	for _, m := range modelCatalog {
		if seen[m.ID] {
			t.Errorf("duplicate model id %q", m.ID)
		}
		seen[m.ID] = true
		if m.Name == "" || m.URL == "" || m.Languages == "" {
			t.Errorf("%s: incomplete metadata", m.ID)
		}
		if len(m.SHA256) != 64 {
			t.Errorf("%s: bad sha256 %q", m.ID, m.SHA256)
		}
		if len(m.files()) == 0 {
			t.Errorf("%s: no required files", m.ID)
		}
		if m.ready(t.TempDir()) {
			t.Errorf("%s: empty directory must not be ready", m.ID)
		}
	}
	if _, ok := modelByID(defaultModelID); !ok {
		t.Fatalf("default model %q is not in the catalog", defaultModelID)
	}
}

func TestModelCommands(t *testing.T) {
	parakeet := defaultModel()
	args := parakeet.command("/m", "a.wav", 4, "")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--encoder=/m/encoder.int8.onnx",
		"--joiner=/m/joiner.int8.onnx",
		"--model-type=nemo_transducer",
		"--num-threads=4",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("parakeet args missing %q: %v", want, args)
		}
	}
	if args[len(args)-1] != "a.wav" {
		t.Errorf("wav should be last: %v", args)
	}

	whisper, _ := modelByID("whisper-base")
	args = whisper.command("/m", "a.wav", 2, "de")
	joined = strings.Join(args, " ")
	for _, want := range []string{
		"--whisper-encoder=/m/base-encoder.int8.onnx",
		"--model-type=whisper",
		"--whisper-language=de",
		"--whisper-enable-token-timestamps=true",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("whisper args missing %q: %v", want, args)
		}
	}
	if strings.Contains(strings.Join(whisper.command("/m", "a.wav", 2, ""), " "), "--whisper-language=") {
		t.Error("auto language should not pass --whisper-language")
	}

	sense, _ := modelByID("sensevoice-small")
	joined = strings.Join(sense.command("/m", "a.wav", 2, ""), " ")
	if !strings.Contains(joined, "--sense-voice-model=/m/model.int8.onnx") ||
		!strings.Contains(joined, "--sense-voice-language=auto") {
		t.Errorf("sensevoice args: %v", joined)
	}
}

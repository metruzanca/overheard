package overheard

import (
	"strings"
	"testing"
)

func TestMixFilterWithoutEchoReduction(t *testing.T) {
	got := mixFilter(false)
	if !strings.Contains(got, "amix=inputs=2") {
		t.Errorf("mix filter = %q", got)
	}
	if strings.Contains(got, "anlms") {
		t.Errorf("plain mix should not include echo cancellation: %q", got)
	}
}

func TestMixFilterWithEchoReduction(t *testing.T) {
	got := mixFilter(true)
	for _, want := range []string{"asplit=2", "anlms=order=8192", "out_mode=o", "amix=inputs=2"} {
		if !strings.Contains(got, want) {
			t.Errorf("mix filter %q missing %q", got, want)
		}
	}
}

func TestDecodeSetupEchoReductionDefault(t *testing.T) {
	a := New(t.TempDir(), t.TempDir())
	a.mu.Lock()
	a.cfg.Diarize = false
	a.cfg.DisableEchoReduction = false
	a.mu.Unlock()
	if !a.decodeSetupFor(modelSet{}, nil).EchoReduction {
		t.Error("echo reduction should default on")
	}

	a.mu.Lock()
	a.cfg.DisableEchoReduction = true
	a.mu.Unlock()
	if a.decodeSetupFor(modelSet{}, nil).EchoReduction {
		t.Error("echo reduction should be off after the setting")
	}
}

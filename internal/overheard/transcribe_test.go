package overheard

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubSherpa replaces the decoder with a shell script for the duration of a
// test.
func stubSherpa(t *testing.T, script string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sherpa-onnx-offline")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	old := sherpaCmd
	sherpaCmd = func(ctx context.Context, m modelSet, wav string, threads int) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", path)
	}
	t.Cleanup(func() { sherpaCmd = old })
}

// TestTranscribeTrackParsesLargeStdout keeps the regression from the installed
// Flatpak honest: sherpa-onnx interleaves stderr with a large stdout result
// when both share one pipe, and the result must still parse.
func TestTranscribeTrackParsesLargeStdout(t *testing.T) {
	stubSherpa(t, `#!/bin/sh
printf '{"text":"ok","tokens":['
i=0
while [ "$i" -lt 1500 ]; do printf '" w%d",' "$i"; i=$((i+1)); done
printf '----\nnum threads: 4\n' >&2
sleep 0.2
printf '" end"],"timestamps":['
i=0
while [ "$i" -lt 1500 ]; do printf '%d.0,' "$i"; i=$((i+1)); done
printf '0]}'
`)

	segs, err := transcribeTrack(context.Background(), modelSet{}, "ignored.wav", 1, nil)
	if err != nil {
		t.Fatalf("transcribeTrack: %v", err)
	}
	if len(segs) == 0 {
		t.Fatal("no segments")
	}
	if !strings.Contains(segs[0].Text, "w0") {
		t.Errorf("unexpected text: %q", segs[0].Text)
	}
}

func TestTranscribeTrackReportsStderrOnFailure(t *testing.T) {
	stubSherpa(t, "#!/bin/sh\nprintf 'boom: bad model\\n' >&2\nexit 1\n")

	_, err := transcribeTrack(context.Background(), modelSet{}, "ignored.wav", 1, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "boom: bad model") {
		t.Errorf("error lost stderr: %v", err)
	}
}

func TestTranscribeTrackReportsEmptyOutput(t *testing.T) {
	stubSherpa(t, "#!/bin/sh\nprintf 'no json here\\n'\n")

	_, err := transcribeTrack(context.Background(), modelSet{}, "ignored.wav", 1, nil)
	if err == nil || !strings.Contains(err.Error(), "no recognisable result") {
		t.Fatalf("got %v, want a no-result error", err)
	}
}

func TestTranscribeTrackHonoursContext(t *testing.T) {
	// exec replaces the shell so the context kills the process that holds
	// the output pipe, the way it would kill sherpa-onnx itself.
	stubSherpa(t, "#!/bin/sh\nexec sleep 5\n")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := transcribeTrack(ctx, modelSet{}, "ignored.wav", 1, nil); err == nil {
		t.Fatal("expected a context error")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("cancellation took %v", elapsed)
	}
}

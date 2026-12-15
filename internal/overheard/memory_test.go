package overheard

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestParseMemTotal(t *testing.T) {
	got := parseMemTotal(strings.NewReader("MemTotal:       16384000 kB\nMemFree: 100 kB\n"))
	if want := int64(16384000) << 10; got != want {
		t.Errorf("MemTotal = %d, want %d", got, want)
	}
}

func TestRecognitionBudgetScales(t *testing.T) {
	t.Setenv("OVERHEARD_ASR_MEMORY_MB", "")
	model := int64(600 << 20)
	small := computeRecognitionBudget(8<<30, model, 8)
	large := computeRecognitionBudget(32<<30, model, 16)
	if large.LimitBytes <= small.LimitBytes {
		t.Errorf("limit did not grow with RAM: small %d, large %d", small.LimitBytes, large.LimitBytes)
	}
	if small.LimitBytes > (8<<30)/4+model*2 {
		t.Errorf("small budget %d is not a fraction of RAM", small.LimitBytes)
	}
	if large.ChunkMs < small.ChunkMs {
		t.Errorf("chunk shrank on a bigger machine: small %d, large %d", small.ChunkMs, large.ChunkMs)
	}
	if large.ChunkMs > maxRecognitionChunkMs || small.ChunkMs < minRecognitionChunkMs {
		t.Errorf("chunk out of bounds: %d, %d", small.ChunkMs, large.ChunkMs)
	}
	if small.Threads < 1 || large.Threads > maxRecognitionThreads {
		t.Errorf("bad thread counts: small %d, large %d", small.Threads, large.Threads)
	}

	bigModel := computeRecognitionBudget(32<<30, 2<<30, 16)
	if bigModel.LimitBytes <= large.LimitBytes {
		t.Errorf("limit should scale with model size: %d vs %d", bigModel.LimitBytes, large.LimitBytes)
	}
	if bigModel.ChunkMs < minRecognitionChunkMs || bigModel.ChunkMs > maxRecognitionChunkMs {
		t.Errorf("big model chunk out of bounds: %d", bigModel.ChunkMs)
	}
}

func TestRecognitionBudgetHonoursOverride(t *testing.T) {
	t.Setenv("OVERHEARD_ASR_MEMORY_MB", "1024")
	b := computeRecognitionBudget(32<<30, 600<<20, 8)
	if b.LimitBytes != 1024<<20 {
		t.Errorf("limit = %d MiB, want 1024", b.LimitBytes>>20)
	}
}

func TestProcessRSSReportsSelf(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("RSS is read from /proc on Linux")
	}
	if rss := processRSSBytes(0); rss != 0 {
		t.Errorf("missing process should report 0, got %d", rss)
	}
}

func TestRunMonitoredKillsOverLimit(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("watchdog uses /proc on Linux")
	}
	cmd := exec.Command("sh", "-c", "sleep 10")
	err := runMonitored(context.Background(), cmd, 1)
	if !errors.Is(err, errMemoryLimit) {
		t.Fatalf("err = %v, want memory limit", err)
	}
}

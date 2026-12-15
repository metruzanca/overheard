package overheard

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// recognitionModelFactor accounts for weights, the runtime and standard
	// scratch buffers loaded with a model.
	recognitionModelFactor = 2
	recognitionFixedBytes  = 256 << 20
	// recognitionChunkWork is the measured upper bound per second of audio
	// inside the acoustic model. It scales the chunk length to the memory
	// budget instead of growing until the kernel OOM killer fires.
	recognitionChunkWork = 20 << 20

	minRecognitionChunkMs = 20_000
	maxRecognitionChunkMs = 120_000
	maxRecognitionThreads = 4
)

// recognitionBudget is the resource envelope for one decoder process. The
// limit is a hard cap enforced by a parent watchdog and rlimits; ChunkMs is
// chosen so a chunk's expected peak stays under that cap.
type recognitionBudget struct {
	LimitBytes int64
	ChunkMs    int64
	Threads    int
}

var errMemoryLimit = errors.New("transcription memory limit exceeded")

// parseMemTotal reads MemTotal from /proc/meminfo.
func parseMemTotal(r io.Reader) int64 {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "MemTotal:" {
			kib, err := strconv.ParseInt(fields[1], 10, 64)
			if err == nil {
				return kib << 10
			}
		}
	}
	return 0
}

func totalRAMBytes() int64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 8 << 30
	}
	defer f.Close()
	if total := parseMemTotal(f); total > 0 {
		return total
	}
	return 8 << 30
}

// computeRecognitionBudget derives the hard cap and chunk length from system
// RAM, the model size on disk and the CPU count. Bigger machines and smaller
// models get longer chunks; the cap itself stays a fraction of RAM and scales
// with the model.
func computeRecognitionBudget(totalRAM, modelBytes int64, cpus int) recognitionBudget {
	if totalRAM <= 0 {
		totalRAM = 8 << 30
	}
	if modelBytes <= 0 {
		modelBytes = 500 << 20
	}

	// Never spend more than a quarter of RAM, and keep the model cap tied to
	// the model's size so a large machine is not allowed to balloon.
	limit := totalRAM / 4
	if modelCap := modelBytes*4 + 1<<30; limit > modelCap {
		limit = modelCap
	}
	floor := modelBytes*2 + recognitionFixedBytes
	if limit < floor {
		limit = floor
	}
	if ceiling := totalRAM * 3 / 4; limit > ceiling && ceiling >= recognitionFixedBytes {
		limit = ceiling
	}
	if limit < recognitionFixedBytes {
		limit = recognitionFixedBytes
	}

	if override := os.Getenv("OVERHEARD_ASR_MEMORY_MB"); override != "" {
		if mb, err := strconv.ParseInt(strings.TrimSpace(override), 10, 64); err == nil && mb > 0 {
			limit = mb << 20
		}
	}

	modelFootprint := modelBytes * recognitionModelFactor
	available := limit - modelFootprint - recognitionFixedBytes
	chunkMs := int64(0)
	if available > 0 {
		chunkMs = available / (recognitionChunkWork / 1000) // bytes / bytes per ms
	}
	if chunkMs < minRecognitionChunkMs {
		chunkMs = minRecognitionChunkMs
	}
	if chunkMs > maxRecognitionChunkMs {
		chunkMs = maxRecognitionChunkMs
	}

	threads := cpus - 1
	if threads < 1 {
		threads = 1
	}
	if threads > maxRecognitionThreads {
		threads = maxRecognitionThreads
	}
	// Very small budgets should not multiply scratch buffers across threads.
	if threads > 1 && limit/(int64(threads)*recognitionFixedBytes) < 2 {
		threads = 1
	}
	return recognitionBudget{LimitBytes: limit, ChunkMs: chunkMs, Threads: threads}
}

// modelDiskBytes reports the size of the model files on disk, falling back to
// the catalog archive size when they are not unpacked.
func modelDiskBytes(m modelSet) int64 {
	var total int64
	for _, name := range m.Spec.files() {
		if info, err := os.Stat(m.Dir + string(os.PathSeparator) + name); err == nil {
			total += info.Size()
		}
	}
	if total > 0 {
		return total
	}
	return m.Spec.Size
}

func recognitionBudgetFor(m modelSet) recognitionBudget {
	return computeRecognitionBudget(totalRAMBytes(), modelDiskBytes(m), runtime.NumCPU())
}

// wrapWithLimit makes cmd go through our own hidden helper first. The helper
// sets rlimits and execs the real binary in place, so the PID does not change
// and cancellation still reaches the decoder.
func wrapWithLimit(cmd *exec.Cmd, limit int64) error {
	if limit <= 0 {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate helper binary: %w", err)
	}
	origPath := cmd.Path
	origArgs := cmd.Args
	if origPath == "" {
		return fmt.Errorf("decoder command has no path")
	}
	if len(origArgs) == 0 {
		origArgs = []string{origPath}
	}
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	env = append(env, "MALLOC_ARENA_MAX=2")
	cmd.Env = env
	cmd.Path = exe
	cmd.Args = append([]string{exe, "__exec-limited", strconv.FormatInt(limit, 10), origPath}, origArgs[1:]...)
	return nil
}

// runMonitored starts cmd and samples its resident memory. If the process
// crosses the limit it is killed and errMemoryLimit is returned. With limit 0
// it just waits like cmd.Run.
func runMonitored(ctx context.Context, cmd *exec.Cmd, limit int64) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	if limit <= 0 {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			<-done
			return ctx.Err()
		}
	}

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			if rss := processRSSBytes(cmd.Process.Pid); rss > limit {
				_ = cmd.Process.Kill()
				<-done
				return fmt.Errorf("%w: used %d MiB, limit %d MiB",
					errMemoryLimit, rss>>20, limit>>20)
			}
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			<-done
			return ctx.Err()
		}
	}
}

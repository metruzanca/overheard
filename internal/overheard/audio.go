package overheard

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const bytesPerMs = sampleRate * channels * bytesPerSample / 1000

// writeTimeline concatenates the parts of one origin onto a single 48 kHz
// stereo timeline, filling gaps with silence. parts must be ordered by start.
func writeTimeline(parts []*part, out string) (int64, error) {
	if len(parts) == 0 {
		return 0, fmt.Errorf("no parts to assemble")
	}
	sorted := make([]*part, len(parts))
	copy(sorted, parts)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].StartMs < sorted[j].StartMs })

	f, err := os.Create(out)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 1<<20)
	// Placeholder header, patched once the real length is known.
	if _, err := w.Write(make([]byte, 44)); err != nil {
		return 0, err
	}

	silence := make([]byte, 64*bytesPerMs)
	writeSilence := func(n int64) error {
		for n > 0 {
			chunk := int64(len(silence))
			if chunk > n {
				chunk = n
			}
			if _, err := w.Write(silence[:chunk]); err != nil {
				return err
			}
			n -= chunk
		}
		return nil
	}

	var written int64
	for _, p := range sorted {
		start := p.StartMs * bytesPerMs
		if start < written {
			start = written
		}
		if err := writeSilence(start - written); err != nil {
			return 0, err
		}
		written = start

		in, err := os.Open(p.File)
		if err != nil {
			return 0, fmt.Errorf("open part %s: %w", p.File, err)
		}
		n, err := io.Copy(w, in)
		in.Close()
		if err != nil {
			return 0, err
		}
		written += n
	}

	if err := w.Flush(); err != nil {
		return 0, err
	}
	dataSize := written
	if err := writeWAVHeader(f, dataSize); err != nil {
		return 0, err
	}
	if err := f.Sync(); err != nil {
		return 0, err
	}
	return dataSize / bytesPerMs, nil
}

func writeWAVHeader(f io.WriteSeeker, dataSize int64) error {
	var hdr [44]byte
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(36+dataSize))
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	binary.LittleEndian.PutUint16(hdr[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(hdr[22:24], channels)
	binary.LittleEndian.PutUint32(hdr[24:28], sampleRate)
	binary.LittleEndian.PutUint32(hdr[28:32], sampleRate*channels*bytesPerSample)
	binary.LittleEndian.PutUint16(hdr[32:34], channels*bytesPerSample)
	binary.LittleEndian.PutUint16(hdr[34:36], bytesPerSample*8)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], uint32(dataSize))
	_, err := f.Seek(0, io.SeekStart)
	if err != nil {
		return err
	}
	_, err = f.Write(hdr[:])
	return err
}

func requireTool(name string) error {
	if _, err := exec.LookPath(name); err != nil {
		return fmt.Errorf("%s is not on PATH; run the app inside the project nix shell", name)
	}
	return nil
}

func runFFmpeg(args ...string) error {
	cmd := exec.Command("ffmpeg", append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func encodeOpus(wav, out string) error {
	return runFFmpeg("-i", wav, "-c:a", "libopus", "-b:a", "64k", "-ar", "48000", "-ac", "2", out)
}

func makeASRWav(wav, out string) error {
	return runFFmpeg("-i", wav, "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", out)
}

// reduceEcho subtracts the system track from the microphone before
// recognition. anlms learns the delay and gain of the acoustic path, so the
// reference comes first and the microphone second.
func reduceEcho(mic, system, out string) error {
	return runFFmpeg("-i", system, "-i", mic,
		"-filter_complex", "[0:a][1:a]anlms=order=2048:mu=0.5:out_mode=o",
		"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", out)
}

// mixFilter builds the playback filter graph. The echo-cancelled branch uses
// the system track twice: once as the adaptive reference and once in the mix.
func mixFilter(reduceEcho bool) string {
	if !reduceEcho {
		return "[0:a][1:a]amix=inputs=2:duration=longest:normalize=1"
	}
	return "[1:a]asplit=2[sys1][sys2];" +
		"[sys1][0:a]anlms=order=8192:mu=0.5:out_mode=o[clean];" +
		"[clean][sys2]amix=inputs=2:duration=longest:normalize=1"
}

// mixTracks mixes the two archived tracks for in-app playback. When
// reduceEcho is set, the microphone is cleaned with the system track as the
// reference first, so the leaked system voice is not heard twice.
func mixTracks(mic, system, out string, reduceEcho bool) error {
	return runFFmpeg("-i", mic, "-i", system,
		"-filter_complex", mixFilter(reduceEcho),
		"-c:a", "libopus", "-b:a", "64k", "-ar", "48000", "-ac", "2", out)
}

// mixTracksFromMono handles the case where only one track exists.
func copyTrack(src, out string) error {
	return runFFmpeg("-i", src, "-c:a", "libopus", "-b:a", "64k", out)
}

func workDir(sessionDir string) string { return filepath.Join(sessionDir, ".work") }

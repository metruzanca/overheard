package overheard

import (
	"bytes"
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

// oggDurationMs returns the duration of an Ogg Opus file. It walks the page
// headers and trusts only complete pages, so a part cut off by a crash still
// reports the audio that made it to disk.
func oggDurationMs(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0
	}
	size := info.Size()
	var pos int64
	var granule, preskip uint64
	first := true
	for {
		var hdr [27]byte
		if _, err := io.ReadFull(f, hdr[:]); err != nil {
			break
		}
		pos += 27
		if string(hdr[0:4]) != "OggS" {
			break
		}
		nseg := int(hdr[26])
		lacing := make([]byte, nseg)
		if _, err := io.ReadFull(f, lacing); err != nil {
			break
		}
		pos += int64(nseg)
		var body int64
		for _, n := range lacing {
			body += int64(n)
		}
		if pos+body > size {
			break
		}
		if first {
			buf := make([]byte, body)
			if _, err := io.ReadFull(f, buf); err != nil {
				break
			}
			if len(buf) >= 12 && string(buf[:8]) == "OpusHead" {
				preskip = uint64(binary.LittleEndian.Uint16(buf[10:12]))
			}
			first = false
		} else if _, err := f.Seek(pos+body, io.SeekStart); err != nil {
			break
		}
		pos += body
		if g := int64(binary.LittleEndian.Uint64(hdr[6:14])); g >= 0 {
			granule = uint64(g)
		}
	}
	if granule <= preskip {
		return 0
	}
	return int64((granule - preskip) * 1000 / sampleRate)
}

// writeTrack concatenates the parts of one origin onto a single 48 kHz stereo
// timeline, filling gaps with silence. It writes raw PCM to w. Parts already
// in the raw PCM format are copied directly; encoded parts are decoded through
// decodePart.
func writeTrack(parts []*part, w io.Writer, decodePart func(*part, io.Writer) (int64, error)) (int64, error) {
	if len(parts) == 0 {
		return 0, fmt.Errorf("no parts to assemble")
	}
	sorted := make([]*part, len(parts))
	copy(sorted, parts)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].StartMs < sorted[j].StartMs })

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

		var n int64
		var err error
		if strings.HasSuffix(p.File, ".pcm") {
			var in *os.File
			in, err = os.Open(p.File)
			if err != nil {
				return 0, fmt.Errorf("open part %s: %w", p.File, err)
			}
			n, err = io.Copy(w, in)
			in.Close()
		} else if decodePart != nil {
			n, err = decodePart(p, w)
		} else {
			err = fmt.Errorf("no decoder for part %s", p.File)
		}
		if err != nil {
			return 0, err
		}
		written += n
	}
	return written / bytesPerMs, nil
}

// decodePartFFmpeg decodes an Ogg Opus part to raw 48 kHz stereo PCM. A part
// cut off by a crash may decode partially and then report an error; the audio
// decoded before that point is kept.
func decodePartFFmpeg(p *part, w io.Writer) (int64, error) {
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error",
		"-i", p.File,
		"-f", "s16le", "-ar", fmt.Sprint(sampleRate), "-ac", fmt.Sprint(channels), "pipe:1",
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(w, stdout)
	waitErr := cmd.Wait()
	if copyErr != nil {
		return n, copyErr
	}
	if waitErr != nil {
		if n == 0 {
			return 0, withCommandOutput(fmt.Errorf("decode part %s: %w", p.File, waitErr), stderr.String())
		}
		logf("part %s was truncated; kept %d ms of audio: %v", filepath.Base(p.File), n/bytesPerMs, waitErr)
	}
	return n, nil
}

// assembleTrack streams the parts of one origin through ffmpeg into an Ogg
// Opus track. It never materializes the whole timeline in memory or as a
// temporary WAV.
func assembleTrack(parts []*part, out string) (int64, error) {
	if len(parts) == 0 {
		return 0, fmt.Errorf("no parts to assemble")
	}
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "s16le", "-ar", fmt.Sprint(sampleRate), "-ac", fmt.Sprint(channels), "-i", "pipe:0",
		"-c:a", "libopus", "-b:a", "64k", "-ar", fmt.Sprint(sampleRate), "-ac", fmt.Sprint(channels), out,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	durationMs, err := writeTrack(parts, stdin, decodePartFFmpeg)
	if err != nil {
		stdin.Close()
		_ = cmd.Wait()
		return 0, err
	}
	if err := stdin.Close(); err != nil {
		_ = cmd.Wait()
		return 0, err
	}
	if err := cmd.Wait(); err != nil {
		return 0, withCommandOutput(fmt.Errorf("encode track: %w", err), stderr.String())
	}
	return durationMs, nil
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

package overheard

import (
	"archive/tar"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	modelName        = "parakeet-unified-en-0.6b-int8"
	modelArchiveName = "sherpa-onnx-nemo-parakeet-unified-en-0.6b-int8-non-streaming"
	modelArchiveURL  = "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/" + modelArchiveName + ".tar.bz2"
	modelArchiveSHA  = "99f63605b3a85a54c250c0869670a687b7d6598a47bf2421515e1f839a76e150"
	modelArchiveSize = 501350460
	modelThreads     = 6
)

// modelSet is the group of files sherpa-onnx needs to decode with Parakeet.
type modelSet struct {
	Dir     string
	Encoder string
	Decoder string
	Joiner  string
	Tokens  string
}

func modelSetIn(modelsRoot string) modelSet {
	dir := filepath.Join(modelsRoot, modelName)
	return modelSet{
		Dir:     dir,
		Encoder: filepath.Join(dir, "encoder.int8.onnx"),
		Decoder: filepath.Join(dir, "decoder.int8.onnx"),
		Joiner:  filepath.Join(dir, "joiner.int8.onnx"),
		Tokens:  filepath.Join(dir, "tokens.txt"),
	}
}

func (m modelSet) ready() bool {
	for _, f := range []string{m.Encoder, m.Decoder, m.Joiner, m.Tokens} {
		if info, err := os.Stat(f); err != nil || info.Size() == 0 {
			return false
		}
	}
	return true
}

// ensureModel returns a usable model, downloading and extracting it on first
// use. progress is called with bytes downloaded so far.
func ensureModel(ctx context.Context, modelsRoot string, progress func(done, total int64)) (modelSet, error) {
	set := modelSetIn(modelsRoot)
	if set.ready() {
		return set, nil
	}
	if err := os.MkdirAll(modelsRoot, 0o755); err != nil {
		return set, fmt.Errorf("create model directory: %w", err)
	}

	archive, err := downloadModel(ctx, modelsRoot, progress)
	if err != nil {
		return set, err
	}
	defer os.Remove(archive)

	extractDir, err := os.MkdirTemp(modelsRoot, ".extract-")
	if err != nil {
		return set, err
	}
	defer os.RemoveAll(extractDir)

	if err := extractTarBz2(archive, extractDir); err != nil {
		return set, fmt.Errorf("extract model: %w", err)
	}
	src := filepath.Join(extractDir, modelArchiveName)
	if _, err := os.Stat(src); err != nil {
		// The archive may have been packed without its top level directory.
		src = extractDir
	}
	_ = os.RemoveAll(set.Dir)
	if err := os.Rename(src, set.Dir); err != nil {
		// Rename across a filesystem boundary should not happen, but fall
		// back to copying if it does.
		if err := copyDir(src, set.Dir); err != nil {
			return set, fmt.Errorf("install model: %w", err)
		}
	}
	if !set.ready() {
		return set, fmt.Errorf("model extracted but required files are missing in %s", set.Dir)
	}
	return set, nil
}

func downloadModel(ctx context.Context, modelsRoot string, progress func(done, total int64)) (string, error) {
	tmp, err := os.CreateTemp(modelsRoot, ".download-*.tar.bz2")
	if err != nil {
		return "", err
	}
	defer tmp.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelArchiveURL, nil)
	if err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("download model: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("download model: %s", resp.Status)
	}

	total := resp.ContentLength
	if total <= 0 {
		total = modelArchiveSize
	}
	hasher := sha256.New()
	buf := make([]byte, 1<<20)
	var done int64
	last := time.Now()
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := tmp.Write(buf[:n]); err != nil {
				os.Remove(tmp.Name())
				return "", err
			}
			hasher.Write(buf[:n])
			done += int64(n)
			if progress != nil && time.Since(last) > 200*time.Millisecond {
				progress(done, total)
				last = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			os.Remove(tmp.Name())
			return "", fmt.Errorf("download model: %w", readErr)
		}
	}
	if progress != nil {
		progress(done, total)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	if sum != modelArchiveSHA {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("model checksum mismatch: got %s, want %s", sum, modelArchiveSHA)
	}
	return tmp.Name(), nil
}

func extractTarBz2(archive, dest string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()

	tr := tar.NewReader(bzip2.NewReader(f))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(hdr.Name)
		if strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			return fmt.Errorf("refusing unsafe archive path %q", hdr.Name)
		}
		target := filepath.Join(dest, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		}
	}
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

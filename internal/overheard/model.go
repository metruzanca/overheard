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
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	modelThreads     = 6
	defaultModelID   = "parakeet-en-0.6b"
	modelArchiveBase = "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/"
)

// modelFamily selects the sherpa-onnx argument style.
type modelFamily int

const (
	familyTransducer modelFamily = iota
	familyWhisper
	familySenseVoice
)

// languageOption is one entry in the language picker. Empty Code means auto.
type languageOption struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// modelSpec describes one downloadable sherpa-onnx model.
type modelSpec struct {
	ID             string
	Name           string
	Languages      string
	Description    string
	Accuracy       int
	Speed          int
	LanguageCount  int
	Recommendation string
	Size           int64
	URL            string
	SHA256         string
	Archive        string // top level directory inside the archive

	Family modelFamily

	// Relative paths inside the model directory. Only the fields used by the
	// family are set.
	Encoder string
	Decoder string
	Joiner  string
	Model   string
	Tokens  string

	ModelType   string // --model-type value, if any
	LanguageArg string // flag that takes the language, if any
	Langs       []languageOption

	// DirName is the directory under models root. The default model keeps its
	// historical name so existing installs are not downloaded again.
	DirName string
}

var whisperLanguages = []languageOption{
	{"", "Auto"},
	{"en", "English"},
	{"zh", "Chinese"},
	{"de", "German"},
	{"fr", "French"},
	{"es", "Spanish"},
	{"it", "Italian"},
	{"pt", "Portuguese"},
	{"nl", "Dutch"},
	{"ru", "Russian"},
	{"uk", "Ukrainian"},
	{"pl", "Polish"},
	{"tr", "Turkish"},
	{"ar", "Arabic"},
	{"he", "Hebrew"},
	{"hi", "Hindi"},
	{"ja", "Japanese"},
	{"ko", "Korean"},
	{"vi", "Vietnamese"},
	{"th", "Thai"},
	{"id", "Indonesian"},
	{"sv", "Swedish"},
	{"da", "Danish"},
	{"no", "Norwegian"},
	{"fi", "Finnish"},
	{"cs", "Czech"},
	{"el", "Greek"},
	{"hu", "Hungarian"},
	{"ro", "Romanian"},
}

var senseVoiceLanguages = []languageOption{
	{"auto", "Auto"},
	{"zh", "Chinese"},
	{"en", "English"},
	{"ja", "Japanese"},
	{"ko", "Korean"},
	{"yue", "Cantonese"},
}

// modelCatalog is the curated list. URLs and hashes are pinned so a download
// cannot be swapped underneath the app.
var modelCatalog = []modelSpec{
	{
		ID:             "parakeet-en-0.6b",
		Name:           "Parakeet Unified EN 0.6B",
		Languages:      "English only",
		Description:    "Fast, accurate English transcription",
		Accuracy:       4,
		Speed:          5,
		LanguageCount:  1,
		Recommendation: "English",
		Size:           501350460,
		URL:            modelArchiveBase + "sherpa-onnx-nemo-parakeet-unified-en-0.6b-int8-non-streaming.tar.bz2",
		SHA256:         "99f63605b3a85a54c250c0869670a687b7d6598a47bf2421515e1f839a76e150",
		Archive:        "sherpa-onnx-nemo-parakeet-unified-en-0.6b-int8-non-streaming",
		Family:         familyTransducer,
		Encoder:        "encoder.int8.onnx",
		Decoder:        "decoder.int8.onnx",
		Joiner:         "joiner.int8.onnx",
		Tokens:         "tokens.txt",
		ModelType:      "nemo_transducer",
		DirName:        "parakeet-unified-en-0.6b-int8",
	},
	{
		ID:            "whisper-base",
		Name:          "Whisper Base",
		Languages:     "99 languages",
		Description:   "Compact multilingual model, good for quick notes",
		Accuracy:      3,
		Speed:         4,
		LanguageCount: 99,
		Size:          207557382,
		URL:           modelArchiveBase + "sherpa-onnx-whisper-base.tar.bz2",
		SHA256:        "911b2083efd7c0dca2ac3b358b75222660dc09fb716d64fbfc417ba6c99ff3de",
		Archive:       "sherpa-onnx-whisper-base",
		Family:        familyWhisper,
		Encoder:       "base-encoder.int8.onnx",
		Decoder:       "base-decoder.int8.onnx",
		Tokens:        "base-tokens.txt",
		ModelType:     "whisper",
		LanguageArg:   "whisper-language",
		Langs:         whisperLanguages,
	},
	{
		ID:             "whisper-small",
		Name:           "Whisper Small",
		Languages:      "99 languages",
		Description:    "Multilingual with broad language support",
		Accuracy:       4,
		Speed:          2,
		LanguageCount:  99,
		Recommendation: "multilingual",
		Size:           639387718,
		URL:            modelArchiveBase + "sherpa-onnx-whisper-small.tar.bz2",
		SHA256:         "486a46afbb7ba798507190ffe02fea2dd726049af212e774537efac6afb210a6",
		Archive:        "sherpa-onnx-whisper-small",
		Family:         familyWhisper,
		Encoder:        "small-encoder.int8.onnx",
		Decoder:        "small-decoder.int8.onnx",
		Tokens:         "small-tokens.txt",
		ModelType:      "whisper",
		LanguageArg:    "whisper-language",
		Langs:          whisperLanguages,
	},
	{
		ID:            "sensevoice-small",
		Name:          "SenseVoice Small",
		Languages:     "5 languages",
		Description:   "Fast Chinese, English, Japanese, Korean and Cantonese",
		Accuracy:      4,
		Speed:         5,
		LanguageCount: 5,
		Size:          165783878,
		URL:           modelArchiveBase + "sherpa-onnx-sense-voice-zh-en-ja-ko-yue-int8-2025-09-09.tar.bz2",
		SHA256:        "7305f7905bfcf77fa0b39388a313f3da35c68d971661a65475b56fb2162c8e63",
		Archive:       "sherpa-onnx-sense-voice-zh-en-ja-ko-yue-int8-2025-09-09",
		Family:        familySenseVoice,
		Model:         "model.int8.onnx",
		Tokens:        "tokens.txt",
		LanguageArg:   "sense-voice-language",
		Langs:         senseVoiceLanguages,
	},
}

// modelSet is a ready model plus the language to decode with.
type modelSet struct {
	Spec modelSpec
	Dir  string
	Lang string
}

func modelByID(id string) (modelSpec, bool) {
	for _, m := range modelCatalog {
		if m.ID == id {
			return m, true
		}
	}
	return modelSpec{}, false
}

func defaultModel() modelSpec {
	m, _ := modelByID(defaultModelID)
	return m
}

func (m modelSpec) dir(modelsRoot string) string {
	name := m.DirName
	if name == "" {
		name = m.ID
	}
	return filepath.Join(modelsRoot, name)
}

func (m modelSpec) files() []string {
	var files []string
	for _, f := range []string{m.Encoder, m.Decoder, m.Joiner, m.Model, m.Tokens} {
		if f != "" {
			files = append(files, f)
		}
	}
	return files
}

func (m modelSpec) ready(dir string) bool {
	for _, f := range m.files() {
		info, err := os.Stat(filepath.Join(dir, f))
		if err != nil || info.Size() == 0 {
			return false
		}
	}
	return true
}

// command builds the sherpa-onnx invocation for this family.
func (m modelSpec) command(dir, wav string, threads int, language string) []string {
	path := func(name string) string { return filepath.Join(dir, name) }
	arg := func(name string) string { return "--" + name + "=" }
	var args []string

	switch m.Family {
	case familyWhisper:
		args = append(args,
			arg("whisper-encoder")+path(m.Encoder),
			arg("whisper-decoder")+path(m.Decoder),
			arg("tokens")+path(m.Tokens),
			arg("model-type")+"whisper",
			arg("whisper-enable-token-timestamps")+"true",
		)
		if language != "" && language != "auto" {
			args = append(args, arg("whisper-language")+language)
		}
	case familySenseVoice:
		args = append(args,
			arg("sense-voice-model")+path(m.Model),
			arg("tokens")+path(m.Tokens),
		)
		if language == "" {
			language = "auto"
		}
		args = append(args, arg("sense-voice-language")+language)
	default:
		args = append(args,
			arg("encoder")+path(m.Encoder),
			arg("decoder")+path(m.Decoder),
			arg("joiner")+path(m.Joiner),
			arg("tokens")+path(m.Tokens),
		)
		if m.ModelType != "" {
			args = append(args, arg("model-type")+m.ModelType)
		}
	}

	args = append(args, "--num-threads="+fmt.Sprint(threads), wav)
	return args
}

func (m modelSet) command(ctx context.Context, wav string, threads int) *exec.Cmd {
	return exec.CommandContext(ctx, "sherpa-onnx-offline", m.Spec.command(m.Dir, wav, threads, m.Lang)...)
}

// ensureModel returns a usable model, downloading and extracting it when
// needed. progress reports downloaded bytes.
func ensureModel(ctx context.Context, modelsRoot string, spec modelSpec, language string, progress func(done, total int64), phase func(string)) (modelSet, error) {
	set := modelSet{Spec: spec, Dir: spec.dir(modelsRoot), Lang: language}
	if spec.ready(set.Dir) {
		return set, nil
	}
	if err := os.MkdirAll(modelsRoot, 0o755); err != nil {
		return set, fmt.Errorf("create model directory: %w", err)
	}

	archive, err := downloadModel(ctx, modelsRoot, spec, progress)
	if err != nil {
		return set, err
	}
	defer os.Remove(archive)

	if phase != nil {
		phase("Installing model")
	}

	extractDir, err := os.MkdirTemp(modelsRoot, ".extract-")
	if err != nil {
		return set, err
	}
	defer os.RemoveAll(extractDir)

	if err := extractTarBz2(archive, extractDir); err != nil {
		return set, fmt.Errorf("extract model: %w", err)
	}
	src := filepath.Join(extractDir, spec.Archive)
	if _, err := os.Stat(src); err != nil {
		// The archive may have been packed without its top level directory.
		src = extractDir
	}
	_ = os.RemoveAll(set.Dir)
	if err := os.Rename(src, set.Dir); err != nil {
		if err := copyDir(src, set.Dir); err != nil {
			return set, fmt.Errorf("install model: %w", err)
		}
	}
	if !spec.ready(set.Dir) {
		return set, fmt.Errorf("model extracted but required files are missing in %s", set.Dir)
	}
	return set, nil
}

func downloadModel(ctx context.Context, modelsRoot string, spec modelSpec, progress func(done, total int64)) (string, error) {
	tmp, err := os.CreateTemp(modelsRoot, ".download-*.tar.bz2")
	if err != nil {
		return "", err
	}
	defer tmp.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.URL, nil)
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
		total = spec.Size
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
	if sum != spec.SHA256 {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("model checksum mismatch: got %s, want %s", sum, spec.SHA256)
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

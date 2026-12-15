package overheard

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	asrSampleRate        = 16000
	asrBytesPerSample    = 2
	chunkSearchMs        = 10_000
	chunkQuietFrameMs    = 20
	chunkQuietFrameBytes = asrSampleRate * chunkQuietFrameMs / 1000 * asrBytesPerSample
)

// audioChunk is one time-bounded piece of a 16 kHz mono WAV. StartMs and EndMs
// are offsets on the original track timeline.
type audioChunk struct {
	StartMs int64
	EndMs   int64
	Wav     string
}

type wavLayout struct {
	dataOffset int64
	dataSize   int64
}

// readWAVLayout finds the data chunk of a 16 kHz mono s16 WAV and validates
// the format. It reads only the header.
func readWAVLayout(f *os.File) (wavLayout, error) {
	var root [12]byte
	if _, err := f.Read(root[:]); err != nil {
		return wavLayout{}, fmt.Errorf("read wav header: %w", err)
	}
	if string(root[0:4]) != "RIFF" || string(root[8:12]) != "WAVE" {
		return wavLayout{}, fmt.Errorf("not a RIFF/WAVE file")
	}
	var (
		haveFmt  bool
		offset   int64 = 12
		rate     uint32
		channels uint16
		bits     uint16
	)
	for {
		var hdr [8]byte
		if _, err := f.ReadAt(hdr[:], offset); err != nil {
			return wavLayout{}, fmt.Errorf("read wav chunk header: %w", err)
		}
		id := string(hdr[0:4])
		size := int64(binary.LittleEndian.Uint32(hdr[4:8]))
		body := offset + 8
		switch id {
		case "fmt ":
			buf := make([]byte, 16)
			if _, err := f.ReadAt(buf, body); err != nil {
				return wavLayout{}, fmt.Errorf("read fmt chunk: %w", err)
			}
			format := binary.LittleEndian.Uint16(buf[0:2])
			channels = binary.LittleEndian.Uint16(buf[2:4])
			rate = binary.LittleEndian.Uint32(buf[4:8])
			bits = binary.LittleEndian.Uint16(buf[14:16])
			if format != 1 || channels != 1 || rate != asrSampleRate || bits != 16 {
				return wavLayout{}, fmt.Errorf("unexpected wav format: format %d, %d channels, %d Hz, %d bit", format, channels, rate, bits)
			}
			haveFmt = true
		case "data":
			if !haveFmt {
				return wavLayout{}, fmt.Errorf("wav data before fmt chunk")
			}
			return wavLayout{dataOffset: body, dataSize: size}, nil
		}
		offset = body + size + size%2
	}
}

// quietSplit picks a sample index near the target, inside the last search
// window, where the signal energy is lowest. It prefers the latest quiet frame
// so silence-heavy recordings still use full-length chunks.
func quietSplit(f *os.File, dataOffset int64, startSample, targetSample int64) (int64, error) {
	searchSamples := int64(chunkSearchMs * asrSampleRate / 1000)
	if span := targetSample - startSample; searchSamples > span/2 {
		searchSamples = span / 2
	}
	windowStart := targetSample - searchSamples
	if windowStart < startSample+chunkQuietFrameBytes/asrBytesPerSample {
		windowStart = startSample + chunkQuietFrameBytes/asrBytesPerSample
	}
	if windowStart >= targetSample {
		return targetSample, nil
	}
	windowBytes := (targetSample - windowStart) * asrBytesPerSample
	buf := make([]byte, windowBytes)
	if _, err := f.ReadAt(buf, dataOffset+windowStart*asrBytesPerSample); err != nil {
		return 0, fmt.Errorf("read wav samples: %w", err)
	}

	frameSamples := int64(chunkQuietFrameBytes / asrBytesPerSample)
	best := targetSample
	bestEnergy := int64(^uint64(0) >> 1)
	for off := int64(0); off+int64(chunkQuietFrameBytes) <= int64(len(buf)); off += chunkQuietFrameBytes {
		var energy int64
		for i := off; i < off+int64(chunkQuietFrameBytes); i += 2 {
			sample := int16(binary.LittleEndian.Uint16(buf[i : i+2]))
			if sample < 0 {
				energy -= int64(sample)
			} else {
				energy += int64(sample)
			}
		}
		if energy <= bestEnergy {
			bestEnergy = energy
			best = windowStart + off/asrBytesPerSample + frameSamples/2
		}
	}
	if best <= startSample || best > targetSample {
		best = targetSample
	}
	return best, nil
}

func writeChunkWAV(dst io.Writer, dataSize int64) error {
	var hdr [44]byte
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(36+dataSize))
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	binary.LittleEndian.PutUint16(hdr[20:22], 1)
	binary.LittleEndian.PutUint16(hdr[22:24], 1)
	binary.LittleEndian.PutUint32(hdr[24:28], asrSampleRate)
	binary.LittleEndian.PutUint32(hdr[28:32], asrSampleRate*asrBytesPerSample)
	binary.LittleEndian.PutUint16(hdr[32:34], asrBytesPerSample)
	binary.LittleEndian.PutUint16(hdr[34:36], asrBytesPerSample*8)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], uint32(dataSize))
	_, err := dst.Write(hdr[:])
	return err
}

// splitWAVChunks cuts a 16 kHz mono WAV into chunks no longer than targetMs,
// preferring quiet points for each cut so words and speaker turns are not
// split. It returns the chunks in timeline order.
func splitWAVChunks(wav, outDir string, targetMs int64) ([]audioChunk, error) {
	if targetMs <= 0 {
		return nil, fmt.Errorf("invalid chunk duration %d ms", targetMs)
	}
	f, err := os.Open(wav)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	layout, err := readWAVLayout(f)
	if err != nil {
		return nil, err
	}
	totalSamples := layout.dataSize / asrBytesPerSample
	if totalSamples <= 0 {
		return nil, fmt.Errorf("wav has no audio")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}

	targetSamples := targetMs * asrSampleRate / 1000
	if targetSamples < chunkQuietFrameBytes/asrBytesPerSample {
		targetSamples = chunkQuietFrameBytes / asrBytesPerSample
	}
	prefix := strings.TrimSuffix(filepath.Base(wav), filepath.Ext(wav))
	var chunks []audioChunk
	var start int64
	for start < totalSamples {
		end := totalSamples
		if totalSamples-start > targetSamples {
			end, err = quietSplit(f, layout.dataOffset, start, start+targetSamples)
			if err != nil {
				return nil, err
			}
			// Do not leave a tiny tail chunk after the last cut.
			minTail := int64(asrSampleRate)
			if minTail > targetSamples/4 {
				minTail = targetSamples / 4
			}
			if totalSamples-end < minTail {
				end = totalSamples
			}
		}
		if end <= start {
			return nil, fmt.Errorf("chunk planner made no progress")
		}
		path := filepath.Join(outDir, fmt.Sprintf("%s-%03d.wav", prefix, len(chunks)))
		dst, err := os.Create(path)
		if err != nil {
			return nil, err
		}
		dataSize := (end - start) * asrBytesPerSample
		if err := writeChunkWAV(dst, dataSize); err != nil {
			dst.Close()
			return nil, err
		}
		if _, err := io.Copy(dst, io.NewSectionReader(f, layout.dataOffset+start*asrBytesPerSample, dataSize)); err != nil {
			dst.Close()
			return nil, err
		}
		if err := dst.Close(); err != nil {
			return nil, err
		}
		chunks = append(chunks, audioChunk{
			StartMs: start * 1000 / asrSampleRate,
			EndMs:   end * 1000 / asrSampleRate,
			Wav:     path,
		})
		start = end
	}
	return chunks, nil
}

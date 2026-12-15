package overheard

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func writeTestWAV(t *testing.T, path string, samples []int16) {
	t.Helper()
	var buf bytes.Buffer
	if err := writeChunkWAV(&buf, int64(len(samples)*asrBytesPerSample)); err != nil {
		t.Fatal(err)
	}
	for _, s := range samples {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], uint16(s))
		buf.Write(b[:])
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readChunkSamples(t *testing.T, path string) []int16 {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	layout, err := readWAVLayout(f)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, layout.dataSize)
	if _, err := f.ReadAt(data, layout.dataOffset); err != nil {
		t.Fatal(err)
	}
	out := make([]int16, len(data)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(data[i*2 : i*2+2]))
	}
	return out
}

func TestSplitWAVChunksCutsAtQuietPoint(t *testing.T) {
	dir := t.TempDir()
	// 4 seconds at 16 kHz. Loud everywhere except a quiet window from 1.80 s
	// to 2.00 s, just before the 2 second target.
	samples := make([]int16, 4*asrSampleRate)
	for i := range samples {
		samples[i] = 8000
		if i >= asrSampleRate*18/10 && i < asrSampleRate*2 {
			samples[i] = 0
		}
	}
	wav := filepath.Join(dir, "track.wav")
	writeTestWAV(t, wav, samples)

	chunks, err := splitWAVChunks(wav, filepath.Join(dir, "chunks"), 2000)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 {
		t.Fatalf("got %d chunks: %+v", len(chunks), chunks)
	}
	if chunks[0].StartMs != 0 || chunks[0].EndMs < 1800 || chunks[0].EndMs > 2000 {
		t.Errorf("first chunk bounds = %+v, want cut in 1800-2000 ms", chunks[0])
	}
	if chunks[1].StartMs != chunks[0].EndMs || chunks[1].EndMs != 4000 {
		t.Errorf("second chunk bounds = %+v", chunks[1])
	}
	var joined []int16
	for _, ch := range chunks {
		joined = append(joined, readChunkSamples(t, ch.Wav)...)
	}
	if len(joined) != len(samples) {
		t.Fatalf("joined %d samples, want %d", len(joined), len(samples))
	}
	for i := range samples {
		if joined[i] != samples[i] {
			t.Fatalf("sample %d changed: got %d, want %d", i, joined[i], samples[i])
		}
	}
}

func TestSplitWAVChunksAvoidsTinyTail(t *testing.T) {
	dir := t.TempDir()
	samples := make([]int16, 4*asrSampleRate+asrSampleRate/100)
	wav := filepath.Join(dir, "track.wav")
	writeTestWAV(t, wav, samples)
	chunks, err := splitWAVChunks(wav, filepath.Join(dir, "chunks"), 2000)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range chunks {
		if ch.EndMs-ch.StartMs < 500 {
			t.Errorf("tiny tail chunk: %+v", ch)
		}
	}
	if chunks[len(chunks)-1].EndMs != int64(len(samples)*1000/asrSampleRate) {
		t.Errorf("last chunk ends at %d", chunks[len(chunks)-1].EndMs)
	}
}

func TestTranscribeTrackChunksOffsetsTimestamps(t *testing.T) {
	stubSherpa(t, "#!/bin/sh\nprintf '{\"text\":\"hi\",\"tokens\":[\" hi\"],\"timestamps\":[1.0]}\\n'\n")
	dir := t.TempDir()
	samples := make([]int16, 4*asrSampleRate)
	wav := filepath.Join(dir, "track.wav")
	writeTestWAV(t, wav, samples)

	segs, err := transcribeTrackChunks(context.Background(), modelSet{}, wav, 1, nil, 0, 2000, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 2 {
		t.Fatalf("got %d segments: %+v", len(segs), segs)
	}
	if segs[0].StartMs < 1000 || segs[0].StartMs >= 2000 {
		t.Errorf("first chunk segment start = %d", segs[0].StartMs)
	}
	if segs[1].StartMs < 2500 {
		t.Errorf("second chunk segment start = %d, want an offset past the first chunk", segs[1].StartMs)
	}
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// audioDevice is a PipeWire node we can record from. For the system track
// this is the monitor node of the default sink, not the sink itself.
type audioDevice struct {
	ID   int
	Name string
}

func (d audioDevice) String() string {
	if d.Name == "" {
		return "unknown device"
	}
	return d.Name
}

var defaultKeyPattern = regexp.MustCompile(`key:'(default\.audio\.(?:source|sink))' value:'\{"name":"([^"]+)"\}'`)

// resolveDefaults asks PipeWire which source and sink are the current
// defaults. It returns the mic as the default source and the system device as
// the monitor of the default sink.
func resolveDefaults(ctx context.Context) (mic, sink audioDevice, err error) {
	out, err := exec.CommandContext(ctx, "pw-metadata", "-n", "default").Output()
	if err != nil {
		return audioDevice{}, audioDevice{}, fmt.Errorf("read pipewire defaults: %w", err)
	}

	micName, sinkName := parseDefaults(string(out))
	if micName == "" || sinkName == "" {
		return audioDevice{}, audioDevice{}, fmt.Errorf("pipewire did not report a default microphone and sink")
	}

	nodes, err := pipewireNodes(ctx)
	if err != nil {
		return audioDevice{}, audioDevice{}, err
	}

	mic, ok := findNode(nodes, micName, "Audio/Source")
	if !ok {
		return audioDevice{}, audioDevice{}, fmt.Errorf("default microphone %q is not available", micName)
	}
	// PipeWire exposes the monitor of a sink as an Audio/Source node that
	// carries the sink's name.
	sink, ok = findNode(nodes, sinkName, "Audio/Source")
	if !ok {
		sink, ok = findNode(nodes, sinkName, "Audio/Sink")
	}
	if !ok {
		return audioDevice{}, audioDevice{}, fmt.Errorf("default audio output %q is not available", sinkName)
	}
	return mic, sink, nil
}

// parseDefaults reads the two default metadata keys out of pw-metadata's
// update lines.
func parseDefaults(out string) (mic, sink string) {
	for _, m := range defaultKeyPattern.FindAllStringSubmatch(out, -1) {
		switch m[1] {
		case "default.audio.source":
			mic = m[2]
		case "default.audio.sink":
			sink = m[2]
		}
	}
	return mic, sink
}

type pwNode struct {
	ID   int `json:"id"`
	Info struct {
		Props map[string]any `json:"props"`
	} `json:"info"`
}

func (n pwNode) prop(key string) string {
	v, _ := n.Info.Props[key].(string)
	return v
}

func pipewireNodes(ctx context.Context) ([]pwNode, error) {
	out, err := exec.CommandContext(ctx, "pw-dump").Output()
	if err != nil {
		return nil, fmt.Errorf("dump pipewire nodes: %w", err)
	}
	var nodes []pwNode
	if err := json.Unmarshal(out, &nodes); err != nil {
		return nil, fmt.Errorf("parse pipewire nodes: %w", err)
	}
	return nodes, nil
}

func findNode(nodes []pwNode, name, class string) (audioDevice, bool) {
	for _, n := range nodes {
		if n.prop("node.name") == name && n.prop("media.class") == class {
			return audioDevice{ID: n.ID, Name: name}, true
		}
	}
	return audioDevice{}, false
}

// deviceMuted reports whether PipeWire has the device muted. It is advisory:
// a muted device still records silence, so the UI warns instead of refusing.
func deviceMuted(ctx context.Context, dev audioDevice) bool {
	out, err := exec.CommandContext(ctx, "wpctl", "get-volume", strconv.Itoa(dev.ID)).Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "[MUTED]")
}

// part is one contiguous recording from one device. A track is assembled from
// its parts when the session is finalized.
type part struct {
	Index      int
	Origin     string
	Device     audioDevice
	StartMs    int64
	File       string
	Bytes      int64
	DurationMs int64

	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func (p *part) durationMs() int64 {
	return p.Bytes * 1000 / (sampleRate * channels * bytesPerSample)
}

const (
	sampleRate       = 48000
	channels         = 2
	bytesPerSample   = 2
	defaultPollEvery = time.Second
)

// recorder captures the mic and the system monitor into raw PCM parts and
// rotates parts when PipeWire's defaults change.
type recorder struct {
	session *session
	started time.Time

	mu      sync.Mutex
	current map[string]*part
	parts   []*part

	stopped  chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup

	// onDevices is called from the poll goroutine when the resolved defaults
	// change. The UI marshals this onto the GTK loop.
	onDevices func(origin string, dev audioDevice)
	// onFault is called if a recorder process dies unexpectedly.
	onFault func(origin string, err error)
}

func newRecorder(s *session) *recorder {
	return &recorder{
		session: s,
		started: time.Now(),
		current: make(map[string]*part),
		stopped: make(chan struct{}),
	}
}

func (r *recorder) start(ctx context.Context) error {
	mic, sink, err := resolveDefaults(ctx)
	if err != nil {
		return err
	}
	if err := r.startPart("mic", mic); err != nil {
		return err
	}
	if err := r.startPart("system", sink); err != nil {
		r.stopAll()
		return err
	}
	r.wg.Add(1)
	go r.pollDefaults(ctx)
	return nil
}

func (r *recorder) startPart(origin string, dev audioDevice) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := len(r.parts)
	file := filepath.Join(r.session.Dir, "parts", fmt.Sprintf("%03d-%s.pcm", n, origin))
	p := &part{
		Index:   n,
		Origin:  origin,
		Device:  dev,
		StartMs: time.Since(r.started).Milliseconds(),
		File:    file,
		done:    make(chan struct{}),
	}

	f, err := os.Create(file)
	if err != nil {
		return fmt.Errorf("create part file: %w", err)
	}
	cmd := exec.Command("pw-record",
		"--target", strconv.Itoa(dev.ID),
		"--rate", strconv.Itoa(sampleRate),
		"--channels", strconv.Itoa(channels),
		"--format", "s16",
		"--raw",
		file,
	)
	cmd.Stderr = &partLog{origin: origin}
	if err := cmd.Start(); err != nil {
		f.Close()
		return fmt.Errorf("start recorder for %s: %w", origin, err)
	}
	p.cmd = cmd
	r.parts = append(r.parts, p)
	r.current[origin] = p

	go func() {
		waitErr := cmd.Wait()
		f.Close()
		if info, statErr := os.Stat(file); statErr == nil {
			p.Bytes = info.Size()
		}
		p.DurationMs = p.durationMs()
		if waitErr != nil {
			p.err = waitErr
		}
		close(p.done)
		if waitErr != nil && r.isRunning() {
			if r.onFault != nil {
				r.onFault(origin, fmt.Errorf("recorder for %s stopped: %w", origin, waitErr))
			}
		}
	}()
	return nil
}

func (r *recorder) elapsedMs() int64 {
	return time.Since(r.started).Milliseconds()
}

func (r *recorder) isRunning() bool {
	select {
	case <-r.stopped:
		return false
	default:
		return true
	}
}

func (r *recorder) pollDefaults(ctx context.Context) {
	defer r.wg.Done()
	ticker := time.NewTicker(defaultPollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-r.stopped:
			return
		case <-ticker.C:
		}
		mic, sink, err := resolveDefaults(ctx)
		if err != nil {
			// A transient failure must not kill a recording.
			logf("capture: could not resolve defaults: %v", err)
			continue
		}
		r.maybeRotate(ctx, "mic", mic)
		r.maybeRotate(ctx, "system", sink)
	}
}

func (r *recorder) maybeRotate(ctx context.Context, origin string, dev audioDevice) {
	r.mu.Lock()
	cur := r.current[origin]
	changed := cur != nil && cur.Device.Name != dev.Name
	r.mu.Unlock()
	if !changed {
		return
	}
	logf("capture: %s default changed from %q to %q", origin, cur.Device.Name, dev.Name)
	// Stop the old part before opening the new one. The short gap is filled
	// with silence when the track timeline is assembled.
	if cur != nil {
		r.stopPart(cur)
	}
	if !r.isRunning() {
		return
	}
	if err := r.startPart(origin, dev); err != nil {
		if r.onFault != nil {
			r.onFault(origin, err)
		}
		return
	}
	if r.onDevices != nil {
		r.onDevices(origin, dev)
	}
}

func (r *recorder) stopPart(p *part) {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

func (r *recorder) stopAll() {
	r.mu.Lock()
	parts := make([]*part, 0, len(r.current))
	for _, p := range r.current {
		parts = append(parts, p)
	}
	r.mu.Unlock()
	for _, p := range parts {
		r.stopPart(p)
	}
}

func (r *recorder) stop(ctx context.Context) []*part {
	r.stopOnce.Do(func() {
		close(r.stopped)
	})
	// Let the poll loop finish its current iteration before the final stop so
	// it cannot start a part behind our back.
	r.wg.Wait()
	r.stopAll()

	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*part, len(r.parts))
	copy(out, r.parts)
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartMs < out[j].StartMs })
	return out
}

type partLog struct{ origin string }

func (l *partLog) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	if msg != "" {
		logf("capture[%s]: %s", l.origin, msg)
	}
	return len(p), nil
}

package overheard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// audioDevice is a PulseAudio-visible device. For the system track this is
// the monitor of the default sink, which PipeWire only exposes through the
// Pulse compatibility layer. Recording a sink directly with pw-record links
// to the microphone instead, so capture goes through parec.
type audioDevice struct {
	Name string
	Sink bool
}

func (d audioDevice) String() string {
	if d.Name == "" {
		return "unknown device"
	}
	return d.Name
}

var defaultLinePattern = regexp.MustCompile(`(?m)^Default (Source|Sink):[ \t]*(.+?)[ \t]*$`)

// resolveDefaults asks the Pulse compatibility layer which source and sink
// are the current defaults, and turns the sink into its monitor source.
// It uses Pulse rather than PipeWire metadata because a Flatpak sandbox only
// exposes the Pulse socket, and pactl works over both.
func resolveDefaults(ctx context.Context) (mic, sink audioDevice, err error) {
	out, err := exec.CommandContext(ctx, "pactl", "info").Output()
	if err != nil {
		return audioDevice{}, audioDevice{}, fmt.Errorf("read pulseaudio defaults: %w", err)
	}

	micName, sinkName := parseDefaults(string(out))
	if micName == "" || sinkName == "" {
		return audioDevice{}, audioDevice{}, fmt.Errorf("pulseaudio did not report a default microphone and sink")
	}
	return audioDevice{Name: micName}, audioDevice{Name: sinkName + ".monitor", Sink: true}, nil
}

// parseDefaults reads the Default Source and Default Sink lines from
// `pactl info`.
func parseDefaults(out string) (mic, sink string) {
	for _, m := range defaultLinePattern.FindAllStringSubmatch(out, -1) {
		switch m[1] {
		case "Source":
			mic = m[2]
		case "Sink":
			sink = m[2]
		}
	}
	return mic, sink
}

// deviceMuted reports whether PulseAudio has the device muted. It is
// advisory: a muted device still records silence, so the UI warns instead of
// refusing to start.
func deviceMuted(ctx context.Context, dev audioDevice) bool {
	name := strings.TrimSuffix(dev.Name, ".monitor")
	arg := "get-source-mute"
	if dev.Sink {
		arg = "get-sink-mute"
	}
	out, err := exec.CommandContext(ctx, "pactl", arg, name).Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "Mute: yes")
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

	cmd      *exec.Cmd
	enc      *exec.Cmd
	stopping atomic.Bool
	log      *partLog
	done     chan struct{}
	err      error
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

// stopTimeout is how long a recorder gets to exit after SIGTERM before its
// process group is killed. It is a variable so tests can shorten it.
var stopTimeout = 3 * time.Second

// recorder captures the mic and the system monitor into raw PCM parts and
// rotates parts when PulseAudio's defaults change.
type recorder struct {
	session *session
	started time.Time
	// ctx bounds the lifetime of the recorder processes. Cancelling it stops
	// capture even when stop() is never reached.
	ctx context.Context

	// newPartCmd builds the capture process for a device. It is a field so
	// tests can substitute a short-lived process for parec.
	newPartCmd func(ctx context.Context, dev audioDevice) *exec.Cmd
	// newEncoderCmd builds the streaming encoder that turns parec's raw PCM
	// into an Ogg Opus part. It is a field for tests.
	newEncoderCmd func(ctx context.Context, out string) *exec.Cmd
	// resolve returns the devices to capture. The App points it at the saved
	// device settings so a change rotates a part on the next poll.
	resolve func(ctx context.Context) (mic, system audioDevice, err error)

	mu      sync.Mutex
	current map[string]*part
	parts   []*part
	lock    *os.File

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
		session:       s,
		started:       time.Now(),
		current:       make(map[string]*part),
		stopped:       make(chan struct{}),
		newPartCmd:    parecCommand,
		newEncoderCmd: ffmpegPartCommand,
		resolve:       resolveDefaults,
	}
}

func (r *recorder) start(ctx context.Context) error {
	r.ctx = ctx
	if out, err := exec.CommandContext(ctx, "pactl", "info").CombinedOutput(); err != nil {
		return fmt.Errorf("PulseAudio is not reachable: %w: %s", err, strings.TrimSpace(string(out)))
	}
	mic, sink, err := r.resolve(ctx)
	if err != nil {
		return err
	}
	// Claim the session before any audio is written so another process can
	// tell a live recording from an abandoned one.
	lock, err := lockRecording(r.session.Dir)
	if err != nil {
		return fmt.Errorf("lock session: %w", err)
	}
	r.lock = lock
	if err := r.startPart("mic", mic); err != nil {
		r.releaseLock()
		return err
	}
	if err := r.startPart("system", sink); err != nil {
		r.stopAll()
		r.releaseLock()
		return err
	}
	r.wg.Add(1)
	go r.pollDefaults(ctx)
	return nil
}

func (r *recorder) releaseLock() {
	if r.lock == nil {
		return
	}
	unlockRecording(r.lock, r.session.Dir)
	r.lock = nil
}

// parecCommand builds the recorder process for one device. The process is
// placed in its own group and asks the kernel to kill it if Overheard dies, so
// a crash or a kill -9 can never leave a recorder appending to the part file.
func parecCommand(ctx context.Context, dev audioDevice) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "parec",
		"--device", dev.Name,
		"--format", "s16le",
		"--rate", fmt.Sprint(sampleRate),
		"--channels", fmt.Sprint(channels),
		"--latency-msec", "100",
		"--raw",
	)
	configureChild(cmd)
	cmd.Cancel = func() error { return signalChild(cmd, syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

// ffmpegPartCommand builds the encoder that receives parec's raw PCM on stdin
// and writes a streamable Ogg Opus part. Small pages and flushed packets keep
// the audio recoverable if the process dies mid-recording.
func ffmpegPartCommand(ctx context.Context, out string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "s16le", "-ar", fmt.Sprint(sampleRate), "-ac", fmt.Sprint(channels), "-i", "pipe:0",
		"-c:a", "libopus", "-b:a", "96k", "-application", "audio",
		"-page_duration", "1000000", "-flush_packets", "1",
		"-f", "ogg", out,
	)
	configureChild(cmd)
	cmd.Cancel = func() error { return signalChild(cmd, syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

func (r *recorder) startPart(origin string, dev audioDevice) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := len(r.parts)
	file := filepath.Join(r.session.Dir, "parts", fmt.Sprintf("%03d-%s.ogg", n, origin))
	startMs := time.Since(r.started).Milliseconds()
	p := &part{
		Index:   n,
		Origin:  origin,
		Device:  dev,
		StartMs: startMs,
		File:    file,
		log:     &partLog{origin: origin},
		done:    make(chan struct{}),
	}

	// parec speaks to the Pulse compatibility layer, where monitor sources
	// actually exist.
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	src := r.newPartCmd(ctx, dev)
	pipe, err := src.StdoutPipe()
	if err != nil {
		return fmt.Errorf("connect recorder for %s: %w", origin, err)
	}
	src.Stderr = p.log
	configureChild(src)
	if err := src.Start(); err != nil {
		return fmt.Errorf("start recorder for %s: %w", origin, err)
	}

	enc := r.newEncoderCmd(ctx, file)
	enc.Stdin = pipe
	enc.Stderr = p.log
	joinChildGroup(enc, src.Process.Pid)
	if err := enc.Start(); err != nil {
		_ = signalChild(src, syscall.SIGTERM)
		_ = src.Wait()
		return fmt.Errorf("start encoder for %s: %w", origin, err)
	}
	p.cmd = src
	p.enc = enc
	r.parts = append(r.parts, p)
	r.current[origin] = p

	if r.session != nil {
		r.session.upsertPart(partMeta{
			Index:   p.Index,
			Origin:  p.Origin,
			Device:  p.Device.Name,
			StartMs: p.StartMs,
			File:    filepath.Base(p.File),
		})
	}

	go func() {
		encErr := enc.Wait()
		if encErr != nil && !p.stopping.Load() {
			// If the encoder died, stop parec so it cannot keep writing into
			// a dead pipe or hold the part open.
			_ = signalChild(src, syscall.SIGTERM)
		}
		srcErr := src.Wait()
		if info, statErr := os.Stat(file); statErr == nil {
			p.Bytes = info.Size()
		}
		p.DurationMs = oggDurationMs(file)
		if p.DurationMs == 0 && strings.HasSuffix(file, ".pcm") {
			p.DurationMs = p.durationMs()
		}

		waitErr := encErr
		if waitErr == nil && srcErr != nil && !p.stopping.Load() {
			waitErr = srcErr
		}
		if waitErr != nil && !p.stopping.Load() {
			if tail := p.log.Last(); tail != "" {
				p.err = fmt.Errorf("%w: %s", waitErr, tail)
			} else {
				p.err = waitErr
			}
		}
		close(p.done)
		if p.err != nil && r.isRunning() {
			if r.onFault != nil {
				r.onFault(origin, fmt.Errorf("recorder for %s stopped: %w", origin, p.err))
			}
		}
		if r.session != nil {
			r.session.upsertPart(partMeta{
				Index:      p.Index,
				Origin:     p.Origin,
				Device:     p.Device.Name,
				StartMs:    p.StartMs,
				DurationMs: p.DurationMs,
				File:       filepath.Base(p.File),
			})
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
		mic, sink, err := r.resolve(ctx)
		if err != nil {
			// A transient failure must not kill a recording.
			logf("capture: could not resolve devices: %v", err)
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
	p.stopping.Store(true)
	// Stop parec first. Its pipe then reaches EOF and the encoder writes the
	// final Ogg page before exiting. If it hangs, kill the whole group.
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(stopTimeout):
		_ = signalChild(p.cmd, syscall.SIGKILL)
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
	r.releaseLock()

	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*part, len(r.parts))
	copy(out, r.parts)
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartMs < out[j].StartMs })
	return out
}

// partLog keeps the last line of a recorder's stderr so a startup failure can
// explain itself instead of only reporting an exit status.
type partLog struct {
	origin string
	mu     sync.Mutex
	last   string
}

func (l *partLog) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	if msg != "" {
		l.mu.Lock()
		l.last = msg
		l.mu.Unlock()
		logf("capture[%s]: %s", l.origin, msg)
	}
	return len(p), nil
}

func (l *partLog) Last() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

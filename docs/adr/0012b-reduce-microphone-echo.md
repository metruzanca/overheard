# 0012b. Reduce microphone echo with the system track as reference

Date: 2026-12-12
Status: Accepted

## Context

The microphone picks up what the system plays when speakers are loud or a
headset leaks. The archived mic track then contains the remote voice, the
playback mix doubles it, and recognition can emit the same words twice. The
app already records the system track, so the reference signal is available.

## Decision

- Run an adaptive echo canceller offline with FFmpeg's `anlms` filter. The
  system track is the reference; the microphone is the desired signal;
  `out_mode=o` returns the residual.
- Use order 8192 at 48 kHz for the playback mix and order 2048 at 16 kHz for
  recognition. The larger order covers headset and output latency.
- Apply it to the derived playback mix and to the 16 kHz copy used for
  recognition. The archived `mic.opus` stays raw.
- Default the feature on. A Settings switch, stored as
  `disable_echo_reduction`, turns it off for users with clean headphones.
- On failure, log a transcript warning and continue with the raw microphone.
  Echo reduction never fails a session.
- Keep the FFmpeg dependency the app already has, including inside the
  Flatpak runtime, so there is no new package or cgo.

## Consequences

- The playback mix no longer doubles the remote voice from mic bleed.
- Recognition sees a cleaner microphone, which reduces duplicate transcript
  segments.
- The adaptive filter needs a little CPU: about 0.15 times real time for the
  48 kHz mix and much less for the 16 kHz pass on this machine.
- A simple LMS filter can soften near-end speech during double-talk. The raw
  mic track remains available, and the switch can be turned off.
- Linear bleed is reduced; clipping from too much input gain cannot be
  repaired.
- The filter order is a constant. A future version may tune it per device or
  expose a strength control.

## Alternatives

- PipeWire `module-echo-cancel`: a real WebRTC AEC during capture, but it
  needs a virtual source, module loading, cleanup and handling of default
  device changes. Rejected for now in favour of an offline pass with no
  system side effects.
- Post-ASR duplicate removal: cheap and deterministic, but it hides the bleed
  instead of removing it from the mix. It can be added later as a safety net.
- Noise reduction filters such as `afftdn`: they remove hiss, not a known
  reference signal.

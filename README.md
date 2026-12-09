# Overheard

A local meeting recorder for GNOME. It captures the default microphone and the monitor of the default audio output as two separate tracks, archives them as Opus, and transcribes them locally with NVIDIA Parakeet Unified EN 0.6B through sherpa-onnx.

Nothing leaves the machine.

## Running

```sh
nix-shell --run 'go run .'
```

`shell.nix` provides GTK4, libadwaita, PipeWire tools, ffmpeg and sherpa-onnx. The speech model (about 500 MB) is downloaded into `~/.local/share/overheard/models` on first Start and verified with a pinned SHA-256.

Start and stop from the window button, the tray item, or `Ctrl+R`. Closing the window hides it while the tray icon keeps the app alive. While recording, the tray icon switches from a microphone to a record dot (a red pixmap is provided as a fallback for themes without the symbolic icon). The menu item becomes Stop Recording and the elapsed time is shown in the menu.

Quitting during a recording opens a confirmation with three choices: cancel, save the audio for later transcription, or discard the recording entirely.

In the Sessions page, select a session to read it and play it back. The same pane can open its folder, retry an unfinished transcription, or delete the session after a confirmation. A session that is still recording or being transcribed cannot be deleted.

## Layout

- `main.go` parses flags and nothing else.
- `internal/overheard` holds capture, sessions, recognition, transcript, UI and tray.

## Output

```
~/Music/overheard/sessions/20261209-104256/
  session.json      state, devices, part offsets
  mic.opus          your side, 48 kHz stereo
  system.opus       what the computer played
  mix.opus          derived mix for in-app playback
  transcript.json   segments with origin, start, end, text
  transcript.md     dialogue only, labeled Me and Them
```

Override the root with `-sessions-dir` or `OVERHEARD_SESSIONS_DIR`.

## Command line

```sh
go run . -record 30s            # record and transcribe without a UI
go run . -transcribe DIR        # re-run transcription for a session
go run . -sessions-dir DIR      # choose where sessions live
go run . -models-dir DIR        # choose where the model lives
```

## How it works

- Capture goes through the PulseAudio compatibility layer. The mic is `@DEFAULT_SOURCE@` and the system track is the default sink's `.monitor` source, both recorded with `parec`. PipeWire does not expose those monitor nodes to `pw-record`.
- Both defaults are polled once a second. A change rotates a part and keeps the session going.
- Parts are raw 48 kHz stereo PCM until Stop, then assembled with silence gaps into one timeline per track.
- ffmpeg writes the Opus archives, the playback mix, and a 16 kHz mono copy for recognition.
- sherpa-onnx decodes each track, tokens are grouped into segments at pauses and sentence boundaries, and both tracks are merged by timestamp.

## Known limits

- English only, because of the chosen model.
- Use headphones. With speakers, the mic records the system audio too and words appear twice.
- Recognition is CPU only for now. Expect a few minutes for a long meeting, not real time.
- The intermediate WAV has a 4 GB limit, roughly six hours per session.
- Requires the PulseAudio compatibility service (`pipewire-pulse`), which is standard on NixOS GNOME.
- The app expects its tools on `PATH`; run it from the project shell. A packaged wrapper is not done yet.

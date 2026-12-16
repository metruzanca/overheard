# Overheard

A local meeting recorder for GNOME and KDE Plasma. The window is plain GTK4/libadwaita, so it runs on most other Linux desktops too. It captures the default microphone and the monitor of the default audio output as two separate tracks, archives them as Opus, and transcribes them locally with NVIDIA Parakeet Unified EN 0.6B through sherpa-onnx. Speaker identification can label who spoke on each track.

Nothing leaves the machine unless you turn on summaries, which send the transcript text to the OpenAI-compatible endpoint you configure. Audio is never sent anywhere.

## Install

```sh
flatpak remote-add --if-not-exists --user flathub https://flathub.org/repo/flathub.flatpakrepo
flatpak remote-add --if-not-exists --user overheard https://metruzanca.github.io/overheard/io.github.metruzanca.Overheard.flatpakrepo
flatpak install --user overheard io.github.metruzanca.Overheard
```

Updates arrive through `flatpak update`, GNOME Software or KDE Discover. Speech models are chosen and downloaded in Settings and verified with pinned SHA-256 checksums. The default, Parakeet Unified EN 0.6B, is about 500 MB.

The Flatpak also installs the command line interface on your `PATH` as
`io.github.metruzanca.Overheard`. Link it to the shorter name if you like:

```sh
ln -sf "$(command -v io.github.metruzanca.Overheard)" ~/.local/bin/overheard
```

## Usage

Start and stop from the window button, the tray item, or `Ctrl+R`. Type an optional name on the Record page before starting, or use Rename session in the ellipsis menu while viewing a session; an empty name falls back to the date and time. Open on Startup in Settings starts the tray daemon at login. Closing the window exits the UI process; the tray icon keeps the daemon and any recording alive, and reopening it from the tray starts a fresh window. While recording, the tray icon switches from the speech bubble to the same bubble in red. The menu item becomes Stop Recording and the elapsed time is shown in the menu. Use the tray menu or `Ctrl+Q` to quit; Settings has the About dialog at the bottom.

Quitting from the tray while recording saves the audio for later transcription. Closing the window does not touch the recording; the daemon keeps it running.

The Settings page pins a microphone and a system output. Automatic follows the desktop defaults; a chosen device takes effect from the next part, even mid-recording. Monitor sources are hidden from the microphone list because they are system audio.

Reduce microphone echo is on by default. It subtracts the system track from the microphone with an adaptive filter before building the playback mix and before recognition, so a loud headset or speakers do not produce a doubled voice. It cannot undo clipping from a very high input gain. Turn it off if you use headphones and want the raw microphone untouched.

Transcription models live on the same page. Each card shows a description, an accuracy and speed guide, its languages, and the size on disk or to download. Parakeet is English only; Whisper Base and Whisper Small cover about 99 languages with automatic detection; SenseVoice covers Chinese, English, Japanese, Korean and Cantonese. Downloading a model does not switch to it; select a downloaded card to make it active. Multilingual models also expose a language picker, with automatic detection as the default.

Speaker identification is temporarily disabled while its clustering is improved. Existing transcripts keep their labels, but re-transcribing with the feature off, including in builds where it is globally disabled, replaces identified speakers with the plain Me and Them origin labels.

Meeting summaries are optional and off until you add an endpoint. Enter any OpenAI-compatible base URL, a chat model and an API key in Settings; a local server such as Ollama or llama.cpp works without a key. The transcript text is sent to that endpoint when you ask for a summary; audio never is. The key is stored as `secrets.json` in Overheard's config folder with owner-only permissions (inside the Flatpak sandbox that folder lives under `~/.var/app/io.github.metruzanca.Overheard`) and Settings keeps it prefilled in a password field so you can change it. The fields save as you type; clear the endpoint and model to turn summaries off.

A summary is driven by a template, which is just the prompt. Three ship built in: General meeting (overview, key points, decisions, action items at the end), Standup (each person's done, next and blockers) and Job interview (candidate overview, evidence, concerns, next steps). Pick one in the Summary menu on the Record page before or during a recording and Stop creates the summary automatically; leave it on No summary and the sessions page grows a Summarize button instead. The menu only appears when an endpoint, a model and an API key are set, so a keyless recording never tries to summarize on its own. For a local server with no key, use Summarize in Sessions. Re-transcribing a session leaves its summary in place and marks it out of date.

In the Sessions page, select a session to read it and play it back. The pane shows which model produced the transcript. Re-transcribe opens a model picker, defaults to the active model, and runs the recording through the chosen model; the new transcript replaces the current one, so you can compare models on real audio. The same pane can open its folder or delete the session after a confirmation. A session that is still recording or being transcribed cannot be deleted. When a transcript has speaker labels, click a name above the text to rename it for that session. Transcript and Summary switch between the two texts; Summarize opens the template picker and New summary replaces an existing one.

## Layout

- `main.go` calls the command line entry point.
- `internal/overheard` holds capture, sessions, recognition, transcript, UI, tray and CLI.

## Output

```
$XDG_MUSIC_DIR/overheard/sessions/20261209-104256/
  session.json      name, state, devices, part offsets
  mic.opus          your side, 48 kHz stereo
  system.opus       what the computer played
  mix.opus          derived mix for in-app playback
  transcript.json   segments with origin, speaker, start, end, text
  transcript.md     dialogue only, labeled by speaker
  summary.json      template, model, transcript hash, text or error
  summary.md        the summary text, when one was made
```

The music folder defaults to `~/Music` and follows the XDG user directory when
the desktop uses a localized name. Override the root with `--sessions-dir` or
`OVERHEARD_SESSIONS_DIR`.

## Command line

```sh
overheard list                   # sessions, newest first
overheard show <session>         # metadata and transcript
overheard path <session>         # session directory
overheard models                 # available speech models and install state
overheard record --duration 30s  # record without opening the window
overheard transcribe <session>   # run transcription again
overheard summarize <session>    # create a summary
overheard templates              # summary templates
overheard version

overheard list --json            # machine-readable output
overheard show <session> --json

overheard record --model sensevoice-small --language zh --duration 30s
overheard transcribe <session> --model whisper-base --language en
overheard record --diarize --duration 30s
overheard transcribe <session> --no-diarize
overheard record --template standup --duration 5m
overheard summarize <session> --template interview
```

Use the session ID or a session directory path. From the Flatpak, run the
exported name `io.github.metruzanca.Overheard`, or link it as shown above.

`summarize` uses the endpoint and key saved in Settings. Override them for one
run with `--summary-base-url` and `--summary-model`, or set
`OVERHEARD_SUMMARY_BASE_URL`, `OVERHEARD_SUMMARY_MODEL` and
`OVERHEARD_SUMMARY_API_KEY`. `record --template` applies a template to that
recording only; `record --no-summary` skips the saved one.

## How it works

- Capture goes through the PulseAudio compatibility layer. The mic is `@DEFAULT_SOURCE@` and the system track is the default sink's `.monitor` source, both recorded with `parec`. PipeWire does not expose those monitor nodes to `pw-record`.
- The tray daemon (`overheardd`) owns recording and the tray icon and links no GTK. The window (`overheard`) is a separate process that talks to it over D-Bus, so closing the window returns its memory while recording continues.
- Both defaults are polled once a second through `pactl`. A change rotates a part and keeps the session going.
- Parts stream from `parec` through ffmpeg into Ogg Opus files on disk while recording, and each part is recorded in `session.json` as soon as it starts. A crash leaves playable audio; the daemon assembles interrupted sessions into archived tracks at the next start without transcribing them.
- At Stop, ffmpeg assembles the parts with silence gaps directly into the Opus archives and playback mix. With echo reduction on, it also runs an adaptive filter on the microphone using the system track as the reference, both for the mix and for recognition.
- Recognition uses a 16 kHz mono copy split into bounded chunks at quiet points. Each chunk runs in its own sherpa-onnx process under a memory cap derived from RAM, the model size and the chunk duration, with a parent watchdog and rlimits enforcing the cap. Tokens are grouped into segments at pauses and sentence boundaries, chunk timestamps are offset onto the track timeline, and both tracks are merged by timestamp.
- Speaker identification is behind a global feature flag, currently off. When enabled, sherpa-onnx diarizes each track before decoding, segments break where the speaker changes, and labels default to Me or Them when a track has one voice. With the flag off, re-transcription drops old identified speakers and their renames.
- A summary is one `POST <base>/chat/completions` request with the template as the system message and the transcript as the user message. The daemon makes the request and writes `summary.json` and `summary.md` beside the transcript.

## Known limits

- The default model is English only. Choose a Whisper or SenseVoice model in Settings for other languages.
- Speaker identification is disabled for now because it tends to over-identify speakers. The feature flag is in `internal/overheard/diarization.go`.
- Echo reduction removes linear bleed, not clipping. If the microphone gain clips, lower it at the source; the recording cannot recover the lost peaks.
- Use headphones where possible. Echo reduction makes speaker use less painful, but it is not a substitute for a clean microphone.
- Recognition is CPU only for now. Expect a few minutes for a long meeting, not real time.
- Summaries depend on the transcript and the model you choose. Treat them as a draft; the transcript stays the source of truth. Transcripts longer than 150,000 characters are truncated, and the summary says where.
- A summary keeps the endpoint and model that made it, so changing the model later does not rewrite old summaries. Re-transcribe and summarize again for a fresh one.
- Recognition chunk length and memory cap scale with available RAM and model size. Set `OVERHEARD_ASR_MEMORY_MB` to override the cap for one run.
- Requires the PulseAudio compatibility service (`pipewire-pulse`).
- The tray icon needs a StatusNotifierItem host. KDE Plasma, Cinnamon, LXQt and Budgie provide one, GNOME needs the AppIndicator extension, and XFCE or MATE need a panel plugin. Without a host the app still records from the window, but closing the window quits the recorder, and the Record page says so. Plasma recolors the symbolic idle icon to match its panel; GNOME gets the white icon because its top bar stays dark.

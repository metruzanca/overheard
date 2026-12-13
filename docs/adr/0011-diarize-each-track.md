# 0011. Diarize each track for speaker identification

Date: 2026-12-12
Status: Accepted

## Context

Origin already separates the local microphone from system audio, but it cannot
tell two people apart on the same side. Meetings with several remote
participants produced one `Them` voice, and a shared microphone produced one
`Me` voice.

sherpa-onnx ships `sherpa-onnx-offline-speaker-diarization`, which combines a
pyannote segmentation model with a speaker embedding model and clustering. It
runs offline on the same 16 kHz mono WAV already built for recognition.

## Decision

- Diarize each track separately after Stop and before recognition, on the same
  16 kHz mono WAV.
- Pin and download two models as one opt-in pack: pyannote segmentation 3.0
  int8 (6.9 MB archive) and NeMo TitaNet small (40.2 MB). Both have pinned
  SHA-256 hashes and live under the models directory in `diarization/`.
- Use automatic clustering with threshold 0.8, minimum speech 0.3 s and
  minimum silence 0.5 s. No expected-speaker count in this version. The
  threshold was tuned on sherpa's four-speaker sample, where 0.5 over-split
  into eight clusters and 0.8 found the four real voices.
- Label clusters by origin and first appearance. A single cluster keeps the
  historical `Me` or `Them`; several become `Me 1`, `Me 2` or `Them 1`,
  `Them 2`. Segment IDs are stable within a session (`mic:0`, `system:1`).
- Break recognition segments when the speaker changes between tokens. For
  models without token timestamps, assign each sentence by greatest overlap
  with a diarization turn.
- Make the feature opt-in through a Settings switch. Enabling it starts a
  background download; transcription assures the pack is present and falls
  back to origin labels with a transcript warning if it is not.
- Store display names in `transcript.json` under `speakers` and allow renaming
  from the session view over a daemon RPC. Names carry into a re-transcription
  by speaker ID.
- Mark transcripts with `diarized` when a diarization run succeeded, and offer
  Add speaker labels in a session whose transcript predates the switch. The
  action re-transcribes with the current model and the enabled pack.
- Bump the transcript schema to 2 and require the diarization binary only when
  the feature is enabled.

## Consequences

- Multiple speakers on either side can be distinguished without sending audio
  anywhere.
- The pack adds about 45 MB and roughly 0.1 to 0.3 times real time per track on
  this CPU.
- Tracks are clustered independently, so one person on both microphone and
  system audio is two identities. Headphones remain the recommended setup.
- Cluster numbering can shift if a re-transcription finds a different number of
  speakers, in which case old names fall back to generated labels.
- The Flatpak must ship the extra sherpa binary; Nix already provides it.
- Diarization failure does not fail a session; the transcript keeps origin
  labels and records a warning.

## Alternatives

- Diarize the mixed playback file: simpler, but loses the origin information
  that already tells a person which side spoke.
- Use speaker embeddings only, without segmentation: poor on overlapping
  speech and on long tracks.
- Cloud diarization: rejected; no audio leaves the machine.
- A per-track expected-speaker control: useful, but adds a setting with
  ambiguous scope across two tracks. Auto clustering ships first.

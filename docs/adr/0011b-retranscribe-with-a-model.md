# 0011b. Re-transcribe a session with a chosen model

Date: 2026-12-12
Status: Accepted

## Context

With several models in the catalog ([0010](0010-selectable-speech-models.md)),
users want to compare them on a real recording. The old Transcribe button only
appeared for unfinished sessions and always used the active model. Changing the
global model just to try it on one session is awkward and easy to forget.

## Decision

- Show the action whenever the session has audio. It reads `Transcribe` for an
  unfinished session and `Re-transcribe` once a transcript exists.
- Open a dialog listing installed models, with their language picker when the
  model has one. The session's current model is preselected.
- Add a `Retranscribe(dir, modelID, language)` D-Bus method. The daemon runs the
  session with that model without changing the global selection.
- The transcript and the session manifest record the model that produced them.
  The Sessions pane shows it under the date.

## Consequences

- Users can try Parakeet, Whisper and SenseVoice on the same recording and see
  the results in place.
- The new transcript replaces the old one. There is no history, so comparing
  means noting or copying the previous text before re-running.
- Only installed models are offered. Downloading a new model still happens in
  Settings.
- Re-transcription is serialised with recording and other transcriptions by the
  existing busy flag.
- The session model label falls back to the transcript when the manifest has no
  model, which covers sessions recorded before the catalog existed.

## Alternatives

- Change the active model and press a generic Transcribe button: fewer clicks
  before, but easy to forget the global change and impossible to tell which
  model produced a transcript.
- Keep every transcript as a separate file: better for comparison, but needs a
  history UI and cleanup policy. A later change can add it.
- Per-track models: unnecessary; both tracks are the same language.

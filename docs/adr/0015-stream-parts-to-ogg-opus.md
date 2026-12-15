# 0015. Stream capture parts to Ogg Opus and recover interrupted sessions

Date: 2026-12-15
Status: Accepted

## Context

Capture wrote raw 48 kHz stereo PCM into `parts/*.pcm`, but the manifest only
recorded those parts at Stop and the raw files were deleted after archiving.
A crash left raw bytes with no metadata, and recovery refused them as having no
audio. Raw PCM also has no container, so a part could not be played without
assembling the whole timeline.

## Decision

- Pipe `parec` into ffmpeg and write each part as a streamable Ogg Opus file
  with flushed packets and one-second pages. Ogg stays playable when truncated
  and loses at most the last partial page in a crash.
- Run the capture pipeline in one process group with death signals on both
  children. Stopping signals `parec`, its pipe closes, and ffmpeg writes the
  final page before exiting.
- Persist each part in `session.json` as soon as it starts and update its
  duration when it stops. Recovery fills a missing duration from the Ogg
  granule position.
- At finalization, stream the parts through ffmpeg into the archived track,
  inserting silence gaps without a temporary WAV. The daemon salvages
  interrupted recordings into pending sessions at startup.
- Use a higher intermediate Opus bitrate (96 kbps) to limit generation loss
  before the final 64 kbps archive.

## Consequences

- Crash audio is already on disk, each part is playable, and the next daemon
  start turns interrupted sessions into normal pending sessions.
- Sessions from older builds with `.pcm` parts still recover because the
  manifest fallback checks the legacy filename.
- A crash can lose the last Ogg page, at most about a second of audio.
- The 4 GB intermediate WAV limit is gone because tracks are assembled as a
  stream.

## Alternatives

- Matroska: rejected because a truncated file is harder to recover reliably
  and needs cues for clean seeking.
- Ogg FLAC: rejected for now because parts are temporary and Opus keeps disk
  use low during long meetings. FLAC remains an option if intermediate
  generation loss becomes a concern.
- Keep raw PCM and write periodic manifests: rejected because the files still
  cannot be played or inspected without full assembly.

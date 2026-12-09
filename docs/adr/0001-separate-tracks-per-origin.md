# 0001. Record separate tracks per origin

Date: 2026-12-09
Status: Accepted

## Context

A meeting has two useful audio sources: the local microphone and whatever the computer plays. They could be mixed into one track for simplicity, or kept apart.

## Decision

Record them as two tracks, `mic` and `system`, and label transcript segments by origin ("Me" and "Them").

## Consequences

- Speaker attribution is free and stable, even when the microphone picks up room noise.
- Files and the transcript schema are per-track. Merging happens at the transcript layer, not the audio layer.
- A playback mix has to be derived (`mix.opus`), which is extra disk and an extra encode step.
- A mixed-only design would be simpler but would permanently lose the ability to tell the sides apart.

## Alternatives

- One mixed track: rejected because attribution cannot be recovered later and mic bleed duplicates speech.
- Diarization on a mixed track: rejected as heavier and less reliable than knowing the source.

# 0016. Chunk transcription and enforce a memory cap per decoder

Date: 2026-12-15
Status: Accepted

## Context

Each track was passed to one `sherpa-onnx-offline` process as a full 16 kHz
WAV. Memory grew with the session length: a long track reached 13 GB and
locked up the desktop. The same full-track input also exceeded the model's
attention shape and aborted with an ONNX broadcast error (`5607 by 10607`).
Nothing bounded the decoder's memory or threads.

## Decision

- Split each 16 kHz mono track into chunks using a target duration derived
  from the memory budget. Cut at the quietest 20 ms frame in the last ten
  seconds before the target, and merge a tiny tail into the previous chunk.
- Run one `sherpa-onnx-offline` process per chunk, offset segment timestamps by
  the chunk start, and shift the speaker labeler for the chunk. Remove each
  chunk WAV after decoding.
- Derive a hard limit from total RAM, model size on disk and CPU count:
  about a quarter of RAM, capped near `4 * model + 1 GiB`, with a floor of
  `2 * model + 256 MiB`. Chunk duration is the remaining budget divided by a
  measured per-second working-set cost, clamped to 20-120 seconds. Threads are
  limited to at most four and reduced on small budgets.
- Enforce the limit with a parent RSS watchdog sampling `/proc/<pid>/status`
  every 100 ms, plus a rlimit backstop applied by a hidden self-exec helper
  before it execs the decoder. The helper also raises `oom_score_adj` and sets
  `MALLOC_ARENA_MAX=2`. `OVERHEARD_ASR_MEMORY_MB` overrides the cap.
- Apply the same wrapper to diarization. Diarization stays whole-track so
  speaker cluster IDs are consistent across a track; if it exceeds the cap it
  warns and transcription continues without speaker labels.

## Consequences

- Decoder memory is bounded by chunk length and the cap, and long inputs no
  longer hit the model's attention shape limit.
- A long meeting takes extra model-load time per chunk, about two seconds
  each, and progress reports chunk completion.
- A chunk that is killed by the cap returns a clear memory-limit error and the
  session remains retryable instead of taking down the desktop.
- Model-load overhead and the cap are visible in logs at the start of
  transcription.

## Alternatives

- cgroup v2 `MemoryMax`: rejected as the primary mechanism because user
  session delegation is not available inside the Flatpak sandbox.
- Running the decoder in the daemon process with a timer-based gap split only
  by VAD: rejected because it keeps a large native heap alive in the daemon.
- Chunking diarization independently: rejected because cluster IDs would not
  match across chunks without a global embedding clusterer.

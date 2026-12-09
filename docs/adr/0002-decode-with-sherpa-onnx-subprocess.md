# 0002. Decode with sherpa-onnx as a subprocess after recording

Date: 2026-12-09
Status: Accepted

## Context

The app is a cgo-free GTK application built with puregotk. Parakeet Unified EN is a non-streaming NeMo transducer. It can be run through sherpa-onnx via cgo bindings, a persistent server, or a one-shot CLI invocation per track.

## Decision

Run `sherpa-onnx-offline` once per track after Stop. Keep the archived audio, then decode and write the transcript.

## Consequences

- The model loads once per track (about 2 seconds) and decodes at roughly RTF 0.05 on this CPU. A one-hour session costs a few minutes, not real time.
- The app keeps its cgo-free property and its simple process model.
- Text appears after Stop, not during recording. This was an explicit trade-off.
- A failed or interrupted transcription can be retried without re-recording, because audio is archived first.

## Alternatives

- cgo bindings to the sherpa-onnx C API: rejected because it breaks the cgo-free build and adds NixOS runtime linking work.
- A persistent websocket server: rejected because it adds a second moving process for a feature we do not need.
- Live decoding: rejected because the model is non-streaming, accuracy is worse on short chunks, and it requires a warm model in-process.

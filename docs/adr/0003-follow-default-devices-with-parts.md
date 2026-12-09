# 0003. Follow PipeWire defaults by rotating parts

Date: 2026-12-09
Status: Accepted

## Context

People switch headsets and speakers during meetings. A recording that pins a device at Start silently loses audio after the switch. Following the default keeps capturing but changes the device under a track.

## Decision

Poll PipeWire's default source and sink once a second. When a default changes, close the current part and open a new part on the new device, recording its offset on the session timeline. Assemble the track at Stop by concatenating parts with silence padding.

## Consequences

- A headset switch mid-session keeps recording without starting a new session.
- The session schema must carry parts with device names and offsets, not just two files.
- A device switch costs a short gap (typically a few hundred milliseconds) filled with silence, and both tracks stay aligned.
- Origin and device are separate concepts. Transcript labels never change because a device changed.

## Alternatives

- Pin devices at Start: rejected because it silently drops the new device.
- Stop the session on any device change: rejected because a headset switch would end the recording.
- Follow the default at the audio layer with a single long-lived stream: not possible, because a PulseAudio stream stays linked to the device it started on.
- Capture the sink directly with `pw-record --target`: rejected after testing. WirePlumber ignores the target on a sink and links the recording to the microphone. Sink monitors are only reliably reachable as PulseAudio monitor sources, so capture uses `parec`.

# Glossary

The vocabulary of Overheard. One recording product, one language.

## Session

**What it is**: One interval between pressing Start and pressing Stop. It owns a folder, two audio timelines and one transcript.

**Not**: A device connection, a single utterance, or the lifetime of the app.

## Track

**What it is**: The complete audio timeline for one origin across a whole session. A track is the thing you listen to and transcribe.

**Not**: A device. A track may have been recorded from several devices.

## Origin

**What it is**: What a track represents. There are exactly two: `mic`, the local speaker, and `system`, what the computer plays.

**Not**: A speaker identity. Origin answers "which side of the conversation", not "who exactly".

## Device

**What it is**: The audio device a recording currently comes from, as seen through PipeWire's PulseAudio compatibility layer. It can change during a session when the default mic or sink changes.

**Not**: The same thing as an origin. A headset swap changes the device, never the origin.

## Part

**What it is**: A contiguous recording of one origin from one device. A track is assembled from one or more parts, with silence filling the gaps between them.

**Not**: A user-visible artifact. Only tracks are surfaced.

## Segment

**What it is**: A timestamped span of recognized speech on one track, produced by grouping recognized tokens at pauses, sentence boundaries and speaker changes.

**Not**: An utterance in the acoustic sense. Adjacent segments may be one breath group split for readability.

## Speaker

**What it is**: A display identity for one voice on one track, produced by diarization and named for the session. A track with one voice stays Me or Them; several voices become Me 1, Me 2 or Them 1, Them 2. Names can be changed per session.

**Not**: A person across tracks. Each track is clustered on its own, so the same person on the microphone and in the system audio has two identities.

## Transcript

**What it is**: The segments from both tracks, ordered by time and labeled by speaker. The portable form is `transcript.md`; the structured form is `transcript.json`.

**Not**: A verbatim record of everything audible. It contains only what the model recognized.

## Template

**What it is**: The system prompt that shapes a summary. Built-in templates cover a general meeting, a standup and a job interview; the chosen template's id is frozen into the session and can change while recording.

**Not**: A transcript format or a recognition model. A template does not affect transcription.

## Summary

**What it is**: The Markdown answer from an OpenAI-compatible endpoint, given a template and the transcript text. Stored as `summary.json` (with template, model and error state) and `summary.md`.

**Not**: Part of the transcript, and not local. A summary exists only when someone chose a template or asked for one, and it is the one thing the app sends off the machine.

## Model

**What it is**: The local speech recognition package. Currently Parakeet Unified EN 0.6B, English only, run through sherpa-onnx. Speaker identification uses a separate segmentation and embedding pack.

**Not**: A cloud service. No audio leaves the machine.

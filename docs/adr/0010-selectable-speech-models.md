# 0010. Selectable speech models and languages

Date: 2026-12-12
Status: Accepted

## Context

The app hardcoded a single NeMo Parakeet model and a transducer command line.
sherpa-onnx supports several offline families, and users want languages other
than English. The window already talks to the daemon over D-Bus, so the model
choice belongs in the daemon and needs a picker in Settings.

## Decision

- Embed a curated catalog of models with pinned URL, SHA-256 and size. The
  initial set is Parakeet EN (default, same directory as before so existing
  installs do not download again), Whisper Base, Whisper Small and SenseVoice
  Small.
- A `modelSpec` knows its family and builds the sherpa arguments:
  - transducer: encoder, decoder, joiner, tokens, model type
  - whisper: encoder, decoder, tokens, `--model-type=whisper`,
    `--whisper-enable-token-timestamps=true`, optional `--whisper-language`
  - sense voice: model, tokens, `--sense-voice-language` (auto by default)
- Add `model_id` and `language` to settings. The daemon owns them and exposes
  `Models`, `SetModel`, `DownloadModel` and `DeleteModel` over D-Bus.
- Selecting a model activates it. Downloading a model fetches it without
  switching. Downloads run in the background and report progress.
- Settings shows downloaded and available models as cards with a description,
  accuracy and speed bars, language count, size on disk or download size,
  Active and Recommended badges, search, and download/delete actions.
- Start and Transcribe ensure the selected model as a safety net, so a missing
  model downloads then.
- Segmentation learns CJK sentence punctuation. For models that return text
  without token timestamps, sentences are distributed across the track
  duration by character count.
- The CLI gains `models`, and `record`/`transcribe` accept `--model` and
  `--language` overrides.

## Consequences

- English remains the default and the existing Parakeet download is reused.
- Multilingual models cost more disk: Whisper Base about 450 MB on disk,
  Whisper Small about 1.3 GB, SenseVoice about 230 MB.
- Whisper needs token timestamps, which requires models exported with
  attention outputs. If a model returns no timestamps, the fallback keeps the
  transcript readable but less aligned between the two tracks.
- Accuracy and speed are editor estimates, not benchmarks.
- The catalog is compiled in, so adding a model ships with an app update.
- Deleting the active model is refused; the user activates another first.

## Alternatives

- A remote model registry: lets models change without an app update, but
  weakens the pinned-hash trust model and needs signing.
- Arbitrary model directories: more flexible, but leaves validation, disk
  management and command selection to the user.
- Switching models per track: unnecessary; both tracks should use the same
  language model.

# 0013. Optional summaries with a bring-your-own OpenAI-compatible endpoint

Date: 2026-12-12
Status: Accepted

## Context

A transcript is useful, but readers often want the short version: what was
decided, who promised what, and where the meeting left open questions. Running
another local model just for that would mean shipping an LLM in the Flatpak and
asking every user to download several gigabytes, which the transcription models
already make big enough.

Most people who want summaries already have an API key for an OpenAI-compatible
service, or run a local server (Ollama, llama.cpp, LM Studio) that speaks the
same protocol. Overheard should let them use it without becoming a client for
one vendor, and without sending audio anywhere.

## Decision

- Summaries are optional and off until the user sets an endpoint and a model in
  Settings. The feature uses `POST <base>/chat/completions` with the standard
  JSON shape and a bearer token when a key is present, so any compatible
  server works, including a local one with no key.
- Only the transcript text is sent. Audio never leaves the machine. README and
  the AppStream description say so instead of claiming that nothing leaves the
  machine.
- A **template** is the system prompt. The transcript is the user message.
  Three templates ship in the binary: general meeting, standup and job
  interview. User templates are stored in `settings.json` and merged with the
  built-ins.
- The chosen template is frozen into `session.json` when recording starts and
  can still change while recording. Stop summarizes automatically when a
  template is set and an API key is configured; otherwise the Sessions page has
  a Summarize button, which also serves keyless local servers.
- Summary generation runs in the daemon, not the window, because it owns the
  session lifecycle, the saved endpoint and the secrets. The window triggers it
  over D-Bus like Re-transcribe.
- The API key lives in `secrets.json` in the app's config directory with mode
  `0600` (inside Flatpak, the sandbox's private config path). Keeping it out of
  `settings.json` matters because both processes rewrite that file for unrelated
  settings. Settings keeps the key prefilled in a password entry, and the
  window fetches it over the session bus on demand; both run as the same user.
  A keyring would need `org.freedesktop.secrets` in the sandbox for more
  ceremony than this app needs.
- A summary is stored with the session as `summary.json` and `summary.md`. The
  record keeps the template, model, base URL, a SHA-256 of the transcript and
  any error, so a failed summary is visible without failing the recording and a
  re-transcription can mark the summary as out of date.
- The input is capped at 150k characters, cut at a segment boundary, with the
  truncation recorded as a warning. A long meeting should not overflow a
  model's context silently.
- No streaming and no automatic retries. One request, one result, and a clear
  error the user can retry.

## Consequences

- The privacy claim becomes conditional: transcription stays local, summaries
  are opt-in and send text only.
- Long transcripts can lose detail when truncated. A future setting could
  raise the cap or chunk the transcript.
- The summary is a model output and can be wrong. It never replaces the
  transcript, which stays the source of truth.
- A manual summary blocks starting a recording while it runs, matching how
  transcription already behaves.

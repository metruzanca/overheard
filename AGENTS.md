# AGENTS.md

- Checks: `mise run check` (format, vet and tests for both build tags, AppStream metadata, ADR numbering). Tests are hermetic and need no audio device.
- D-Bus smoke test: `mise run smoke-rpc` starts the daemon on a private bus and exercises the RPC surface without a display.
- Vocabulary: `GLOSSARY.md` defines session, track, origin, device and part.
- Architecture: README "How it works". Capture, parts and session status live in `internal/overheard/capture.go` and `session.go`.
- Two processes: `overheardd` is the tray/recorder daemon built with `-tags daemon` and no GTK; `overheard` is the GTK window and CLI. They talk over D-Bus (`rpc.go`, `daemon.go`). Keep GTK imports out of the daemon build.
- Design decisions for non-obvious choices get an ADR in `docs/adr/`. Filenames are `NNNN-slug.md`; when a number is taken, suffix the later file with `b` (`0011b-slug.md`).
- Release process: `docs/releasing.md`. Publishing is triggered by pushing a `v*` tag.

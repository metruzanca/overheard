# AGENTS.md

- Checks: `gofmt -l .`, `go vet ./...`, `go test ./...`. Tests are hermetic and need no audio device.
- Vocabulary: `GLOSSARY.md` defines session, track, origin, device and part.
- Architecture: README "How it works". Capture, parts and session status live in `internal/overheard/capture.go` and `session.go`.
- Design decisions for non-obvious choices get an ADR in `docs/adr/`.
- Release process: `docs/releasing.md`. Publishing is triggered by pushing a `v*` tag.

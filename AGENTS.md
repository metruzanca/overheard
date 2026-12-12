# AGENTS.md

- Checks: `gofmt -l .`, `go vet ./...`, `go test ./...`, and the same three with `-tags daemon`. Tests are hermetic and need no audio device.
- Vocabulary: `GLOSSARY.md` defines session, track, origin, device and part.
- Architecture: README "How it works". Capture, parts and session status live in `internal/overheard/capture.go` and `session.go`.
- Two processes: `overheardd` is the tray/recorder daemon built with `-tags daemon` and no GTK; `overheard` is the GTK window and CLI. They talk over D-Bus (`rpc.go`, `daemon.go`). Keep GTK imports out of the daemon build.
- Design decisions for non-obvious choices get an ADR in `docs/adr/`.
- Release process: `docs/releasing.md`. Publishing is triggered by pushing a `v*` tag.

# AGENTS.md

- Checks: `mise run check` (format, shell syntax, vet and tests for both build tags, AppStream metadata, ADR numbering, D-Bus RPC smoke). Tests are hermetic and need no audio device.
- If using Nix/NixOS: run Go commands inside `nix-shell` or through a `mise` task; plain `go test` outside the shell fails in puregotk init.
- D-Bus smoke test: `mise run smoke-rpc` starts the daemon on a private bus and exercises the RPC surface without a display. `mise run check` and CI run it too.
- UI widgets live in `internal/overheard/ui.go`; GTK4/libadwaita bindings are puregotk wrappers. Check method signatures in `$(go env GOPATH)/pkg/mod/codeberg.org/puregotk/puregotk@*/v4/{gtk,adw,gio,pango}`.
- Vocabulary: `GLOSSARY.md` defines session, track, origin, device and part.
- Architecture: README "How it works". Capture, parts and session status live in `internal/overheard/capture.go` and `session.go`.
- Two processes: `overheardd` is the tray/recorder daemon built with `-tags daemon` and no GTK; `overheard` is the GTK window and CLI. They talk over D-Bus (`rpc.go`, `daemon.go`). Keep GTK imports out of the daemon build.
- Design decisions for non-obvious choices get an ADR in `docs/adr/`. Filenames are `NNNN-slug.md`; when a number is taken, suffix the later file with `b` (`0011b-slug.md`).
- Release process: `docs/releasing.md`. Publishing is triggered by pushing a `v*` tag. Always run a local build and full test pass (`mise run check`) before cutting a release.

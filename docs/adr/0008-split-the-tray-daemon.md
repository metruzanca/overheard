# 0008. Split the tray daemon from the GTK window

Date: 2026-12-12
Status: Accepted

## Context

Even after closing the window, warm idle sat near 80 MB. GTK, GStreamer, their
plugin registry and font caches stay mapped for the life of the process, and
there is no safe way to unload them while the same process may need them again.
The window is the only part that needs GTK; recording, the session pipeline and
the tray do not.

## Decision

- Build two binaries from the same package with a build tag:
  - `overheard`: the GTK window and CLI, built without tags.
  - `overheardd`: the tray and recorder daemon, built with `-tags daemon`, so
    `ui.go` and `run.go` are excluded and no GTK import reaches the linker.
- The daemon owns `App`, the tray icon and a D-Bus API at
  `io.github.metruzanca.Overheard.Daemon`.
- The window is a client. It reads sessions from disk, polls `Status` every
  500 ms and calls `Toggle`, `Retry`, `Delete` and `Quit`. Closing the window
  exits the process, returning all GTK, GStreamer and UI heap memory. The
  daemon keeps recording.
- The tray's Show action launches `overheard`; GApplication single-instance
  brings an existing window forward.
- The window starts the daemon on demand if it is not running, which costs a
  short delay the first time.
- Autostart runs `overheardd`, so login leaves only the daemon resident.

## Consequences

- Tray idle measured at 16 to 18 MB. Window open is about 55 to 60 MB. Closing
  the window returns to 16 to 18 MB instead of staying near 80 MB.
- Recording continues with no window, and can be started from the tray.
- The player ([0007](0007-always-show-media-controls.md)) lives entirely in the
  window process, so its GStreamer runtime is returned when the window closes.
- The window's "recording in progress" quit dialog is gone. The tray Quit saves
  the recording and exits; closing the window only closes the window.
- The CLI stays in the GTK binary, so `overheard list` briefly maps GTK. It is
  short-lived and does not affect the daemon.
- Two binaries must be built and shipped together. The Flatpak manifest builds
  both and the daemon gets its own `--own-name` and `--talk-name`.

## Alternatives

- Keep one process and unload GTK or GStreamer on close: not supported, and
  `gst_deinit` is unsafe while GTK may use the media backend again.
- A custom IPC socket instead of D-Bus: avoids the bus but duplicates the tray
  connection and the existing action plumbing. Flatpak allows the app to own a
  subname of its app ID, which D-Bus handles cleanly.

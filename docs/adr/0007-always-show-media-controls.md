# 0007. Always show the media controls, release the player off-page

Date: 2026-12-12
Status: Accepted

## Context

With GDK's GL support disabled ([0006](0006-defer-the-media-pipeline.md)), the
playback pipeline no longer drags in the graphics stack. Showing
`GtkMediaControls` costs one-time GStreamer runtime memory (about 10 MB) the
first time a `GtkMediaFile` is created, not the 145 MB it used to.

Deferring the pipeline behind a Play button was therefore not worth the worse
UI. The user asked for the play/pause and timeline controls to always be
visible. The remaining problem is that puregotk does not unref GObjects when
the Go wrapper is collected, so replacing a `GtkMediaFile` without releasing it
would leak a pipeline per session switch.

## Decision

- Create the `GtkMediaFile` and `GtkMediaControls` when a session with audio is
  selected. Show the controls immediately; there is no separate Play button.
- `releaseMedia` pauses the stream, clears `GtkMediaControls:media-stream`, and
  calls `Unref` on the `GtkMediaFile` by hand.
- Release when the user leaves the Sessions page, deletes the loaded session,
  selects a session without audio, or the window is destroyed. Recreate it when
  the Sessions page comes back with a selection.
- Hook the `AdwViewStack` `notify` signal and compare the visible page name.

## Consequences

- Sessions page with a playable session selected: about 10 MB above baseline.
  Playing adds a little more.
- Leaving the page or closing the window releases the pipeline. Measured in the
  Flatpak: threads drop from 24 to 16 and file descriptors from 21 to 12.
- The GStreamer libraries and plugin registry stay mapped for the life of the
  process once used, so that ~10 MB is only returned when Overheard exits, not
  when the window closes into the tray. That is the price of using
  `GtkMediaControls`; unloading GStreamer (`gst_deinit`) while GTK may use it
  again is not safe.
- Explicit `Unref` prevents a pipeline leak on every session switch.

## Alternatives

- Subprocess player ([0005](0005-playback-as-a-subprocess.md)): returns all the
  memory on close but cannot drive `GtkMediaControls`.
- Defer until Play ([0006](0006-defer-the-media-pipeline.md)): lower footprint
  for reading only, but the extra Play button is worse UX.
- `gst_deinit` after release: unsupported while GTK can reuse the media backend.

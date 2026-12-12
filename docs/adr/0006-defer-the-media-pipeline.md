# 0006. Defer the media pipeline and disable GDK GL for playback

Date: 2026-12-12
Status: Superseded by [0007](0007-always-show-media-controls.md)

## Context

`GtkMediaControls` gives a much better player than a plain Play button: pause,
a seek bar and a duration readout. The cost was the pipeline behind it.
`GtkMediaFile` prepares GStreamer's `GstPlay` as soon as it is created, and
`GtkGstPaintable` always tries to create a GDK GL context for the video sink,
even for audio-only media. That loaded LLVM, llvmpipe, the Vulkan ICDs and the
NVIDIA EGL libs and allocated about 90 MB of GL buffers. GstGL kept those
buffers after the window was destroyed, so the process stayed at about 235 MB
until restart.

Earlier we moved playback to an ffplay child to avoid the GL stack
([0005](0005-playback-as-a-subprocess.md)), which kept memory low but lost the
controls.

Reading GTK's media backend shows the escape hatch. `gtkgstpaintable.c` asks
GDK for a GL context and only wraps the sink in `glsinkbin` when it gets one;
otherwise it uses the plain `GtkGstSink`, which delivers CPU `GdkMemoryTexture`
frames. `GDK_DISABLE=gl` makes that context request fail, so the CPU sink is
used.

## Decision

- Create the `GtkMediaFile` and `GtkMediaControls` on the first Play, not when
  a session is selected. Before that, show a Play button.
- When the cairo renderer is in use, add `gl` to `GDK_DISABLE` so GTK's media
  sink takes its CPU path. An explicit `GSK_RENDERER=gl` or `vulkan` leaves
  GDK GL enabled, for anyone who wants it.
- Keep the controls for the rest of the window's life and swap the stream when
  the selection changes.

## Consequences

- Selecting sessions to read transcripts stays at about 60 MB and never loads
  a media pipeline.
- Playing a recording stays at about 67 MB instead of about 210 MB, and the
  play/pause and seek controls are back.
- The media sink converts video frames on the CPU. This app plays audio only,
  so there are no frames to convert.
- A GDK GL context request now fails by design. Debug output may mention that,
  which is expected.
- Closing the window disposes the player and returns the process to its
  baseline; the GStreamer libraries stay mapped but are small and clean.

## Alternatives

- ffplay child process: low memory but no controls.
- Custom play/pause/timeline over ffplay: keeps memory low but reimplements the
  widget and tracks position by parsing player output.
- Leave GDK GL enabled: costs about 145 MB and does not come back after close.

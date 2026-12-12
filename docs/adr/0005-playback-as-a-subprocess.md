# 0005. Play recordings in a subprocess

Date: 2026-12-12
Status: Superseded by [0006](0006-defer-the-media-pipeline.md)

## Context

Selecting a session with audio created a `GtkMediaFile`. GTK's media backend
prepares a GStreamer Play pipeline and a GL video sink even when the media is
audio only. That loaded the whole graphics stack into Overheard: LLVM (37 MB),
llvmpipe, the Vulkan ICDs and the NVIDIA EGL libs, plus about 90 MB of GL
buffers. Memory went from 65 MB to about 235 MB and did not come back after the
window was destroyed, because GstGL keeps its context and buffer pools for the
life of the process.

Most of the time a user opens the Sessions page to read a transcript, not to
play audio. Loading a media pipeline on selection was paying that cost for
every session.

## Decision

- Do not create a player when a session is selected. Show a Play button only
  when the session has a `mix.opus`.
- Start `ffplay -nodisp -autoexit` as a child process when the button is
  pressed, and kill it on Stop, on selecting another session, when the session
  is deleted, and when the window is destroyed.
- Tear the window down on quit as well, so a playback child cannot outlive the
  app.

## Consequences

- Overheard never loads the GL stack. The app stays at the same footprint
  whether a transcript is selected or not.
- Playback memory lives in the child and is reclaimed by the kernel when it
  exits, including when the window is closed mid-play.
- The `GtkMediaControls` widget is replaced by a Play/Stop button, so there is
  no seek bar or pause button. A later change can add a slider that restarts
  `ffplay` at an offset, or SIGSTOP/SIGCONT for pause.
- `ffplay` is assumed to be available wherever the app runs. It ships with the
  ffmpeg package the pipeline already depends on. A missing ffplay surfaces as
  an error in the window, not a startup failure.

## Alternatives

- Create the `GtkMediaFile` on Play and dispose it on Stop: still loads the GL
  stack, and GstGL keeps the buffers after disposal, so the process never
  returns to its baseline.
- `gst-launch-1.0 playbin uri=... video-sink=fakesink`: also a child and also
  avoids GL, but adds a GStreamer dependency and no easier control than ffplay.
- Keep the in-app player and accept the spike: rejected because it conflicts
  with the low idle footprint the tray mode depends on.

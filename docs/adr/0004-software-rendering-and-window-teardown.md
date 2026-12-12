# 0004. Render with cairo and destroy the window when it closes

Date: 2026-12-12
Status: Accepted

## Context

Overheard is a long-lived tray app. At idle it held about 180 MB of resident
memory, and almost none of that was the recorder. Profiling the live process
showed roughly 100 MB of Vulkan and GL driver pages (`libnvidia-*`, the
`/dev/nvidiactl` mapping, Mesa and 15 MB of LLVM), loaded by the GSK renderer
for a window that only draws labels, a button and a list.

Closing the window did not help. `GtkWindow:set-hide-on-close` kept the whole
widget tree, the media pipeline and the drawing surface alive so the tray could
show the same window again.

## Decision

- Default `GSK_RENDERER` to `cairo` before the GTK application starts, unless
  the environment already sets it. Drop `--device=dri` from the Flatpak so the
  app cannot open the GPU at all.
- Destroy the window on close and rebuild it on the next show. Without a tray
  this is still a quit, as before.
- Create the `GtkMediaFile` and `GtkMediaControls` on first playback instead of
  at window build time, so GStreamer is not loaded until it is needed.

## Consequences

- Idle memory drops by about 100 MB with no visible change in this UI. Scrolling
  a long transcript is CPU-bound instead of GPU-bound, which is fine at this
  size.
- A closed window costs nothing, so the tray state is the smallest state.
- Rebuilding the window on show adds a short, invisible delay and means UI
  state (selection, playback position) is reset. That is acceptable because the
  window is meant to be a viewer.
- `--device=dri` can be added back if a future feature needs video decode or a
  GL area, together with an explicit renderer choice.

## Alternatives

- Software GL (llvmpipe or lavapipe): still loads Mesa and LLVM, and can still
  pull in the vendor ICD. Cairo avoids the whole stack.
- Keep hide-on-close and rely on the compositor to drop buffers: the widgets and
  the surface stay resident, so most of the cost remains.
- Split the tray into a separate non-GTK process: the real fix for a
  single-digit tray footprint, but it moves `App` behind a D-Bus surface and
  changes single-instance behaviour. Revisit only if the tray baseline is still
  too large after this change.

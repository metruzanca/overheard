# 0012. Support GNOME and other desktop environments

Date: 2026-12-12
Status: Accepted

## Context

Overheard is built for GNOME, but the pieces it depends on are mostly desktop
neutral already: the tray is a StatusNotifierItem (KDE's native protocol), the
Flatpak uses the Background portal for autostart, capture goes through the
PulseAudio compatibility layer, and the window is GTK4/libadwaita. KDE Plasma
is the second target. A perfect Breeze-style integration is not worth a Qt
port, but the app should not lose its tray or its controls on Plasma.

Three rough edges showed up:

- The idle tray icon was hardcoded white, which disappears on a light Plasma
  or XFCE panel.
- The tray item was registered exactly once at daemon start. If the panel's
  StatusNotifierWatcher was not up yet, the session had no tray icon at all.
- On desktops without a tray host the daemon kept running invisibly after the
  window closed, with no way to reach it except starting the window again.

## Decision

- Keep one GTK4/libadwaita window for every desktop. Plasma renders it with
  Adwaita styling, which is accepted as imperfect but usable. No Qt port.
- Pick the idle tray icon from `XDG_CURRENT_DESKTOP`, `XDG_SESSION_DESKTOP`
  then `DESKTOP_SESSION`. GNOME and sessions that name no desktop keep the
  white icon; every other desktop gets `overheard-symbolic` so the panel can
  recolor it. The recording icon stays red everywhere.
- Retry tray registration every ten seconds until a StatusNotifierWatcher
  answers. This covers panels that start after session autostart and tray-less
  desktops, which keep failing quietly.
- Expose tray availability in `Status`. When it is false the window shows a
  one-line note on the Record page and quitting the window also quits the
  daemon, so the recorder does not outlive its only control surface.
- Write standard XDG autostart keys alongside the GNOME one, and tell KDE to
  start the daemon after the panel.

## Consequences

- KDE, Cinnamon, LXQt and Budgie get a working tray without extra setup.
  GNOME still needs the AppIndicator extension, and XFCE or MATE need a panel
  plugin, as before.
- A tray-less session now stops recording when the window closes instead of
  leaving an orphan daemon. That is the same outcome as quitting from the
  tray, so audio is still saved.
- Re-registering after the watcher process itself restarts was not handled in
  this decision; [0017](0017-tray-registration-after-watcher-restart.md) adds
  watcher change tracking and re-registration.
- The tray retry is one cheap D-Bus call every ten seconds on sessions that
  never get a tray. It stops as soon as a watcher answers.

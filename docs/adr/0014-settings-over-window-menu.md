# 0014. Move app-wide controls into Settings and drop the window menu

Date: 2026-12-13
Status: Accepted

## Context

The window header carried a hamburger menu with Start/Stop Recording,
Sessions, Open on Startup, About and Quit. Start/Stop and Sessions duplicate
the Record and Sessions pages, and `Ctrl+R` already toggles recording. Open on
Startup and About are infrequent and belong with the other settings. Keeping
the menu meant a third place to find actions and kept a builder for a menu that
mostly repeated the page switcher.

## Decision

- Remove the window menu button and its builder. The header keeps only the
  page switcher.
- Put Open on Startup in a General group at the top of Settings. The switch
  drives the same desktop portal or autostart file as before, and writes
  `Open on Startup` to `settings.json`.
- Put About at the bottom of Settings, as a row with an About button that opens
  the same `AdwAboutDialog`.
- Keep `Ctrl+R` for Start/Stop and `Ctrl+Q` for Quit as application actions.
  Quit also remains in the tray menu and by closing the window.

This supersedes the sentence in ADR 0009 that kept Open on Startup in the main
menu.

## Consequences

- The window has no menu and no visible Quit item. The tray menu and `Ctrl+Q`
  cover quitting; a desktop without a tray can still close the window, which
  quits the recorder there.
- The About action and the menu builder are gone, and autostart is handled by
  the Settings switch instead of a stateful application action.
- The Settings page gets a General group at the top and an About group at the
  bottom, so it is the one place for application-wide options.

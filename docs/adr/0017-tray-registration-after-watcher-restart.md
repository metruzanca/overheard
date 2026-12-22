# 0017. Re-register the tray item after a watcher restart

Date: 2026-12-22
Status: Accepted

## Context

ADR 0012 retried tray registration only until the first success. GNOME Shell
disables and re-enables extensions when the session locks and unlocks, which
destroys the AppIndicator extension's `StatusNotifierWatcher` and starts a new
one with an empty item list. The daemon kept running with `tray: true` in its
status, but the top bar had no icon until the daemon restarted. A panel or
watcher process restart has the same effect.

## Decision

- Keep the `StatusNotifierItem` object and its D-Bus connection exported for
  the daemon lifetime; only repeat the watcher registration call.
- Watch `NameOwnerChanged` for `org.kde.StatusNotifierWatcher`. Losing the name
  marks the tray unavailable and clears the registered state. A new owner
  registers the existing item immediately.
- On the existing ten second retry tick, also check the watcher's
  `RegisteredStatusNotifierItems` list while registered and register again if
  the item is missing or the watcher cannot be reached. This covers a missed
  name change or a watcher that dropped items in place.
- Expose the watcher loss through `Status.Tray` so the window can show its
  no-tray note while the indicator is gone.

## Consequences

- Locking and unlocking the session restores the tray icon as soon as the
  extension re-enables, without restarting `overheardd`.
- The daemon makes one property read against the watcher every ten seconds.
  It stops when no watcher is present because the regular registration retry
  already covers that case.

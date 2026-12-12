# 0009. Selectable capture devices, Automatic by default

Date: 2026-12-12
Status: Accepted

## Context

Capture followed the PulseAudio defaults for both tracks. That is the right
default, but users with several microphones or sinks had no way to pin one.
The tray daemon already owns capture, and the window now talks to it over
D-Bus, so the choice belongs in the daemon and needs a small UI to set it.

## Decision

- Add `mic_source` and `system_sink` to `settings.json`. Empty means
  Automatic: follow `pactl info` defaults, exactly as before.
- The daemon owns the settings file. The window reads and writes the device
  choices through `Settings()` and `SetDevices()` on the existing D-Bus API.
- `Devices()` enumerates sources and sinks through
  `pactl -f json list sources/sinks`, which includes descriptions. Older pactl
  versions fall back to `pactl list short`.
- The recorder asks the App for its targets on every one-second poll.
  Changing a device therefore rotates a part on the next tick, using the same
  path that already handled a desktop default change.
- A configured device that is not present falls back to the default. The
  setting is kept so the device is used again when it comes back.
- Settings tab: two `Adw.ComboRow`s, Automatic plus sources for the microphone
  and sinks for the system track. Monitor sources are hidden from the
  microphone list because they are system audio.

## Consequences

- Automatic is unchanged for anyone who never opens Settings.
- A pinned device applies to the current recording within about a second, with
  a sub-second gap filled by silence in the timeline.
- The window enumerates devices when it is built and whenever the Settings tab
  is shown. The daemon is the only process that writes device settings.
- `Open on Startup` stays in the main menu and reloads the settings file before
  saving, so it does not overwrite a device change.
- Device descriptions are not stable identifiers, so names are stored.

## Alternatives

- Apply choices only on the next recording: simpler but surprising mid-meeting.
- Let the window run `pactl` itself: duplicates the parsing and the fallback.
- Store descriptions: they change with locales and drivers; names are stable.

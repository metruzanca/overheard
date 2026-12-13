# macOS port plan

Date: 2026-12-12
Status: In progress

Overheard ships for Linux as a Flatpak. This plan takes it to macOS first, then
Windows, without changing how the Linux build works.

## Goal

A signed-and-bundled `.app` and `.dmg` for Apple Silicon that records the
microphone and the system audio, transcribes locally, and runs the same GTK4
and libadwaita window as Linux.

Windows follows in a second pass with the same seams: a `.exe` installer, a
WASAPI capture helper and a named-pipe transport.

## Decisions

- Keep GTK4 and libadwaita on every platform. No UI rewrite.
- Capture system audio on macOS with a Core Audio process tap, not ScreenCaptureKit
  and not a BlackHole driver install.
- Apple Silicon only for the first release. Homebrew bottles are single-arch, so a
  universal app would mean building GTK from source.
- Play recordings with `ffplay` in a subprocess on macOS. Homebrew `gtk4` does not
  depend on GStreamer, so `GtkMediaFile` cannot work there without bundling the
  whole stack.
- Unsigned distribution for now, with the Gatekeeper and SmartScreen notes in the
  README.
- Build and test locally on a Mac. CI comes after the local flow is solid.

## Constraints the design leans on

- The daemon (`overheardd`) links no GTK. On macOS, GTK and a status-bar item
  both want the main run loop. Keeping the two-process split from ADR 0008
  sidesteps the conflict entirely.
- The recorder already takes `newPartCmd` and `resolve` as fields. A platform
  supplies those two functions, so capture swaps without touching the part,
  rotation and assembly logic.
- Capture is "spawn a process that writes raw 48 kHz stereo PCM". Every platform
  keeps that contract, so the rest of the pipeline is unchanged.

## Milestones

### M0. Spikes

Two throwaway programs, deleted once they answer their question.

- A Swift binary that creates a `CATapDescription`, wraps it in a private
  aggregate device and writes PCM to stdout. Confirms the tap works and shows
  which process macOS attributes the System Audio Recording permission to when
  the binary is launched from a terminal.
- A minimal `.app` that launches the current window with `PUREGOTK_LIB_FOLDER`
  pointing inside `Contents/Frameworks`. Confirms the binding loads a bundled GTK
  and libadwaita.

### M1. Capture

- `macos/capture/` Swift package producing `overheard-capture`.
- `capture_darwin.go` and `devices_darwin.go`.
- `paths_darwin.go`, with `~/Music` and `~/Library/Application Support`.

The helper contract mirrors `parec`:

```
overheard-capture --track mic --device <uid>   raw s16le 48 kHz stereo to stdout
overheard-capture --track system
overheard-capture --list                        JSON for deviceList
overheard-capture --defaults                    JSON, polled once a second
```

On macOS the sink list becomes one "System audio" entry, because a tap is not
per-device. The Settings page still shows a microphone picker and the fixed
system entry.

Verify with no UI: `./overheard record --duration 10s` writes `mic.opus`,
`system.opus`, `mix.opus` and a transcript.

### M2. Daemon, transport and tray

- `rpc_unix.go`: the existing method set over JSON lines on a Unix socket in
  `~/Library/Caches/overheard/`.
- Move the D-Bus wiring out of `daemon.go` and `rpc.go` into `daemon_linux.go`
  and `rpc_dbus.go`.
- `tray_darwin.go` with a status-bar item in the daemon process.
- `autostart_darwin.go` writing a LaunchAgent plist.
- `open_darwin.go` for the Open folder button.
- `playback_ffplay.go` for the Sessions page.

Local development runs the window against the Homebrew `gtk4` and `libadwaita`.
`puregotk` already searches `/opt/homebrew/lib` for `darwin_arm64`, so no
environment wiring is needed until the app is bundled.

Verify: the window lists sessions, plays one, records from the menu bar, and
survives closing and reopening the window.

### M3. App bundle

- `scripts/build-macos.sh` assembles `Overheard.app`.
- `dylibbundler` copies the dependency closure into `Contents/Frameworks` and
  rewrites install names.
- Bundle `share/glib-2.0/schemas`, the gdk-pixbuf loaders, the hicolor theme and
  the app icons.
- A launcher in `Contents/MacOS` sets `PUREGOTK_LIB_FOLDER`, `GTK_DATA_PREFIX`,
  `XDG_DATA_DIRS`, `GDK_PIXBUF_MODULEDIR`, `GDK_PIXBUF_MODULE_FILE` and
  `GSETTINGS_SCHEMA_DIR`, then execs the real binary.
- `Info.plist` with `NSAudioCaptureUsageDescription` and
  `LSMinimumSystemVersion` 14.2.
- Bundle `ffmpeg`, `ffplay` and the static `sherpa-onnx` binaries, resolved by a
  new `toolPath()` that looks next to the executable before PATH.
- Ad-hoc `codesign --deep -s -` over the bundle.

Verify from `/Applications`, including that the audio prompt names Overheard.

### M4. Disk image

`create-dmg` with an Applications symlink, plus the README note for
`xattr -dr com.apple.quarantine`.

## Files

```
macos/capture/Package.swift
macos/capture/Sources/overheard-capture/main.swift
scripts/build-macos.sh
data/macos/Info.plist
internal/overheard/
  capture_linux.go    capture_darwin.go    capture_windows.go
  devices_linux.go    devices_darwin.go    devices_windows.go
  paths_linux.go      paths_darwin.go      paths_windows.go
  tray_linux.go       tray_darwin.go       tray_windows.go
  autostart_linux.go  autostart_darwin.go  autostart_windows.go
  rpc_dbus.go         rpc_unix.go
  open_linux.go       open_darwin.go       open_windows.go
  playback_gtk.go     playback_ffplay.go
  toolpath.go
```

`capture.go` keeps `part`, `recorder` and the rotation poll. Only
`resolveDefaults`, `parseDefaults`, `deviceMuted`, `parecCommand` and the
`pactl info` check in `start` move to `capture_linux.go`.

## Development on the Mac

```
brew install go gtk4 libadwaita pkg-config dylibbundler create-dmg ffmpeg
xcode-select --install
# unpack the sherpa-onnx osx-universal2 static build into PATH
```

Linux checks stay as they are: `gofmt -l .`, `go vet ./...`, `go test ./...`,
and the same three with `-tags daemon`.

## Risks

- **Core Audio tap and TCC attribution.** A bare binary launched from a terminal
  may get the permission attributed to the terminal. If M0 shows that, either
  ad-hoc sign the helper or move a minimal `.app` forward into M1.
- **Bundled GTK.** The dylib closure and data directories are fiddly but
  well-trodden. `otool -L` must show no `/opt/homebrew` paths in the bundle.
- **No signing.** Gatekeeper friction on first launch, and ad-hoc signatures can
  re-prompt for audio permission after a rebuild.

## Windows, after macOS

The same seams carry over. Remaining work:

- Patch `puregotk` for `.dll` names and a `windows_amd64` search path, as a
  `replace` fork if upstream will not take it.
- `capture_windows.exe` on WASAPI loopback for the system track.
- Named-pipe transport and a Win32 tray item in the daemon.
- `HKCU\...\Run` autostart.
- An Inno Setup `.exe` installer with the GTK runtime.

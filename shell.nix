{ pkgs ? import <nixpkgs> { } }:

# puregotk has no cgo and loads GTK at runtime; it locates the shared objects
# through pkg-config, so the dev outputs must be in the shell environment.
# pkg-config itself has to be a native build input for its setup hook to
# populate PKG_CONFIG_PATH from the build inputs below.
pkgs.mkShell {
  nativeBuildInputs = [
    pkgs.pkg-config
    pkgs.go
  ];
  buildInputs = [
    pkgs.gtk4
    pkgs.libadwaita
    # Capture and encoding. parec and pactl come from PulseAudio, which is
    # how PipeWire exposes sink monitors.
    pkgs.pipewire
    pkgs.pulseaudio
    pkgs.ffmpeg
    # Local speech recognition (Parakeet via sherpa-onnx).
    pkgs.sherpa-onnx
  ];

  # mise exports GOROOT for its own Go, which breaks the Go from nixpkgs.
  shellHook = ''
    unset GOROOT
  '';
}

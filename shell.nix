{ pkgs ? import <nixpkgs> { } }:

# puregotk has no cgo and loads GTK at runtime; it locates the shared objects
# through pkg-config, so the dev outputs must be in the shell environment.
pkgs.mkShell {
  buildInputs = [
    pkgs.pkg-config
    pkgs.gtk4
    pkgs.libadwaita
  ];
}

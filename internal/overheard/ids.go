package overheard

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/godbus/dbus/v5"
)

const appID = "io.github.metruzanca.Overheard"

// applicationObjectPath is the GApplication object path derived from its app
// id, used to ask an existing window to present itself.
func applicationObjectPath(id string) dbus.ObjectPath {
	return dbus.ObjectPath("/" + strings.ReplaceAll(id, ".", "/"))
}

// daemonBusName is the well-known bus name the tray daemon owns. It is a
// subname of the app ID, which Flatpak allows the app to own.
const daemonBusName = appID + ".Daemon"

// daemonBinaryPath finds the tray daemon next to this binary, falling back to
// the name on PATH for development builds.
func daemonBinaryPath() string {
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "overheardd")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "overheardd"
}

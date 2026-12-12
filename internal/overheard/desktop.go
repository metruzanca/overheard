package overheard

import (
	"os"
	"strings"
)

// desktopEnvKeys are the variables a session can use to name its desktop,
// in order of preference. XDG_CURRENT_DESKTOP is the standard one; the
// others are fallbacks for sessions that predate it.
var desktopEnvKeys = []string{"XDG_CURRENT_DESKTOP", "XDG_SESSION_DESKTOP", "DESKTOP_SESSION"}

// sessionDesktop returns the first desktop name the session advertises.
func sessionDesktop() string {
	for _, key := range desktopEnvKeys {
		if v := os.Getenv(key); v != "" {
			return v
		}
	}
	return ""
}

// isGNOME reports whether the session is GNOME. GNOME's top bar stays dark
// in both color schemes, so the white tray icon reads better there.
func isGNOME() bool {
	for _, name := range strings.FieldsFunc(sessionDesktop(), func(r rune) bool {
		return r == ':' || r == ';'
	}) {
		if strings.HasPrefix(strings.ToLower(name), "gnome") {
			return true
		}
	}
	return false
}

// idleTrayIcon picks the icon shown while not recording. Panels on desktops
// other than GNOME recolor a "-symbolic" icon to match their style; a fixed
// white icon vanishes on a light panel. A session that names no desktop keeps
// the white icon, which is what the app has always shipped.
func idleTrayIcon() string {
	if desktop := sessionDesktop(); desktop == "" || isGNOME() {
		return idleIconName
	}
	return idleSymbolicIconName
}

package overheard

import "testing"

func TestSessionDesktopPrefersCurrent(t *testing.T) {
	t.Setenv("XDG_CURRENT_DESKTOP", "KDE")
	t.Setenv("XDG_SESSION_DESKTOP", "plasma")
	t.Setenv("DESKTOP_SESSION", "gnome")
	if got := sessionDesktop(); got != "KDE" {
		t.Errorf("sessionDesktop() = %q, want KDE", got)
	}
}

func TestSessionDesktopFallsBack(t *testing.T) {
	t.Setenv("XDG_CURRENT_DESKTOP", "")
	t.Setenv("XDG_SESSION_DESKTOP", "")
	t.Setenv("DESKTOP_SESSION", "xfce")
	if got := sessionDesktop(); got != "xfce" {
		t.Errorf("sessionDesktop() = %q, want xfce", got)
	}
}

func TestIdleTrayIcon(t *testing.T) {
	tests := []struct {
		desktop string
		want    string
	}{
		{"", idleIconName},
		{"GNOME", idleIconName},
		{"ubuntu:GNOME", idleIconName},
		{"GNOME-Classic", idleIconName},
		{"KDE", idleSymbolicIconName},
		{"plasma", idleSymbolicIconName},
		{"XFCE", idleSymbolicIconName},
		{"X-Cinnamon", idleSymbolicIconName},
		{"sway", idleSymbolicIconName},
	}
	for _, tt := range tests {
		t.Run(tt.desktop, func(t *testing.T) {
			t.Setenv("XDG_CURRENT_DESKTOP", tt.desktop)
			t.Setenv("XDG_SESSION_DESKTOP", "")
			t.Setenv("DESKTOP_SESSION", "")
			if got := idleTrayIcon(); got != tt.want {
				t.Errorf("idleTrayIcon() = %q, want %q", got, tt.want)
			}
		})
	}
}

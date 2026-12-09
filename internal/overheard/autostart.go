package overheard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	portalBusName          = "org.freedesktop.portal.Desktop"
	portalObjectPath       = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalRequestInterface = "org.freedesktop.portal.Request"
	portalBackgroundIface  = "org.freedesktop.portal.Background"
	portalRequestTimeout   = 2 * time.Minute
	portalResponseSuccess  = uint32(0)
)

var errAutostartDenied = errors.New("the desktop did not allow autostart to change")

// setAutostart enables or disables starting at login and returns the state the
// desktop settled on. Inside a sandbox the Background portal writes the
// autostart entry on the host; a native build writes it directly.
func setAutostart(ctx context.Context, enabled bool) (bool, error) {
	if os.Getenv("FLATPAK_ID") != "" {
		return setAutostartPortal(ctx, enabled)
	}
	return setAutostartFile(enabled)
}

// setAutostartPortal asks the desktop portal to create or remove the
// autostart entry. The portal is asynchronous: the call returns a request
// handle and the result arrives as a Response signal on the same connection.
func setAutostartPortal(ctx context.Context, enabled bool) (bool, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false, fmt.Errorf("connect to the session bus: %w", err)
	}
	defer conn.Close()

	names := conn.Names()
	if len(names) == 0 {
		return false, errors.New("session bus did not report a unique name")
	}
	sender := strings.ReplaceAll(strings.TrimPrefix(names[0], ":"), ".", "_")
	token := fmt.Sprintf("overheard%d", time.Now().UnixNano())
	handle := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + sender + "/" + token)

	// Watch this request before calling, so a fast response is not missed.
	// The broad rule is a fallback for portals that return a different handle.
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(handle),
		dbus.WithMatchInterface(portalRequestInterface),
		dbus.WithMatchMember("Response"),
	); err != nil {
		return false, fmt.Errorf("watch portal response: %w", err)
	}
	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface(portalRequestInterface),
		dbus.WithMatchMember("Response"),
	); err != nil {
		return false, fmt.Errorf("watch portal responses: %w", err)
	}

	ch := make(chan *dbus.Signal, 4)
	conn.Signal(ch)

	options := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(token),
		"reason":       dbus.MakeVariant("Start Overheard automatically when you log in."),
		"autostart":    dbus.MakeVariant(enabled),
		"commandline":  dbus.MakeVariant([]string{"overheard", "--hidden"}),
	}
	obj := conn.Object(portalBusName, portalObjectPath)
	call := obj.CallWithContext(ctx, portalBackgroundIface+".RequestBackground", 0, "", options)
	if call.Err != nil {
		return false, fmt.Errorf("request background permission: %w", call.Err)
	}
	var returned dbus.ObjectPath
	if len(call.Body) > 0 {
		returned, _ = call.Body[0].(dbus.ObjectPath)
	}

	timer := time.NewTimer(portalRequestTimeout)
	defer timer.Stop()
	for {
		select {
		case sig, ok := <-ch:
			if !ok {
				return false, errors.New("portal response channel closed")
			}
			if sig.Path != handle && sig.Path != returned {
				continue
			}
			if len(sig.Body) < 2 {
				return false, errors.New("portal returned a malformed response")
			}
			code, _ := sig.Body[0].(uint32)
			results, _ := sig.Body[1].(map[string]dbus.Variant)
			switch code {
			case portalResponseSuccess:
			case 1:
				return false, errAutostartDenied
			default:
				return false, fmt.Errorf("desktop portal returned response %d", code)
			}
			if v, ok := results["autostart"]; ok {
				if got, ok := v.Value().(bool); ok {
					return got, nil
				}
			}
			return enabled, nil
		case <-timer.C:
			return false, errors.New("timed out waiting for the desktop portal")
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// setAutostartFile is the fallback for a native build, where the app can write
// the session's autostart directory itself.
func setAutostartFile(enabled bool) (bool, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return false, err
	}
	path := filepath.Join(config, "autostart", appID+".desktop")

	if !enabled {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("remove autostart entry: %w", err)
		}
		return false, nil
	}

	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	exec := exe
	if strings.ContainsAny(exec, " \t") {
		exec = `"` + strings.ReplaceAll(exec, `"`, `\"`) + `"`
	}
	entry := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=Overheard
Comment=Record meetings and transcribe them locally
Exec=%s --hidden
X-GNOME-Autostart-enabled=true
`, exec)

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, fmt.Errorf("create autostart directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(entry), 0o644); err != nil {
		return false, fmt.Errorf("write autostart entry: %w", err)
	}
	return true, nil
}

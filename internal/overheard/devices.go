package overheard

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

// deviceInfo is one selectable Pulse device, as shown in Settings.
type deviceInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Monitor     bool   `json:"monitor,omitempty"`
}

// deviceList is everything the Settings page and the capture resolver need.
type deviceList struct {
	Sources       []deviceInfo `json:"sources"`
	Sinks         []deviceInfo `json:"sinks"`
	DefaultSource string       `json:"defaultSource"`
	DefaultSink   string       `json:"defaultSink"`
}

type pactlDevice struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	MonitorSource string `json:"monitor_source"`
}

// listDevices enumerates sources and sinks through the Pulse compatibility
// layer. JSON gives descriptions; older pactl versions fall back to the short
// listing with prettified names.
func listDevices(ctx context.Context) (deviceList, error) {
	sources, err := pactlDevices(ctx, "sources")
	if err != nil {
		return deviceList{}, err
	}
	sinks, err := pactlDevices(ctx, "sinks")
	if err != nil {
		return deviceList{}, err
	}
	out, err := exec.CommandContext(ctx, "pactl", "info").Output()
	if err != nil {
		return deviceList{}, fmt.Errorf("read pulseaudio defaults: %w", err)
	}
	defMic, defSink := parseDefaults(string(out))
	if defMic == "" || defSink == "" {
		return deviceList{}, fmt.Errorf("pulseaudio did not report a default microphone and sink")
	}

	dl := deviceList{DefaultSource: defMic, DefaultSink: defSink}
	for _, d := range sources {
		if d.Name == "" {
			continue
		}
		dl.Sources = append(dl.Sources, deviceInfo{
			Name:        d.Name,
			Description: deviceLabel(d.Name, d.Description),
			Monitor:     strings.HasSuffix(d.Name, ".monitor"),
		})
	}
	for _, d := range sinks {
		if d.Name == "" {
			continue
		}
		dl.Sinks = append(dl.Sinks, deviceInfo{
			Name:        d.Name,
			Description: deviceLabel(d.Name, d.Description),
		})
	}
	sort.Slice(dl.Sources, func(i, j int) bool { return dl.Sources[i].Description < dl.Sources[j].Description })
	sort.Slice(dl.Sinks, func(i, j int) bool { return dl.Sinks[i].Description < dl.Sinks[j].Description })
	return dl, nil
}

func pactlDevices(ctx context.Context, kind string) ([]pactlDevice, error) {
	out, err := exec.CommandContext(ctx, "pactl", "-f", "json", "list", kind).Output()
	if err == nil {
		if devices, ok := parsePactlDevices(out); ok {
			return devices, nil
		}
	}
	out, err = exec.CommandContext(ctx, "pactl", "list", "short", kind).Output()
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", kind, err)
	}
	var devices []pactlDevice
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) >= 2 && fields[1] != "" {
			devices = append(devices, pactlDevice{Name: fields[1]})
		}
	}
	return devices, nil
}

func parsePactlDevices(out []byte) ([]pactlDevice, bool) {
	var devices []pactlDevice
	if err := json.Unmarshal(out, &devices); err != nil {
		return nil, false
	}
	return devices, true
}

func deviceLabel(name, description string) string {
	if description != "" {
		return description
	}
	return prettyDeviceName(name)
}

// chooseTargets applies the saved device choices to a device list. Empty
// settings mean "automatic": follow the desktop defaults.
func chooseTargets(s settings, dl deviceList) (mic, system audioDevice, err error) {
	if dl.DefaultSource == "" || dl.DefaultSink == "" {
		return audioDevice{}, audioDevice{}, fmt.Errorf("pulseaudio did not report a default microphone and sink")
	}
	mic = audioDevice{Name: dl.DefaultSource}
	if s.MicSource != "" && hasDevice(dl.Sources, s.MicSource) {
		mic = audioDevice{Name: s.MicSource}
	}
	system = audioDevice{Name: dl.DefaultSink + ".monitor", Sink: true}
	if s.SystemSink != "" && hasDevice(dl.Sinks, s.SystemSink) {
		system = audioDevice{Name: s.SystemSink + ".monitor", Sink: true}
	}
	return mic, system, nil
}

func hasDevice(devices []deviceInfo, name string) bool {
	for _, d := range devices {
		if d.Name == name {
			return true
		}
	}
	return false
}

// resolveTargets resolves the devices to capture. Automatic settings use the
// cheap default lookup; explicit settings validate against the full list and
// fall back to the default when the device is gone.
func resolveTargets(ctx context.Context, s settings) (mic, system audioDevice, err error) {
	if s.MicSource == "" && s.SystemSink == "" {
		return resolveDefaults(ctx)
	}
	dl, err := listDevices(ctx)
	if err != nil {
		return resolveDefaults(ctx)
	}
	return chooseTargets(s, dl)
}

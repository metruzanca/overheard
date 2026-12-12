package overheard

import "testing"

func testDeviceList() deviceList {
	return deviceList{
		Sources: []deviceInfo{
			{Name: "mic-builtin", Description: "Built-in Microphone"},
			{Name: "mic-usb", Description: "USB Microphone"},
			{Name: "speakers.monitor", Description: "Speakers Monitor", Monitor: true},
		},
		Sinks: []deviceInfo{
			{Name: "speakers", Description: "Speakers"},
			{Name: "headset", Description: "Headset"},
		},
		DefaultSource: "mic-builtin",
		DefaultSink:   "speakers",
	}
}

func TestChooseTargetsAuto(t *testing.T) {
	mic, system, err := chooseTargets(settings{}, testDeviceList())
	if err != nil {
		t.Fatal(err)
	}
	if mic.Name != "mic-builtin" || mic.Sink {
		t.Errorf("mic = %+v, want the default source", mic)
	}
	if system.Name != "speakers.monitor" || !system.Sink {
		t.Errorf("system = %+v, want the default sink monitor", system)
	}
}

func TestChooseTargetsExplicit(t *testing.T) {
	mic, system, err := chooseTargets(settings{MicSource: "mic-usb", SystemSink: "headset"}, testDeviceList())
	if err != nil {
		t.Fatal(err)
	}
	if mic.Name != "mic-usb" {
		t.Errorf("mic = %q, want mic-usb", mic.Name)
	}
	if system.Name != "headset.monitor" || !system.Sink {
		t.Errorf("system = %+v, want headset.monitor", system)
	}
}

func TestChooseTargetsMissingFallsBack(t *testing.T) {
	mic, system, err := chooseTargets(settings{MicSource: "gone", SystemSink: "gone"}, testDeviceList())
	if err != nil {
		t.Fatal(err)
	}
	if mic.Name != "mic-builtin" {
		t.Errorf("mic = %q, want the default", mic.Name)
	}
	if system.Name != "speakers.monitor" {
		t.Errorf("system = %q, want the default monitor", system.Name)
	}
}

func TestChooseTargetsNeedsDefaults(t *testing.T) {
	dl := testDeviceList()
	dl.DefaultSink = ""
	if _, _, err := chooseTargets(settings{}, dl); err == nil {
		t.Fatal("expected an error without a default sink")
	}
}

func TestParsePactlDevices(t *testing.T) {
	raw := []byte(`[{"index":1,"name":"mic","description":"A Mic"},{"index":2,"name":"sink","description":"A Sink"}]`)
	devices, ok := parsePactlDevices(raw)
	if !ok || len(devices) != 2 {
		t.Fatalf("parsed %d devices, ok=%v", len(devices), ok)
	}
	if devices[0].Name != "mic" || devices[1].Description != "A Sink" {
		t.Errorf("unexpected devices: %+v", devices)
	}
	if _, ok := parsePactlDevices([]byte("not json")); ok {
		t.Error("invalid JSON should not parse")
	}
}

package overheard

import (
	"fmt"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

const (
	sniInterface  = "org.kde.StatusNotifierItem"
	sniPath       = dbus.ObjectPath("/StatusNotifierItem")
	menuInterface = "com.canonical.dbusmenu"
	menuPath      = dbus.ObjectPath("/MenuBar")

	watcherBus       = "org.kde.StatusNotifierWatcher"
	watcherPath      = dbus.ObjectPath("/StatusNotifierWatcher")
	watcherInterface = "org.kde.StatusNotifierWatcher"
)

// The tray icons ship with the app in the hicolor theme. All use the same
// bubble; idle is white or symbolic and recording is red. GNOME gets the
// white icon because its top bar stays dark and renders symbolic icons
// smaller. Other desktops get the symbolic icon, which the panel recolors:
// a white icon disappears on a light Plasma or XFCE panel.
const (
	idleIconName         = "io.github.metruzanca.Overheard-white"
	idleSymbolicIconName = "io.github.metruzanca.Overheard-symbolic"
	recordingIconName    = "io.github.metruzanca.Overheard-recording"
)

// tray is a StatusNotifierItem backed by a DBusMenu. GNOME Shell shows it in
// the top bar through the AppIndicator extension.
type tray struct {
	conn     *dbus.Conn
	busName  string
	onShow   func()
	onToggle func()
	onQuit   func()

	mu        sync.Mutex
	recording bool
	elapsed   string
	props     *prop.Properties
	revision  uint32
}

type sniItem struct{ tray *tray }

type dbusMenu struct{ tray *tray }

type iconPixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

type toolTip struct {
	IconName   string
	IconPixmap []iconPixmap
	Title      string
	Subtitle   string
}

type menuLayout struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

type groupProperties struct {
	ID         int32
	Properties map[string]dbus.Variant
}

type menuEvent struct {
	ID        int32
	EventID   string
	Data      dbus.Variant
	Timestamp uint32
}

func newTray(onShow, onToggle, onQuit func()) (*tray, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect to session bus: %w", err)
	}

	// Register the item under the connection's unique name instead of a
	// well-known org.kde.StatusNotifierItem-<pid> name. Sandboxes such as
	// Flatpak refuse ownership of arbitrary names, while watchers accept the
	// unique name, and every sandbox can own its own.
	names := conn.Names()
	if len(names) == 0 {
		conn.Close()
		return nil, fmt.Errorf("session bus did not report a unique name")
	}

	t := &tray{
		conn:     conn,
		busName:  names[0],
		onShow:   onShow,
		onToggle: onToggle,
		onQuit:   onQuit,
	}

	if err := t.export(); err != nil {
		conn.Close()
		return nil, err
	}

	return t, nil
}

// register asks the StatusNotifierWatcher to show the item. The watcher keeps
// a list of items for its own lifetime, so this must run again after the
// watcher process (for example a GNOME Shell extension reload) restarts.
func (t *tray) register() error {
	watcher := t.conn.Object(watcherBus, watcherPath)
	if err := watcher.Call(watcherInterface+".RegisterStatusNotifierItem", 0, t.busName).Err; err != nil {
		return fmt.Errorf("register with StatusNotifierWatcher: %w", err)
	}
	return nil
}

// watched reports whether the current watcher still lists this item.
func (t *tray) watched() (bool, error) {
	watcher := t.conn.Object(watcherBus, watcherPath)
	variant, err := watcher.GetProperty(watcherInterface + ".RegisteredStatusNotifierItems")
	if err != nil {
		return false, err
	}
	var items []string
	if err := variant.Store(&items); err != nil {
		return false, fmt.Errorf("read watcher items: %w", err)
	}
	for _, item := range items {
		if item == t.busName {
			return true, nil
		}
	}
	return false, nil
}

func (t *tray) export() error {
	if err := t.conn.Export(&sniItem{tray: t}, sniPath, sniInterface); err != nil {
		return fmt.Errorf("export status notifier item: %w", err)
	}
	if err := t.conn.Export(&dbusMenu{tray: t}, menuPath, menuInterface); err != nil {
		return fmt.Errorf("export menu: %w", err)
	}

	icon := idleTrayIcon()
	itemProps := prop.Map{
		sniInterface: {
			"Category":            {Value: "ApplicationStatus"},
			"Id":                  {Value: "overheard"},
			"Title":               {Value: "Overheard"},
			"Status":              {Value: "Active"},
			"WindowId":            {Value: int32(0)},
			"IconName":            {Value: icon, Writable: true, Emit: prop.EmitTrue},
			"IconPixmap":          {Value: []iconPixmap{}, Writable: true, Emit: prop.EmitTrue},
			"OverlayIconName":     {Value: ""},
			"OverlayIconPixmap":   {Value: []iconPixmap{}},
			"AttentionIconName":   {Value: ""},
			"AttentionIconPixmap": {Value: []iconPixmap{}},
			"AttentionMovieName":  {Value: ""},
			"ToolTip": {Value: toolTip{
				IconName: icon,
				Title:    "Overheard",
				Subtitle: "Click to show the window",
			}, Writable: true, Emit: prop.EmitTrue},
			"ItemIsMenu": {Value: false},
			"Menu":       {Value: menuPath},
		},
	}
	props, err := prop.Export(t.conn, sniPath, itemProps)
	if err != nil {
		return fmt.Errorf("export item properties: %w", err)
	}
	t.props = props
	t.revision = 1

	menuProps := prop.Map{
		menuInterface: {
			"Version":       {Value: uint32(3)},
			"TextDirection": {Value: "ltr"},
			"Status":        {Value: "normal"},
			"IconThemePath": {Value: []string{}},
		},
	}
	if _, err := prop.Export(t.conn, menuPath, menuProps); err != nil {
		return fmt.Errorf("export menu properties: %w", err)
	}

	return nil
}

// Close releases the bus name and removes the icon from the top bar.
func (t *tray) Close() {
	if t.conn != nil {
		t.conn.Close()
		t.conn = nil
	}
}

// StatusNotifierItem methods.

func (x *sniItem) Activate(_ int32, _ int32) *dbus.Error {
	x.tray.onShow()
	return nil
}

func (x *sniItem) SecondaryActivate(_ int32, _ int32) *dbus.Error {
	x.tray.onShow()
	return nil
}

func (x *sniItem) ContextMenu(_ int32, _ int32) *dbus.Error { return nil }

func (x *sniItem) Scroll(_ int32, _ string) *dbus.Error { return nil }

func (x *sniItem) ProvideXdgActivationToken(_ string) *dbus.Error { return nil }

// DBusMenu methods.

func (x *dbusMenu) GetLayout(parentID int32, _ int32, _ []string) (uint32, menuLayout, *dbus.Error) {
	x.tray.mu.Lock()
	rev := x.tray.revision
	x.tray.mu.Unlock()
	return rev, x.tray.layout(parentID), nil
}

func (x *dbusMenu) GetGroupProperties(ids []int32, _ []string) ([]groupProperties, *dbus.Error) {
	out := make([]groupProperties, 0, len(ids))
	for _, id := range ids {
		l := x.tray.layout(id)
		out = append(out, groupProperties{ID: l.ID, Properties: l.Properties})
	}
	return out, nil
}

func (x *dbusMenu) Event(id int32, eventID string, _ dbus.Variant, _ uint32) *dbus.Error {
	if eventID == "clicked" {
		x.tray.clicked(id)
	}
	return nil
}

func (x *dbusMenu) EventGroup(events []menuEvent) ([]int32, *dbus.Error) {
	for _, e := range events {
		if e.EventID == "clicked" {
			x.tray.clicked(e.ID)
		}
	}
	return []int32{}, nil
}

func (x *dbusMenu) AboutToShow(_ int32) (bool, *dbus.Error) { return false, nil }

func (x *dbusMenu) AboutToShowGroup(_ []int32) ([]int32, []int32, *dbus.Error) {
	return []int32{}, []int32{}, nil
}

// setRecording updates the icon, tooltip and menu to match the recorder.
func (t *tray) setRecording(recording bool, elapsed string) {
	t.mu.Lock()
	if t.recording == recording && t.elapsed == elapsed {
		t.mu.Unlock()
		return
	}
	stateChanged := t.recording != recording
	t.recording = recording
	t.elapsed = elapsed
	t.revision++
	rev := t.revision
	t.mu.Unlock()

	icon := idleTrayIcon()
	subtitle := "Click to show the window"
	if recording {
		icon = recordingIconName
		subtitle = "Recording " + elapsed
	}

	// The icon only changes when recording starts or stops. The elapsed
	// subtitle changes every second, so keep that in the tooltip only.
	if stateChanged && t.props != nil {
		if err := t.props.Set(sniInterface, "IconName", dbus.MakeVariant(icon)); err != nil {
			logf("tray: update IconName: %v", err)
		}
		if err := t.props.Set(sniInterface, "IconPixmap", dbus.MakeVariant([]iconPixmap{})); err != nil {
			logf("tray: update IconPixmap: %v", err)
		}
	}
	if t.props != nil {
		if err := t.props.Set(sniInterface, "ToolTip", dbus.MakeVariant(toolTip{
			IconName:   icon,
			IconPixmap: []iconPixmap{},
			Title:      "Overheard",
			Subtitle:   subtitle,
		})); err != nil {
			logf("tray: update ToolTip: %v", err)
		}
	}
	if t.conn != nil {
		if stateChanged {
			if err := t.conn.Emit(sniPath, sniInterface+".NewIcon", icon, []iconPixmap{}); err != nil {
				logf("tray: emit NewIcon: %v", err)
			}
		}
		if err := t.conn.Emit(sniPath, sniInterface+".NewToolTip"); err != nil {
			logf("tray: emit NewToolTip: %v", err)
		}
		if err := t.conn.Emit(menuPath, menuInterface+".LayoutUpdated", rev, int32(0)); err != nil {
			logf("tray: emit LayoutUpdated: %v", err)
		}
	}
}

func (t *tray) isRecording() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.recording
}

func (t *tray) clicked(id int32) {
	switch id {
	case 1:
		t.onShow()
	case 4:
		t.onToggle()
	case 3:
		t.onQuit()
	}
}

func (t *tray) layout(id int32) menuLayout {
	item := func(id int32, label string) menuLayout {
		return menuLayout{ID: id, Properties: map[string]dbus.Variant{
			"label":   dbus.MakeVariant(label),
			"enabled": dbus.MakeVariant(true),
			"visible": dbus.MakeVariant(true),
		}}
	}
	disabled := func(id int32, label string, visible bool) menuLayout {
		return menuLayout{ID: id, Properties: map[string]dbus.Variant{
			"label":   dbus.MakeVariant(label),
			"enabled": dbus.MakeVariant(false),
			"visible": dbus.MakeVariant(visible),
		}}
	}

	t.mu.Lock()
	recording := t.recording
	elapsed := t.elapsed
	t.mu.Unlock()
	toggleLabel := "Start Recording"
	if recording {
		toggleLabel = "Stop Recording"
	}

	switch id {
	case 0:
		return menuLayout{
			ID: 0,
			Properties: map[string]dbus.Variant{
				"children-display": dbus.MakeVariant("submenu"),
			},
			Children: []dbus.Variant{
				dbus.MakeVariant(item(1, "Show Overheard")),
				dbus.MakeVariant(item(4, toggleLabel)),
				dbus.MakeVariant(disabled(5, "Recording "+elapsed, recording)),
				dbus.MakeVariant(menuLayout{ID: 2, Properties: map[string]dbus.Variant{
					"type":    dbus.MakeVariant("separator"),
					"visible": dbus.MakeVariant(true),
				}}),
				dbus.MakeVariant(item(3, "Quit")),
			},
		}
	case 1:
		return item(1, "Show Overheard")
	case 3:
		return item(3, "Quit")
	case 4:
		return item(4, toggleLabel)
	case 5:
		return disabled(5, "Recording "+elapsed, recording)
	default:
		return menuLayout{ID: id, Properties: map[string]dbus.Variant{}}
	}
}

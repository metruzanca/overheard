//go:build !daemon

package overheard

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/gio"
	"codeberg.org/puregotk/puregotk/v4/glib"
	"codeberg.org/puregotk/puregotk/v4/gtk"
)

var (
	idleKeepMu sync.Mutex
	idleKeep   []any
)

// idle runs fn on the GTK main loop. DBus and worker callbacks arrive on
// their own goroutines, so all UI work has to be marshalled back. The
// callback is kept alive because GLib only stores its C pointer.
func idle(fn func()) {
	var cb glib.SourceFunc
	cb = glib.SourceFunc(func(uintptr) bool {
		defer releaseIdle(&cb)
		fn()
		return false
	})
	idleKeepMu.Lock()
	idleKeep = append(idleKeep, &cb)
	idleKeepMu.Unlock()
	glib.IdleAdd(&cb, 0)
}

// addEnvFlag appends flag to a colon-separated environment variable unless it
// is already present. It uses the GLib environment so GTK and GDK see it.
func addEnvFlag(name, flag string) {
	current := glib.Getenv(name)
	if current == "" {
		glib.Setenv(name, flag, true)
		return
	}
	for _, f := range strings.FieldsFunc(current, func(r rune) bool {
		return r == ':' || r == ',' || r == ' '
	}) {
		if f == flag {
			return
		}
	}
	glib.Setenv(name, current+":"+flag, true)
}

// releaseIdle drops a one-shot callback once it has run. Without this the
// keep-alive slice grows for the whole process lifetime.
func releaseIdle(cb *glib.SourceFunc) {
	idleKeepMu.Lock()
	defer idleKeepMu.Unlock()
	for i, p := range idleKeep {
		if p == cb {
			idleKeep = append(idleKeep[:i], idleKeep[i+1:]...)
			return
		}
	}
}

// RunGUI starts the GTK window and blocks until it closes. The window is a
// client of the tray daemon, which owns recording and playback state. Closing
// the window exits this process, so GTK and GStreamer memory goes with it.
func RunGUI(sessionsDir, modelsDir string, hidden bool) {
	_ = modelsDir
	_ = hidden
	// The window is a handful of labels, a button and a list. Force the CPU
	// renderer so GTK does not load the Vulkan/GL driver stack, which costs
	// about 100 MB of RSS for work a software rasterizer does just as well
	// here. An explicit value from the user or the desktop wins.
	if glib.Getenv("GSK_RENDERER") == "" {
		glib.Setenv("GSK_RENDERER", "cairo", true)
	}
	// GTK's media backend creates a GDK GL context for the audio player's
	// video sink even when the media has no video. With the cairo renderer
	// nothing else needs GL, so disable it and let the sink use its CPU path.
	if glib.Getenv("GSK_RENDERER") == "cairo" {
		addEnvFlag("GDK_DISABLE", "gl")
	}
	// Cap glibc's per-thread arenas. With the GStreamer and GTK thread pools
	// this trims anonymous memory, and the UI does no heavy allocation.
	if glib.Getenv("MALLOC_ARENA_MAX") == "" {
		glib.Setenv("MALLOC_ARENA_MAX", "2", true)
	}
	debug.SetGCPercent(50)

	client, err := ensureDaemon()
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	gapp := adw.NewApplication(appID, gio.GApplicationDefaultFlagsValue)

	var u *ui
	ensureUI := func() *ui {
		if u == nil {
			u = buildUI(client, sessionsDir, gapp)
			u.quit = func() { gapp.Quit() }
			u.refreshSessions()
			if st, err := client.Status(); err == nil {
				u.applyStatus(st)
			}
			u.refreshSettingsPage()

			self := u
			var onClose func(gtk.Window) bool
			onClose = func(gtk.Window) bool {
				// Flush a summary endpoint typed just before closing.
				self.saveSummaryConfig(true)
				// Without a tray item there is nothing to bring the window
				// back to, so the recorder should not outlive it. Quitting
				// saves any audio first.
				if !self.trayAvailable {
					_ = client.Quit()
				}
				gapp.Quit()
				return true
			}
			self.win.ConnectCloseRequest(&onClose)
			self.keep = append(self.keep, &onClose)
		}
		return u
	}
	showWindow := func() { ensureUI().present() }

	onActivate := func(gio.Application) { showWindow() }
	gapp.ConnectActivate(&onActivate)

	currentSettings := loadSettings()
	addToggleAction(gapp, "autostart", currentSettings.OpenOnStartup, func(enabled bool) (bool, error) {
		got, err := setAutostart(context.Background(), enabled)
		if err != nil {
			return got, err
		}
		// Reload first so a device change written by the daemon is kept.
		currentSettings = loadSettings()
		currentSettings.OpenOnStartup = got
		if err := currentSettings.save(); err != nil {
			logf("autostart: save settings: %v", err)
		}
		return got, nil
	}, func(err error) {
		idle(func() { ensureUI().showError(err.Error()) })
	})

	addAction(gapp, "toggle-recording", func() {
		if err := client.Toggle(); err != nil {
			idle(func() { ensureUI().showError(err.Error()) })
		}
	})
	addAction(gapp, "show-sessions", func() {
		showWindow()
		ensureUI().stack.SetVisibleChildName("sessions")
	})
	addAction(gapp, "show-settings", func() {
		showWindow()
		ensureUI().stack.SetVisibleChildName("settings")
	})
	addAction(gapp, "about", func() { showAbout(gapp) })
	addAction(gapp, "quit", func() {
		_ = client.Quit()
		gapp.Quit()
	})

	gapp.SetAccelsForAction("app.toggle-recording", []string{"<Control>r"})
	gapp.SetAccelsForAction("app.quit", []string{"<Control>q"})

	// Logout and task managers send SIGTERM to the window process. Quit the
	// UI cleanly; the daemon keeps recording.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		idle(func() { gapp.Quit() })
	}()

	// Our own flags are not GApplication options.
	code := gapp.Run(1, os.Args[:1])
	if u != nil {
		u.destroy()
	}
	if code != 0 {
		os.Exit(int(code))
	}
}

// ensureDaemon connects to the tray daemon, starting it when it is not
// already running.
func ensureDaemon() (*rpcClient, error) {
	if c, err := connectRPC(); err == nil {
		return c, nil
	}
	spawnDaemon()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if c, err := connectRPC(); err == nil {
			return c, nil
		}
	}
	return nil, fmt.Errorf("could not reach the Overheard daemon; is %s installed?", daemonBinaryPath())
}

func spawnDaemon() {
	cmd := exec.Command(daemonBinaryPath())
	if err := cmd.Start(); err != nil {
		logf("start daemon: %v", err)
	}
}

// addAction registers a parameterless application action and wires its activate
// signal to fn.
func addAction(app *adw.Application, name string, fn func()) {
	action := gio.NewSimpleAction(name, nil)
	var onActivate func(gio.SimpleAction, uintptr)
	onActivate = func(gio.SimpleAction, uintptr) {
		fn()
	}
	action.ConnectActivate(&onActivate)
	app.AddAction(action)
}

// addToggleAction registers a boolean application action. change runs off the
// main loop because the desktop portal may wait for the user, and returns the
// state the desktop settled on. A nil result or an error leaves the menu state
// where it was.
func addToggleAction(app *adw.Application, name string, initial bool, change func(bool) (bool, error), onError func(error)) {
	action := gio.NewSimpleActionStateful(name, nil, glib.NewVariantBoolean(initial))
	var onChangeState func(gio.SimpleAction, uintptr)
	onChangeState = func(current gio.SimpleAction, _ uintptr) {
		requested := !current.GetState().GetBoolean()
		action.SetEnabled(false)
		go func() {
			result, err := change(requested)
			if err != nil {
				idle(func() { action.SetEnabled(true) })
				if onError != nil && !errors.Is(err, errAutostartDenied) {
					onError(err)
				}
				return
			}
			idle(func() {
				action.SetEnabled(true)
				action.SetState(glib.NewVariantBoolean(result))
			})
			if result != requested && onError != nil {
				onError(errAutostartDenied)
			}
		}()
	}
	action.ConnectChangeState(&onChangeState)
	idleKeepMu.Lock()
	idleKeep = append(idleKeep, &onChangeState)
	idleKeepMu.Unlock()
	app.AddAction(action)
}

func buildMenuButton() *gtk.MenuButton {
	appSection := gio.NewMenu()
	appSection.Append("Start/Stop Recording", "app.toggle-recording")
	appSection.Append("Sessions", "app.show-sessions")
	appSection.Append("Open on Startup", "app.autostart")
	appSection.Append("About Overheard", "app.about")

	quitSection := gio.NewMenu()
	quitSection.Append("Quit", "app.quit")

	menu := gio.NewMenu()
	menu.AppendSection("", &appSection.MenuModel)
	menu.AppendSection("", &quitSection.MenuModel)

	button := gtk.NewMenuButton()
	button.SetIconName("open-menu-symbolic")
	button.SetMenuModel(&menu.MenuModel)
	button.SetTooltipText("Main Menu")
	return button
}

func showAbout(app *adw.Application) {
	about := adw.NewAboutDialog()
	about.SetApplicationName("Overheard")
	about.SetApplicationIcon(appID)
	about.SetDeveloperName("Metru")
	about.SetVersion(version)
	about.SetWebsite("https://github.com/metruzanca/overheard")

	active := app.GetActiveWindow()
	if active == nil {
		return
	}
	about.Present(&active.Widget)
}

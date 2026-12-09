package main

import (
	"log"
	"os"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/gio"
	"codeberg.org/puregotk/puregotk/v4/glib"
	"codeberg.org/puregotk/puregotk/v4/gtk"
)

const appID = "io.github.metruzanca.Overheard"

var (
	mainWindow *adw.ApplicationWindow
	appTray    *tray
	trayActive bool
)

func main() {
	app := adw.NewApplication(appID, gio.GApplicationDefaultFlagsValue)
	defer app.Unref()

	onActivate := func(gio.Application) {
		presentMainWindow(app)
	}
	app.ConnectActivate(&onActivate)

	addAction(app, "new-window", func() {
		win := buildWindow(app)
		app.AddWindow(&win.Window)
		win.Present()
	})
	addAction(app, "close-window", func() {
		if w := app.GetActiveWindow(); w != nil {
			w.Close()
		}
	})
	addAction(app, "about", func() {
		showAbout(app)
	})
	addAction(app, "quit", func() {
		app.Quit()
	})

	app.SetAccelsForAction("app.new-window", []string{"<Control>n"})
	app.SetAccelsForAction("app.close-window", []string{"<Control>w"})
	app.SetAccelsForAction("app.quit", []string{"<Control>q"})

	// The tray icon keeps the process alive when the window is hidden.
	t, err := startTray(
		func() { idle(func() { presentMainWindow(app) }) },
		func() { idle(func() { app.Quit() }) },
	)
	if err != nil {
		log.Printf("tray icon unavailable: %v", err)
	} else {
		appTray = t
		trayActive = true
		app.Hold()
	}

	code := app.Run(int32(len(os.Args)), os.Args)
	if appTray != nil {
		appTray.Close()
	}
	if trayActive {
		app.Release()
	}
	if code != 0 {
		os.Exit(int(code))
	}
}

// idle runs fn on the GTK main loop. DBus callbacks arrive on their own
// goroutines, so all UI work has to be marshalled back.
func idle(fn func()) {
	cb := glib.SourceFunc(func(uintptr) bool {
		fn()
		return false
	})
	glib.IdleAdd(&cb, 0)
}

// presentMainWindow creates the main window on first use and shows it
// afterwards. It is hidden rather than destroyed when closed while the tray
// icon is active.
func presentMainWindow(app *adw.Application) {
	if mainWindow == nil {
		mainWindow = buildWindow(app)
		mainWindow.SetHideOnClose(trayActive)
		app.AddWindow(&mainWindow.Window)
	}
	mainWindow.Present()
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

// buildWindow builds an application window: an Adwaita header bar with a
// hamburger menu button, and a centered greeting in the content area.
func buildWindow(app *adw.Application) *adw.ApplicationWindow {
	win := adw.NewApplicationWindow(&app.Application)
	win.SetTitle("Overheard")
	win.SetDefaultSize(720, 480)

	header := adw.NewHeaderBar()
	header.PackEnd(&buildMenuButton().Widget)

	content := gtk.NewBox(gtk.OrientationVerticalValue, 8)
	content.SetHalign(gtk.AlignCenterValue)
	content.SetValign(gtk.AlignCenterValue)
	content.SetHexpand(true)
	content.SetVexpand(true)

	title := gtk.NewLabel("Hello, World!")
	title.AddCssClass("title-1")
	content.Append(&title.Widget)

	subtitle := gtk.NewLabel("GTK4 + libadwaita, from Go, without cgo")
	subtitle.AddCssClass("dim-label")
	content.Append(&subtitle.Widget)

	toolbar := adw.NewToolbarView()
	toolbar.AddTopBar(&header.Widget)
	toolbar.SetContent(&content.Widget)

	win.SetContent(&toolbar.Widget)
	return win
}

// buildMenuButton returns the header bar's primary menu button.
func buildMenuButton() *gtk.MenuButton {
	appSection := gio.NewMenu()
	appSection.Append("New Window", "app.new-window")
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
	about.SetVersion("0.1.0")
	about.SetWebsite("https://github.com/metruzanca/overheard")

	active := app.GetActiveWindow()
	if active == nil {
		return
	}
	about.Present(&active.Widget)
}

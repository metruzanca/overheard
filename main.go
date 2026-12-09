package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/gio"
	"codeberg.org/puregotk/puregotk/v4/glib"
	"codeberg.org/puregotk/puregotk/v4/gtk"
)

const appID = "io.github.metruzanca.Overheard"

var (
	idleKeepMu sync.Mutex
	idleKeep   []any
)

func main() {
	sessionsDir := flag.String("sessions-dir", defaultSessionsDir(), "directory that holds recorded sessions")
	modelsDir := flag.String("models-dir", defaultModelsDir(), "directory that holds speech models")
	recordFor := flag.Duration("record", 0, "record for this duration without a UI, then exit")
	transcribeDir := flag.String("transcribe", "", "transcribe an existing session directory, then exit")
	flag.Parse()

	app := newAppState(*sessionsDir, *modelsDir)

	if *transcribeDir != "" {
		if err := runTranscribe(app, *transcribeDir); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *recordFor > 0 {
		if err := runHeadless(app, *recordFor); err != nil {
			log.Fatal(err)
		}
		return
	}
	runGUI(app)
}

// idle runs fn on the GTK main loop. DBus and worker callbacks arrive on
// their own goroutines, so all UI work has to be marshalled back. The
// callback is kept alive because GLib only stores its C pointer.
func idle(fn func()) {
	cb := glib.SourceFunc(func(uintptr) bool {
		fn()
		return false
	})
	idleKeepMu.Lock()
	idleKeep = append(idleKeep, &cb)
	idleKeepMu.Unlock()
	glib.IdleAdd(&cb, 0)
}

func runGUI(a *appState) {
	for _, tool := range pipelineTools {
		if err := requireTool(tool); err != nil {
			log.Fatal(err)
		}
	}

	gapp := adw.NewApplication(appID, gio.GApplicationDefaultFlagsValue)

	var u *ui
	ensureUI := func() *ui {
		if u == nil {
			u = buildUI(a, gapp)
			a.attachUI(u)
			u.refreshSessions()
			rec, sess, busy := a.state()
			switch {
			case rec != nil:
				u.setRecording(sess, rec)
			case busy:
				u.setBusy(true, "Working")
			default:
				u.setIdle()
			}
		}
		return u
	}

	var t *tray
	onActivate := func(gio.Application) {
		w := ensureUI()
		if t != nil {
			// Closing the window should only hide it when the tray can
			// bring it back.
			w.win.SetHideOnClose(true)
		}
		w.present()
	}
	gapp.ConnectActivate(&onActivate)

	addAction(gapp, "toggle-recording", func() { go a.toggle() })
	addAction(gapp, "show-sessions", func() {
		w := ensureUI()
		w.present()
		w.stack.SetVisibleChildName("sessions")
	})
	addAction(gapp, "about", func() { showAbout(gapp) })
	addAction(gapp, "quit", func() {
		a.shutdown()
		gapp.Quit()
	})

	gapp.SetAccelsForAction("app.toggle-recording", []string{"<Control>r"})
	gapp.SetAccelsForAction("app.quit", []string{"<Control>q"})

	var err error
	t, err = startTray(
		func() { idle(func() { ensureUI().present() }) },
		func() { go a.toggle() },
		func() { idle(func() { a.shutdown(); gapp.Quit() }) },
	)
	if err != nil {
		log.Printf("tray icon unavailable: %v", err)
	} else {
		gapp.Hold()
	}

	// Our own flags are not GApplication options.
	code := gapp.Run(1, os.Args[:1])
	if t != nil {
		t.Close()
		gapp.Release()
	}
	if code != 0 {
		os.Exit(int(code))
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

func buildMenuButton() *gtk.MenuButton {
	appSection := gio.NewMenu()
	appSection.Append("Start/Stop Recording", "app.toggle-recording")
	appSection.Append("Sessions", "app.show-sessions")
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
	about.SetVersion("0.2.0")
	about.SetWebsite("https://github.com/metruzanca/overheard")

	active := app.GetActiveWindow()
	if active == nil {
		return
	}
	about.Present(&active.Widget)
}

func progressPrinter(last *string) progressFunc {
	return func(frac float64, msg string) {
		if msg == "" || msg == *last {
			return
		}
		*last = msg
		fmt.Fprintf(os.Stderr, "[%3.0f%%] %s\n", frac*100, msg)
	}
}

var pipelineTools = []string{"parec", "pactl", "pw-metadata", "ffmpeg", "sherpa-onnx-offline"}

func checkPipelineTools() error {
	for _, tool := range pipelineTools {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("%s is not on PATH; run inside the project nix shell", tool)
		}
	}
	return nil
}

func runHeadless(a *appState, d time.Duration) error {
	if err := checkPipelineTools(); err != nil {
		return err
	}
	var last string
	progress := progressPrinter(&last)

	m, err := ensureModel(a.ctx, a.modelsDir, nil)
	if err != nil {
		return err
	}
	s, err := createSession(a.sessionsDir)
	if err != nil {
		return err
	}
	r := newRecorder(s)
	if err := r.start(a.ctx); err != nil {
		s.setStatus(statusFailed, err.Error())
		return err
	}
	fmt.Fprintf(os.Stderr, "recording %s for %s\n", s.Dir, d)
	time.Sleep(d)
	parts := r.stop(a.ctx)

	if err := finalizeSession(a.ctx, s, parts, m, progress); err != nil {
		return err
	}
	fmt.Println(s.Dir)
	return nil
}

func runTranscribe(a *appState, dir string) error {
	if err := checkPipelineTools(); err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	s, err := openSession(abs)
	if err != nil {
		return err
	}
	m, err := ensureModel(a.ctx, a.modelsDir, nil)
	if err != nil {
		return err
	}
	var last string
	return a.recoverSession(context.Background(), s, m, progressPrinter(&last))
}

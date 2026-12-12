package overheard

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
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
// keep-alive slice grows for the whole process lifetime, which matters for an
// app that lives in the tray for days.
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

// RunGUI starts the GTK application and blocks until it exits. When hidden is
// true and a tray is available, the first activation from an autostart launch
// stays in the tray. Later activations still open the window.
func (a *App) RunGUI(hidden bool) {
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
	// this trims anonymous memory, and the app does no heavy allocation.
	if glib.Getenv("MALLOC_ARENA_MAX") == "" {
		glib.Setenv("MALLOC_ARENA_MAX", "2", true)
	}
	// The UI is idle most of the time, so collect a smaller heap in exchange
	// for a little more GC work.
	debug.SetGCPercent(50)

	for _, tool := range pipelineTools {
		if err := requireTool(tool); err != nil {
			log.Fatal(err)
		}
	}

	gapp := adw.NewApplication(appID, gio.GApplicationDefaultFlagsValue)

	var t *tray
	var u *ui

	// destroyUI throws the window away. The tray keeps the app alive, so a
	// closed window should not keep its widget tree, media pipeline and
	// drawing surface resident. ensureUI rebuilds it on the next show.
	var destroyUI func()
	destroyUI = func() {
		if u == nil {
			return
		}
		ui := u
		u = nil
		a.attachUI(nil)
		ui.destroy()
	}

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

			self := u
			var onClose func(gtk.Window) bool
			onClose = func(gtk.Window) bool {
				// Without a tray, closing is a quit. While recording it
				// deserves the save-or-discard warning.
				if t == nil {
					if rec, _, _ := a.state(); rec != nil {
						requestQuit(a, gapp, self)
						return true
					}
				}
				destroyUI()
				return true
			}
			self.win.ConnectCloseRequest(&onClose)
			self.keep = append(self.keep, &onClose)
		}
		return u
	}

	// The window is always destroyed on close, so a rebuild is needed before
	// the next show.
	showWindow := func() {
		ensureUI().present()
	}

	startupHidden := hidden
	onActivate := func(gio.Application) {
		if startupHidden && t != nil {
			startupHidden = false
			return
		}
		startupHidden = false
		showWindow()
	}
	gapp.ConnectActivate(&onActivate)

	currentSettings := loadSettings()
	addToggleAction(gapp, "autostart", currentSettings.OpenOnStartup, func(enabled bool) (bool, error) {
		got, err := setAutostart(a.ctx, enabled)
		if err != nil {
			return got, err
		}
		currentSettings.OpenOnStartup = got
		if err := currentSettings.save(); err != nil {
			logf("autostart: save settings: %v", err)
		}
		return got, nil
	}, func(err error) {
		idle(func() { ensureUI().showError(err.Error()) })
	})

	addAction(gapp, "toggle-recording", func() { go a.toggle() })
	addAction(gapp, "show-sessions", func() {
		showWindow()
		ensureUI().stack.SetVisibleChildName("sessions")
	})
	addAction(gapp, "about", func() { showAbout(gapp) })
	addAction(gapp, "quit", func() {
		requestQuit(a, gapp, ensureUI())
	})

	gapp.SetAccelsForAction("app.toggle-recording", []string{"<Control>r"})
	gapp.SetAccelsForAction("app.quit", []string{"<Control>q"})

	var err error
	t, err = startTray(
		func() { idle(showWindow) },
		func() { go a.toggle() },
		func() { idle(func() { requestQuit(a, gapp, ensureUI()) }) },
	)
	if err != nil {
		log.Printf("tray icon unavailable: %v", err)
	} else {
		gapp.Hold()
	}

	// Keep the tray icon, label and elapsed time in sync without needing a
	// window to be open.
	trayTick := glib.SourceFunc(func(uintptr) bool {
		if t != nil {
			if rec, _, _ := a.state(); rec != nil {
				t.setRecording(true, formatClock(rec.elapsedMs()))
			} else {
				t.setRecording(false, "")
			}
		}
		return true
	})
	idleKeepMu.Lock()
	idleKeep = append(idleKeep, &trayTick)
	idleKeepMu.Unlock()
	// Add the timeout once the main loop runs.
	idle(func() { glib.TimeoutAdd(1000, &trayTick, 0) })

	// A SIGINT or SIGTERM cancels the app context. Save the recording and quit
	// instead of letting the process die with live recorder children.
	go func() {
		<-a.ctx.Done()
		idle(func() {
			a.shutdown()
			gapp.Quit()
		})
	}()

	// Our own flags are not GApplication options.
	code := gapp.Run(1, os.Args[:1])
	// The main loop is gone, so tear down the window by hand. This also stops
	// any playback child that outlived the window.
	destroyUI()
	if t != nil {
		t.Close()
		gapp.Release()
	}
	if code != 0 {
		os.Exit(int(code))
	}
}

// errInterrupted reports that a command stopped early because of a signal.
// Main turns it into exit code 130. Audio recorded so far is still saved.
var errInterrupted = errors.New("interrupted")

// Record captures both tracks for d and transcribes them without a UI.
func (a *App) Record(d time.Duration) error {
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
	interrupted := false
	select {
	case <-time.After(d):
	case <-a.ctx.Done():
		interrupted = true
		fmt.Fprintln(os.Stderr, "interrupted; saving what was recorded")
	}
	parts := r.stop(context.Background())

	if interrupted {
		// Archive the audio only. Transcription can be retried later.
		if err := finalizeAudio(context.Background(), s, parts, progress); err != nil {
			return err
		}
		s.setStatus(statusPending, "")
		fmt.Println(s.Dir)
		return errInterrupted
	}

	if err := finalizeSession(a.ctx, s, parts, m, progress); err != nil {
		return err
	}
	fmt.Println(s.Dir)
	return nil
}

// Transcribe re-runs the pipeline for an existing session directory.
func (a *App) Transcribe(dir string) error {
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

// requestQuit stops a live recording before quitting. The user chooses
// between saving the audio for later transcription and discarding it.
func requestQuit(a *App, gapp *adw.Application, u *ui) {
	rec, _, _ := a.state()
	if rec == nil {
		a.shutdown()
		gapp.Quit()
		return
	}

	dialog := adw.NewMessageDialog(&u.win.Window,
		"Recording in progress",
		"Closing Overheard will stop the recording. Save it to transcribe it later, or discard it.")
	dialog.AddResponse("cancel", "Cancel")
	dialog.AddResponse("save", "Save and Close")
	dialog.AddResponse("discard", "Discard Recording")
	dialog.SetResponseAppearance("save", adw.ResponseSuggestedValue)
	dialog.SetResponseAppearance("discard", adw.ResponseDestructiveValue)
	dialog.SetDefaultResponse("save")
	dialog.SetCloseResponse("cancel")
	dialog.SetModal(true)
	dialog.SetTransientFor(&u.win.Window)

	var onResponse func(adw.MessageDialog, string)
	onResponse = func(_ adw.MessageDialog, id string) {
		dialog.Close()
		switch id {
		case "save":
			a.shutdown()
			gapp.Quit()
		case "discard":
			a.discard()
			gapp.Quit()
		}
	}
	dialog.ConnectResponse(&onResponse)
	u.keep = append(u.keep, &onResponse, dialog)
	dialog.Present()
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

func progressPrinter(last *string) progressFunc {
	return func(frac float64, msg string) {
		if msg == "" || msg == *last {
			return
		}
		*last = msg
		fmt.Fprintf(os.Stderr, "[%3.0f%%] %s\n", frac*100, msg)
	}
}

var pipelineTools = []string{"parec", "pactl", "ffmpeg", "sherpa-onnx-offline"}

func checkPipelineTools() error {
	for _, tool := range pipelineTools {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("%s is not on PATH; run inside the project nix shell", tool)
		}
	}
	return nil
}

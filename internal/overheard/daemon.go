//go:build daemon

package overheard

import (
	"context"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// RunGUI is the daemon entry point for the daemon build. The hidden flag
// belonged to the old single-process UI and is ignored.
func RunGUI(sessionsDir, modelsDir string, hidden bool) {
	NewWithContext(context.Background(), sessionsDir, modelsDir).RunDaemon()
}

// RunDaemon owns recording, the tray icon and the D-Bus API. It never imports
// GTK, so its footprint is the recorder and a D-Bus connection.
func (a *App) RunDaemon() {
	for _, tool := range pipelineTools {
		if err := requireTool(tool); err != nil {
			log.Fatal(err)
		}
	}
	go a.recoverInterrupted()

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		log.Fatalf("connect to session bus: %v", err)
	}
	defer conn.Close()

	reply, err := conn.RequestName(daemonBusName, dbus.NameFlagDoNotQueue)
	if err != nil {
		log.Fatalf("own %s: %v", daemonBusName, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		log.Fatalf("another Overheard daemon already owns %s", daemonBusName)
	}

	var once sync.Once
	quit := make(chan struct{})
	stop := func() { once.Do(func() { close(quit) }) }

	srv := &rpcServer{app: a, quit: stop}
	if err := conn.Export(srv, daemonPath, daemonIface); err != nil {
		log.Fatalf("export daemon: %v", err)
	}

	tr := &trayRunner{
		app:    a,
		quit:   quit,
		onShow: showUI,
		onToggle: func() {
			go a.toggle()
		},
		onQuit: func() {
			a.shutdown()
			stop()
		},
	}
	tr.start()
	defer tr.close()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		a.shutdown()
		stop()
	}()

	<-quit
	a.shutdown()
	logf("daemon stopped")
}

// trayRetryEvery is how often a daemon without a tray item asks the bus
// again. Desktops that start their panel after session autostart need this,
// and tray-less desktops simply keep failing quietly. It is also the fallback
// check for a watcher that reloaded without us seeing the name change.
const trayRetryEvery = 10 * time.Second

// trayRunner owns the tray item for the daemon's lifetime. Registration can
// fail because the desktop has no StatusNotifier host yet, or the watcher can
// go away when the shell reloads its extensions on lock screen. The runner
// keeps the item exported and registers it again whenever the watcher returns.
type trayRunner struct {
	app      *App
	quit     <-chan struct{}
	onShow   func()
	onToggle func()
	onQuit   func()

	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func (r *trayRunner) start() {
	r.stop = make(chan struct{})
	r.done = make(chan struct{})
	go r.run()
}

// run owns the tray connection. The tray item is exported once and kept for
// the daemon lifetime; only the watcher registration is repeated.
func (r *trayRunner) run() {
	defer close(r.done)
	tick := time.NewTicker(trayRetryEvery)
	defer tick.Stop()

	var t *tray
	var watcherSignals <-chan *dbus.Signal
	registered := false
	loggedUnavailable := false

	logUnavailable := func(err error) {
		if loggedUnavailable {
			return
		}
		loggedUnavailable = true
		logf("tray icon unavailable: %v; retrying every %s", err, trayRetryEvery)
	}
	markDown := func() {
		registered = false
		r.app.trayUp.Store(false)
	}

	ensureTray := func() bool {
		if t != nil {
			return true
		}
		nt, err := newTray(r.onShow, r.onToggle, r.onQuit)
		if err != nil {
			logUnavailable(err)
			return false
		}
		t = nt
		if ch, err := watchWatcher(t.conn); err != nil {
			logf("tray: watch StatusNotifierWatcher: %v", err)
		} else {
			watcherSignals = ch
		}
		go trayTicker(t, r.app, r.quit)
		return true
	}
	register := func() {
		if !ensureTray() {
			return
		}
		if err := t.register(); err != nil {
			markDown()
			logUnavailable(err)
			return
		}
		if !registered {
			logf("tray icon registered")
		}
		registered = true
		loggedUnavailable = false
		r.app.trayUp.Store(true)
	}

	defer func() {
		if t != nil {
			t.Close()
		}
	}()

	register()
	for {
		select {
		case <-r.stop:
			return
		case sig, ok := <-watcherSignals:
			if !ok {
				watcherSignals = nil
				continue
			}
			if len(sig.Body) < 3 {
				continue
			}
			owner, _ := sig.Body[2].(string)
			if owner == "" {
				if registered {
					logf("tray: StatusNotifierWatcher disappeared")
				}
				markDown()
				continue
			}
			// A new watcher starts with an empty item list.
			markDown()
			register()
		case <-tick.C:
			if !registered {
				register()
				continue
			}
			watched, err := t.watched()
			if err != nil || !watched {
				if err != nil {
					logf("tray: watcher unavailable: %v", err)
				} else {
					logf("tray: indicator missing from watcher; re-registering")
				}
				markDown()
				register()
			}
		}
	}
}

func (r *trayRunner) close() {
	r.closeOnce.Do(func() {
		close(r.stop)
		<-r.done
	})
}

// watchWatcher reports when the StatusNotifierWatcher name changes owner, so
// a re-enabled extension or restarted panel gets the item registered again.
func watchWatcher(conn *dbus.Conn) (<-chan *dbus.Signal, error) {
	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchObjectPath("/org/freedesktop/DBus"),
		dbus.WithMatchArg(0, watcherBus),
	); err != nil {
		return nil, err
	}
	ch := make(chan *dbus.Signal, 8)
	conn.Signal(ch)
	return ch, nil
}

func trayTicker(t *tray, a *App, quit <-chan struct{}) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if st := a.Status(); st.Recording {
				t.setRecording(true, formatClock(st.ElapsedMs))
			} else {
				t.setRecording(false, "")
			}
		case <-quit:
			return
		}
	}
}

// showUI brings an existing GTK window forward over the GApplication D-Bus
// interface, or starts one when the app is not running.
func showUI() {
	if activateUI() {
		return
	}
	launchUI()
}

func activateUI() bool {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	defer conn.Close()
	var has bool
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, appID).Store(&has); err != nil || !has {
		return false
	}
	call := conn.Object(appID, applicationObjectPath(appID)).Call(
		"org.freedesktop.Application.Activate", 0, map[string]dbus.Variant{})
	if call.Err != nil {
		logf("tray: activate existing window: %v", call.Err)
		return false
	}
	logf("tray: activated existing window")
	return true
}

// launchUI starts the GTK process and reaps it so the daemon does not collect
// zombies. Failures are logged instead of disappearing into a detached child.
func launchUI() {
	path := uiBinaryPath()
	logf("tray: launching %s", path)
	cmd := exec.Command(path)
	if err := cmd.Start(); err != nil {
		logf("tray: launch ui: %v", err)
		return
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			logf("tray: ui process exited: %v", err)
		}
	}()
}

func uiBinaryPath() string {
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "overheard")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "overheard"
}

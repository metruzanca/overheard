//go:build daemon

package overheard

import (
	"context"
	"errors"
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
// and tray-less desktops simply keep failing quietly.
const trayRetryEvery = 10 * time.Second

// trayRunner owns the tray item for the daemon's lifetime. Registration can
// fail because the desktop has no StatusNotifier host yet, so it retries in
// the background instead of leaving the session without a tray icon.
type trayRunner struct {
	app      *App
	quit     <-chan struct{}
	onShow   func()
	onToggle func()
	onQuit   func()

	mu     sync.Mutex
	t      *tray
	closed bool
}

func (r *trayRunner) start() {
	if _, err := r.register(); err != nil {
		logf("tray icon unavailable: %v; retrying every %s", err, trayRetryEvery)
		go r.retry()
	}
}

func (r *trayRunner) retry() {
	tick := time.NewTicker(trayRetryEvery)
	defer tick.Stop()
	for {
		select {
		case <-r.quit:
			return
		case <-tick.C:
			if _, err := r.register(); err == nil {
				return
			}
		}
	}
}

func (r *trayRunner) register() (*tray, error) {
	t, err := startTray(r.onShow, r.onToggle, r.onQuit)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		t.Close()
		return nil, errors.New("tray already closed")
	}
	r.t = t
	r.mu.Unlock()

	r.app.trayUp.Store(true)
	logf("tray icon registered")
	go trayTicker(t, r.app, r.quit)
	return t, nil
}

func (r *trayRunner) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.t != nil {
		r.t.Close()
		r.t = nil
	}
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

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

	t, err := startTray(
		launchUI,
		func() { go a.toggle() },
		func() {
			a.shutdown()
			stop()
		},
	)
	if err != nil {
		log.Printf("tray icon unavailable: %v", err)
	} else {
		defer t.Close()
		go trayTicker(t, a, quit)
	}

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

// launchUI starts the GTK process. If one is already running, its
// GApplication activation brings the window forward and the new process exits.
func launchUI() {
	cmd := exec.Command(uiBinaryPath())
	if err := cmd.Start(); err != nil {
		logf("launch ui: %v", err)
	}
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

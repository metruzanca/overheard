//go:build daemon

package overheard

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type fakeWatcher struct {
	mu     sync.Mutex
	count  int
	change chan struct{}
}

func (w *fakeWatcher) RegisterStatusNotifierItem(string) *dbus.Error {
	w.mu.Lock()
	w.count++
	w.mu.Unlock()
	select {
	case w.change <- struct{}{}:
	default:
	}
	return nil
}

func (w *fakeWatcher) registrations() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.count
}

func (w *fakeWatcher) waitFor(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for w.registrations() < n {
		select {
		case <-w.change:
		case <-deadline:
			t.Fatalf("watcher got %d registrations, want at least %d", w.registrations(), n)
		}
	}
}

func waitTray(t *testing.T, app *App, want bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for app.Status().Tray != want {
		if time.Now().After(deadline) {
			t.Fatalf("tray status = %v, want %v", app.Status().Tray, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTrayWatcherRetryHelper(t *testing.T) {
	if os.Getenv("OVERHEARD_TRAY_TEST") != "1" {
		t.Skip("run by TestTrayWatcherRetry")
	}

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	watcher := &fakeWatcher{change: make(chan struct{}, 4)}
	if err := conn.Export(watcher, watcherPath, watcherInterface); err != nil {
		t.Fatal(err)
	}
	reply, err := conn.RequestName(watcherBus, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("own watcher: reply %v, err %v", reply, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := NewWithContext(ctx, t.TempDir(), t.TempDir())
	defer app.shutdown()

	quit := make(chan struct{})
	runner := &trayRunner{
		app:      app,
		quit:     quit,
		onShow:   func() {},
		onToggle: func() {},
		onQuit:   func() {},
	}
	runner.start()
	defer func() {
		close(quit)
		runner.close()
	}()

	watcher.waitFor(t, 1)
	waitTray(t, app, true)

	// Simulate a shell extension reload: the watcher name disappears and a
	// new watcher starts with an empty item list.
	if _, err := conn.ReleaseName(watcherBus); err != nil {
		t.Fatal(err)
	}
	waitTray(t, app, false)

	reply, err = conn.RequestName(watcherBus, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("own watcher again: reply %v, err %v", reply, err)
	}
	watcher.waitFor(t, 2)
	waitTray(t, app, true)
}

func TestTrayWatcherRetry(t *testing.T) {
	if os.Getenv("OVERHEARD_TRAY_TEST") == "1" {
		t.Skip("already inside the helper")
	}
	dbusRun, err := exec.LookPath("dbus-run-session")
	if err != nil {
		t.Skip("dbus-run-session is not installed")
	}
	cmd := exec.Command(dbusRun, "--", os.Args[0],
		"-test.run=^TestTrayWatcherRetryHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "OVERHEARD_TRAY_TEST=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out)
	}
}

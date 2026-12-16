//go:build linux

package overheard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParecCommandIsBoundToParent(t *testing.T) {
	cmd := parecCommand(context.Background(), audioDevice{Name: "mic.one"})
	if cmd.SysProcAttr == nil {
		t.Fatal("no SysProcAttr: recorder would survive a parent crash")
	}
	if !cmd.SysProcAttr.Setpgid {
		t.Error("Setpgid is off: stop could not kill the process group")
	}
	if cmd.SysProcAttr.Pdeathsig != syscall.SIGKILL {
		t.Errorf("Pdeathsig = %v, want SIGKILL", cmd.SysProcAttr.Pdeathsig)
	}
	if cmd.Cancel == nil {
		t.Error("no Cancel: cancelling the context would not stop the recorder")
	}
	args := cmd.Args
	for _, want := range []string{"parec", "mic.one", "s16le", "48000", "2", "--raw"} {
		if !contains(args, want) {
			t.Errorf("args %q missing %q", args, want)
		}
	}
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

func TestStopPartKillsProcessGroup(t *testing.T) {
	old := stopTimeout
	stopTimeout = 200 * time.Millisecond
	defer func() { stopTimeout = old }()

	s, err := createSession(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := newRecorder(s)
	r.ctx = context.Background()
	// A shell that ignores SIGTERM and keeps a child alive exercises both the
	// escalation to SIGKILL and the group kill.
	r.newPartCmd = func(ctx context.Context, dev audioDevice) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "sh", "-c", `trap "" TERM; sleep 60 & wait`)
		configureChild(cmd)
		cmd.Cancel = func() error { return signalChild(cmd, syscall.SIGTERM) }
		return cmd
	}
	r.newEncoderCmd = func(ctx context.Context, out string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", `cat > "$1"`, "sh", out)
	}
	if err := r.startPart("mic", audioDevice{Name: "fake"}); err != nil {
		t.Fatal(err)
	}
	p := r.current["mic"]
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		t.Fatal("part did not start")
	}
	pid := p.cmd.Process.Pid

	r.stopPart(p)

	select {
	case <-p.done:
	default:
		t.Fatal("part did not finish after stopPart")
	}
	deadline := time.Now().Add(time.Second)
	for processGroupAlive(pid) {
		if time.Now().After(deadline) {
			t.Errorf("process group %d still alive after stopPart", pid)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// processGroupAlive reports whether a live, non-zombie process still has pgid
// as its process group. An orphan killed by the group signal can stay a zombie
// briefly in CI, which is not an active process.
func processGroupAlive(pgid int) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		rest := string(data)
		if i := strings.LastIndexByte(rest, ')'); i >= 0 {
			rest = rest[i+1:]
		}
		fields := strings.Fields(rest)
		if len(fields) < 3 || fields[0] == "Z" {
			continue
		}
		if fields[2] == fmt.Sprint(pgid) {
			return true
		}
		_ = pid
	}
	return false
}

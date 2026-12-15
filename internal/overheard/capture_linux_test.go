//go:build linux

package overheard

import (
	"context"
	"os/exec"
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
	if err := syscall.Kill(-pid, 0); err == nil {
		t.Errorf("process group %d still alive after stopPart", pid)
	}
}

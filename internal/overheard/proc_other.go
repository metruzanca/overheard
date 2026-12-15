//go:build !linux

package overheard

import (
	"os/exec"
	"syscall"
)

// Overheard only ships for Linux, where parec and pactl come from PipeWire's
// PulseAudio compatibility layer. These stubs keep the package building for
// editors and static analysis on other platforms.

func configureChild(cmd *exec.Cmd) {}

func joinChildGroup(cmd *exec.Cmd, pgid int) {
	configureChild(cmd)
}

func signalChild(cmd *exec.Cmd, sig syscall.Signal) error {
	return cmd.Process.Signal(sig)
}

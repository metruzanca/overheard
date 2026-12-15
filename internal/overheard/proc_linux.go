//go:build linux

package overheard

import (
	"os/exec"
	"syscall"
)

// configureChild detaches the recorder into its own process group and asks the
// kernel to kill it when this process dies. The death signal is what stops a
// recorder from surviving a crash or a kill -9 of Overheard.
func configureChild(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}

// joinChildGroup places cmd in the process group led by pgid. The encoder in a
// capture part shares parec's group, so a stop or crash kills the whole
// pipeline together.
func joinChildGroup(cmd *exec.Cmd, pgid int) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = pgid
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}

// signalChild sends sig to the recorder's whole process group so no helper it
// spawned outlives the stop.
func signalChild(cmd *exec.Cmd, sig syscall.Signal) error {
	return syscall.Kill(-cmd.Process.Pid, sig)
}

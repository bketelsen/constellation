//go:build unix

package pluginhost

import (
	"os/exec"
	"syscall"
)

// startGroup starts the command as the leader of a new process group, so that
// what it starts can be stopped with it.
func startGroup(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd.Start()
}

func killGroup(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

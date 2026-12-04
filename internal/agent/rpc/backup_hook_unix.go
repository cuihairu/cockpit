//go:build unix

package rpc

import (
	"os/exec"
	"syscall"
)

// hookCmd builds the pre-hook command (unix: separate process group, timeout can reclaim the whole group, M3 D29)
func hookCmd(command string) *exec.Cmd {
	cmd := exec.Command("sh", "-c", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// killHookGroup kills the entire pre-hook process group (sh plus grandchildren like dump)
func killHookGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

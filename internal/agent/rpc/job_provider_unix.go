//go:build unix

package rpc

import (
	"context"
	"os/exec"
	"syscall"
)

// newJobCmd builds the unix-side execution command: sh -c with process-group isolation —
// by default CommandContext only kills the direct child (sh) on timeout; grandchildren spawned
// by sh keep running and hold the output pipe open to the end, so CombinedOutput cannot return in time.
// Setpgid makes sh the process-group leader and Cancel kills the whole group instead: grandchildren like sleep
// get SIGKILLed too, the pipe hits EOF immediately, and the timeout semantics become a real timeout.
func newJobCmd(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return cmd
}
//go:build windows

package rpc

import (
	"context"
	"os/exec"
)

// newJobCmd builds the windows-side execution command: cmd /C (no /bin/sh).
// Windows has no process-group SIGKILL semantics, so keep CommandContext's default of killing the direct process;
// cmd /C usually execs the target command directly, and timeout semantics are guaranteed by the parent chain.
func newJobCmd(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "cmd", "/C", command)
}
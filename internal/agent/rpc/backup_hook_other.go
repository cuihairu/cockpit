//go:build !unix

package rpc

import (
	"os/exec"
)

// hookCmd builds the pre-hook command (non-unix has no process-group semantics, pass-through;
// the backup capability only registers on linux, this file exists just so all platforms compile)
func hookCmd(command string) *exec.Cmd {
	return exec.Command("sh", "-c", command)
}

func killHookGroup(cmd *exec.Cmd) {
	// No process group: can only kill sh itself; grandchildren become orphans (capability not registered on non-unix, unreachable path)
	_ = cmd
}

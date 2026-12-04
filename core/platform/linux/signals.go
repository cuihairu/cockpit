//go:build linux

package linux

import (
	"os"
	"syscall"
)

// GracefulSignals graceful shutdown set: systemd stop sends SIGTERM; container or
// foreground Ctrl+C sends SIGINT -- both take startcmd's active stop path (exit code 0).
func GracefulSignals() []os.Signal {
	return []os.Signal{syscall.SIGTERM, os.Interrupt}
}

//go:build darwin

package darwin

import (
	"os"
	"syscall"
)

// GracefulSignals graceful shutdown set: launchd Stop sends SIGTERM (under
// KeepAlive a non-zero exit gets restarted, so active stop must exit 0); a
// foreground Ctrl+C sends SIGINT.
func GracefulSignals() []os.Signal {
	return []os.Signal{syscall.SIGTERM, os.Interrupt}
}

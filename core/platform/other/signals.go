//go:build !linux && !darwin && !windows

package other

import (
	"os"
	"syscall"
)

// GracefulSignals graceful shutdown set for the fallback platform: unix family
// convention (SIGTERM + SIGINT).
func GracefulSignals() []os.Signal {
	return []os.Signal{syscall.SIGTERM, os.Interrupt}
}

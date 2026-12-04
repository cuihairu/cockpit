//go:build windows

package windows

import "os"

// GracefulSignals graceful shutdown set: os.Interrupt only (console Ctrl+C).
// SCM Stop/Shutdown raise no signal; the svc handler closes the stop channel on
// control codes and takes RunService's active stop path (see internal/agent StartCmd.RunService).
func GracefulSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

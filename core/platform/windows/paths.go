//go:build windows

package windows

import (
	"os"
	"path/filepath"
)

// PathDirs Windows standard directory triple: service mode mounts under
// ProgramData (machine-level, service-account writable), split config/data/logs.
func PathDirs() (configDir, dataDir, logDir string) {
	base := filepath.Join(os.Getenv("ProgramData"), "cockpit-agent")
	return filepath.Join(base, "config"), filepath.Join(base, "data"), filepath.Join(base, "logs")
}

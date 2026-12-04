//go:build !linux && !darwin && !windows

package other

// PathDirs fallback platform directory triple: follows unix family convention
// (BSD and other bare-metal deployments share the linux directory semantics).
func PathDirs() (configDir, dataDir, logDir string) {
	return "/etc/cockpit-agent", "/var/lib/cockpit-agent", "/var/log/cockpit-agent"
}

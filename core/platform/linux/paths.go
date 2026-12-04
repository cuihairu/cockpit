//go:build linux

package linux

// PathDirs Linux standard directory triple: follows the existing install.sh family
// (unit ReadWritePaths already covers the /var/lib/cockpit-agent data face, env face
// lives in /etc/default/cockpit-agent). openwrt uses the linux package where /var is
// volatile -- ipk/procd data-dir placement deferred (contract declares only, consumers mkdir before writing).
func PathDirs() (configDir, dataDir, logDir string) {
	return "/etc/cockpit-agent", "/var/lib/cockpit-agent", "/var/log/cockpit-agent"
}

//go:build darwin

package darwin

import "os"

// PathDirs macOS standard directory triple: launchd user services use the
// ~/Library family (Application Support data face / Preferences config face /
// Logs face). Home lookup failure returns empty fields; callers must fall back.
func PathDirs() (configDir, dataDir, logDir string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", "", ""
	}
	return home + "/Library/Preferences/cockpit-agent",
		home + "/Library/Application Support/cockpit-agent",
		home + "/Library/Logs/cockpit-agent"
}

//go:build darwin

// Package darwin macOS platform adapter (agent-core 2): machine ID / paths /
// launchd service integration. Platform branching lives only in this directory.
package darwin

import (
	"os/exec"
	"regexp"
)

var uuidRe = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([^"]+)"`)

// Host macOS platform facts implementation.
type Host struct{}

// MachineID reads the IOPlatformUUID (hardware-level, bound to the board,
// survives OS reinstall). Returns an empty string on read failure.
func (Host) MachineID() string {
	out, err := exec.Command("ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return ""
	}
	m := uuidRe.FindSubmatch(out)
	if len(m) < 2 {
		return ""
	}
	return string(m[1])
}

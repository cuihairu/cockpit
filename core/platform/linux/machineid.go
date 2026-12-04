//go:build linux

// Package linux adapts the Linux platform (agent-core ②): machine identity, paths and
// systemd service integration. Platform branches live only in this directory.
package linux

import (
	"os"
	"strings"
)

// machineIDPath is the coverage injection point (same goos pattern as agent.go): the default production path,
// same-package tests inject a nonexistent/empty file path to cover error branches, deferring the restore around the injection.
var machineIDPath = "/etc/machine-id"

// Host is the Linux platform facts implementation.
type Host struct{}

// MachineID reads /etc/machine-id (systemd standard, generated on first boot, persists
// unchanged). Read failure returns an empty string; callers fall back to hostname+random.
func (Host) MachineID() string {
	b, err := os.ReadFile(machineIDPath)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return ""
	}
	return id
}

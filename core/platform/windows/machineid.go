//go:build windows

// Package windows adapts the Windows platform (agent-core ②): machine identity, paths and
// SCM service integration (see the batch table for the SCM full-chain adoption). Platform branches live only in this directory.
package windows

import (
	"golang.org/x/sys/windows/registry"
)

// Host is the Windows platform facts implementation.
type Host struct{}

// MachineID reads MachineGuid (HKLM\SOFTWARE\Microsoft\Cryptography, generated
// at OS install time, persists unchanged). Read failure returns an empty string.
func (Host) MachineID() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Cryptography`, registry.READ)
	if err != nil {
		return ""
	}
	defer k.Close()

	guid, _, err := k.GetStringValue("MachineGuid")
	if err != nil {
		return ""
	}
	return guid
}

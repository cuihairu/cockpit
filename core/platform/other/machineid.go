//go:build !linux && !darwin && !windows

// Package other fallback adapter for the remaining platforms (agent-core 2): platforms
// without a system-level machine ID always return empty; callers fall back to hostname+random (openwrt uses the linux package).
package other

// Host fallback platform facts implementation.
type Host struct{}

// MachineID returns an empty string on unsupported platforms.
func (Host) MachineID() string { return "" }

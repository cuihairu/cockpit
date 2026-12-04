// Package oob defines the unified capability model and Provider abstraction for Out-of-Band management.
// Design basis: docs/review/oob-management-2026-10-20.md (three-path unification + three-state separation).
// Boundary: this package only does model/registration/discovery aggregation; it contains no vendor protocol implementations (AMT/DASH/Redfish slices come next).
package oob

import "context"

// Capability is an OOB capability item on the unified operation surface.
type Capability string

const (
	// CapabilityPower remote power (on/off/reset/force-power-off).
	CapabilityPower Capability = "power"
	// CapabilityInventory hardware inventory query (read over the OOB channel).
	CapabilityInventory Capability = "inventory"
	// CapabilityBIOS BIOS-level remote management.
	CapabilityBIOS Capability = "bios"
	// CapabilityConsole OOB graphical KVM / serial console.
	CapabilityConsole Capability = "console"
	// CapabilityBoot boot media / boot order control.
	CapabilityBoot Capability = "boot"
	// CapabilityRecovery recovery after a crash (remote recovery/wipe).
	CapabilityRecovery Capability = "recovery"
)

// State is the three-state separation conclusion for one capability: hardware-supported ≠ enabled ≠ currently-reachable.
// The boolean is only a storage form; semantics must be produced by detection and verification, and must not be filled directly from vendor claims.
type State struct {
	Supported bool `json:"supported"` // firmware/hardware supported
	Enabled   bool `json:"enabled"`   // enabled (after BIOS/Provisioning)
	Reachable bool `json:"reachable"` // currently reachable (management engine online, network up)
}

// Usable is usable only when all three states are present.
func (s State) Usable() bool {
	return s.Supported && s.Enabled && s.Reachable
}

// rank gives the three states a total order for merge arbitration: usable > reachable-only > enabled-only > supported-only > none.
func (s State) rank() int {
	switch {
	case s.Usable():
		return 4
	case s.Reachable:
		return 3
	case s.Enabled:
		return 2
	case s.Supported:
		return 1
	default:
		return 0
	}
}

// DeviceInfo is the OOB device profile produced by one probe.
type DeviceInfo struct {
	// Architecture is detected decoupled from the CPU architecture (amd64/arm64, etc.); capabilities are not inferred from the architecture.
	Architecture string               `json:"architecture,omitempty"`
	Provider     string               `json:"provider"`
	Capabilities map[Capability]State `json:"capabilities"`
	// Discovered means this Provider's discovery protocol returned a definite discovery
	// response (e.g. WS-Management Identify succeeded and the product matched). On 401/403 the
	// endpoint is reachable but without credentials it yields an empty capability set and
	// Discovered=false: this is "reachable but undetermined", not discovered — the caller uses it to distinguish Present from Unknown and not treat 401/403 as Present.
	Discovered bool `json:"discovered,omitempty"`
}

// Target is the probe target (address + optional per-Provider location hints).
type Target struct {
	Address string            `json:"address"`
	Hints   map[string]string `json:"hints,omitempty"`
}

// Provider is the minimal common surface of one OOB path (AMT/DASH/Redfish/IP-KVM/OpenWrt each get one implementation).
// Probe only does discovery and status verification; other operations like power are extended in their own implementation slices, not preset in this package.
type Provider interface {
	Name() string
	Probe(ctx context.Context, target Target) (DeviceInfo, error)
}

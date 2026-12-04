// Package platform is the platform adaptation layer (agent-core ②): the only place GOOS branching is allowed
// (architecture doc §3). Concrete implementations live in the linux/windows/darwin/other subdirectories (all
// //go:build tagged), wired by compile-time imports in select_<goos>.go—GOOS decides which
// implementation is assembled, with zero runtime branching. Dependency direction is always package → platform.
package platform

import (
	"os"
	"sync"
)

// Host is the platform fact contract: machine identity/paths/signals/native service management. P4 lands MachineID,
// P7a completes Paths/Signals, P7b attaches Services (the SCM implementation is attached; launchd/systemd
// honest boundaries are documented in the method comments).
type Host interface {
	// MachineID is the system-level stable machine identity (systemd machine-id / Windows
	// MachineGuid / macOS IOPlatformUUID), unchanged across reboots; returns an empty string when unavailable,
	// and callers fall back to hostname+random.
	MachineID() string

	// Paths describes platform standard directory semantics (based on service form): config/data/log directories.
	// linux follows the existing install.sh family (/etc|/var/lib|/var/log/cockpit-agent,
	// ReadWritePaths already covers the data plane); windows attaches ProgramData; darwin attaches
	// ~/Library. Directories are not created automatically—consumers call MkdirAll as needed. When unavailable (e.g.
	// home lookup fails) empty string fields are returned, and callers provide their own fallback.
	Paths() Paths

	// Signals is the graceful-exit signal set: any signal triggers the active stop
	// path of flushing buffers/closing connections/exit code 0; crashes and hard kills exit non-zero and are
	// restarted by the platform supervisor (systemd Restart / SCM failure actions / launchd KeepAlive)
	// per its own config. windows only uses os.Interrupt—SCM Stop produces no signal (the svc handler goes
	// through the RunService stop channel), and console runs still need Ctrl+C for graceful stop.
	Signals() []os.Signal

	// Services is the platform native service-management attachment (P7b): windows returns the SCM implementation
	// (enumeration/five-verb idempotency/waiting in core/platform/windows). darwin is always nil—
	// launchd interaction at the leaf is launchctl argv + plist directory primitives, parsing stays in the business layer
	// to keep it testable on Linux CI, and launchctl verb semantics (bootout/kickstart) are not
	// isomorphic to the five SCM verbs, so this interface is not forced onto them; linux is always nil—systemd service management is
	// the systemctl argv business-plugin channel (Commander injection for testability), not a platform fact.
	// nil return = no native surface, callers fall back to their own channel (same nil-fallback semantics as Current()).
	Services() ServiceManager
}

// Paths is the platform standard directory triple.
type Paths struct {
	ConfigDir string // config (directory holding env file/config file)
	DataDir   string // runtime data (state/cache/traces)
	LogDir    string // logs (on-disk surface when not managed by systemd/launchd)
}

var (
	mu      sync.RWMutex
	current Host
)

// Register registers the platform implementation (only triggered by init assembly in select_<goos>.go; business code
// must not call it).
func Register(h Host) {
	mu.Lock()
	defer mu.Unlock()
	current = h
}

// Current returns the current platform implementation. The four mutually exclusive select_* files cover all GOOS values, so production is always non-nil;
// nil fallback is handled by callers (same empty-string semantics as machineID).
func Current() Host {
	mu.RLock()
	defer mu.RUnlock()
	return current
}

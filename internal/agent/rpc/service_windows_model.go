package rpc

import (
	"fmt"
	"regexp"
	"strings"
)

// ============ Windows SCM service model (no build tag, testable cross-platform) ============
//
// service-design.md D9: Windows services share the ServiceUnit observation model with systemd;
// this file holds the SCM DTO and mapping/validation pure functions (testable on Linux CI); real collection in
// service_windows_scm.go (//go:build windows), compiled as stub on non-Windows.

// WinService is one service observation from the SCM collection layer (stringified; mapping functions are enum-agnostic)
type WinService struct {
	Name        string // SCM service name (operations always use it, e.g. wuauserv)
	DisplayName string // display name (→ ServiceUnit.Description)
	Status      string // SCM status verbatim: Running / Stopped / Start Pending / ...
	StartType   string // Automatic / Automatic (Delayed) / Manual / Disabled
}

// windowsServiceActions Windows backend verb whitelist (no reload, D9.3)
var windowsServiceActions = map[string]bool{
	"start": true, "stop": true, "restart": true,
	"enable": true, "disable": true,
}

// windowsServiceNameRe SCM registry key name character set; `.` `..` are legal in the regex but semantically
// are directory references, explicitly rejected by validateWindowsServiceUnit (D9.4)
var windowsServiceNameRe = regexp.MustCompile(`^[A-Za-z0-9_.\- ]{1,256}$`)

// validateWindowsServiceUnit Windows backend unit name and action validation (separate from the systemd-side
// validateServiceUnit: service names have no .service suffix, and the character set includes spaces)
func validateWindowsServiceUnit(name, action string) error {
	if !windowsServiceNameRe.MatchString(name) || name == "." || name == ".." {
		return fmt.Errorf("invalid windows service name %q", name)
	}
	if !windowsServiceActions[action] {
		return fmt.Errorf("unsupported action %q (allowed: start stop restart enable disable)", action)
	}
	return nil
}

// windowsStatusToActiveState maps SCM status → ServiceUnit run state (D9.3).
// paused is Windows-specific semantics and is not twisted into active; the frontend shows unknown values as a gray badge
func windowsStatusToActiveState(status string) (activeState, subState string) {
	switch status {
	case "Running":
		return "active", "running"
	case "Stopped":
		return "inactive", "stopped"
	case "Start Pending":
		return "activating", "start_pending"
	case "Continue Pending":
		return "activating", "continue_pending"
	case "Stop Pending":
		return "deactivating", "stop_pending"
	case "Paused":
		return "paused", "paused"
	case "Pause Pending":
		return "paused", "pause_pending"
	default:
		return "unknown", strings.ToLower(strings.ReplaceAll(status, " ", "_"))
	}
}

// startTypeToUnitFileState maps SCM StartType → autostart state (D9.3):
// the frontend only uses the enabled/disabled states; Manual and Disabled both count as "manual"
func startTypeToUnitFileState(startType string) string {
	switch startType {
	case "Automatic", "Automatic (Delayed)":
		return "enabled"
	case "Manual", "Disabled":
		return "disabled"
	default:
		return "unknown"
	}
}

// winServiceToUnit maps SCM DTO → unified ServiceUnit (D9.1 mapping table):
// Windows services are always registered in SCM, so LoadState is always loaded; no vendor preset concept
func winServiceToUnit(w WinService) ServiceUnit {
	active, sub := windowsStatusToActiveState(w.Status)
	return ServiceUnit{
		Name:          w.Name,
		Description:   w.DisplayName,
		LoadState:     "loaded",
		ActiveState:   active,
		SubState:      sub,
		UnitFileState: startTypeToUnitFileState(w.StartType),
	}
}

package rpc

import (
	"fmt"
	"sort"

	"github.com/cuihairu/cockpit/core/platform"
)

// ============ Windows SCM service management Provider (service-design.md D9) ============
//
// SCM native interaction goes through the Host service hookup (P7b): platform.Current().Services() on
// windows returns the SCM implementation (svc/mgr enumeration/idempotence/waiting in core/platform/windows),
// always nil on other GOOS. This file therefore has no build tag and is fully testable on Linux CI (the former
// non-Windows stub is retired — the defense semantics are carried by the nil-hookup path, error text unchanged). Actions are limited to a
// 5-verb whitelist (reload unsupported); mapping/validation pure functions are in service_windows_model.go
// (no build tag, testable on Linux CI).

// serviceWindowsMgr is the service management plane accessor (test injection point; production always goes through the Host hookup)
var serviceWindowsMgr = func() platform.ServiceManager { return platform.Current().Services() }

// WindowsServiceProvider is the Windows SCM service management Provider
type WindowsServiceProvider struct{}

func NewWindowsServiceProvider() *WindowsServiceProvider { return &WindowsServiceProvider{} }

func (p *WindowsServiceProvider) Type() string { return "service" }

func (p *WindowsServiceProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "list":
		return p.List()
	case "status":
		return p.Status()
	case "action":
		return p.DoAction(paramString(params, "name"), paramString(params, "action"))
	default:
		return nil, fmt.Errorf("unknown service action: %s", action)
	}
}

// listWinServices maps hooked entity observations → rpc collection DTO (string-convention fields copied one by one)
func listWinServices() ([]WinService, error) {
	mgr := serviceWindowsMgr()
	if mgr == nil {
		return nil, fmt.Errorf("windows-scm service backend requires a windows agent build")
	}
	svcs, err := mgr.List()
	if err != nil {
		return nil, err
	}
	units := make([]WinService, 0, len(svcs))
	for _, s := range svcs {
		units = append(units, WinService{
			Name:        s.Name,
			DisplayName: s.DisplayName,
			Status:      s.Status,
			StartType:   s.StartType,
		})
	}
	return units, nil
}

// List enumerates all services and maps them to the unified ServiceUnit
func (p *WindowsServiceProvider) List() (interface{}, error) {
	units, err := listWinServices()
	if err != nil {
		return nil, err
	}
	out := make([]ServiceUnit, 0, len(units))
	for _, w := range units {
		out = append(out, winServiceToUnit(w))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return map[string]interface{}{"services": out}, nil
}

// Status overview: SCM has no systemd global state concept, systemState is always unknown (D9.6,
// the frontend hides this item for windows-scm hosts); failed is always 0 to align with the systemd-side field
func (p *WindowsServiceProvider) Status() (interface{}, error) {
	units, err := listWinServices()
	if err != nil {
		return nil, err
	}
	enabled, active := 0, 0
	for _, w := range units {
		if startTypeToUnitFileState(w.StartType) == "enabled" {
			enabled++
		}
		if state, _ := windowsStatusToActiveState(w.Status); state == "active" || state == "paused" {
			active++
		}
	}
	return map[string]interface{}{
		"systemState": "unknown",
		"total":       len(units),
		"active":      active,
		"failed":      0,
		"enabled":     enabled,
	}, nil
}

// DoAction runs the hooked action after validation (idempotence/waiting semantics in the core/platform/windows SCM layer)
func (p *WindowsServiceProvider) DoAction(name, action string) (interface{}, error) {
	// The verb whitelist (including the reload rejection) lives in validateWindowsServiceUnit; not repeated here
	if err := validateWindowsServiceUnit(name, action); err != nil {
		return nil, err
	}
	mgr := serviceWindowsMgr()
	if mgr == nil {
		return nil, fmt.Errorf("windows-scm service backend requires a windows agent build")
	}
	if err := mgr.Action(name, action, serviceActionTimeout); err != nil {
		return nil, err
	}
	return map[string]interface{}{"name": name, "action": action}, nil
}

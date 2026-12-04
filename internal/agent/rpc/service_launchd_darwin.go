//go:build darwin

package rpc

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/cuihairu/cockpit/core/platform/darwin"
)

// ============ macOS launchd service management Provider (service-design.md D10) ============
//
// launchctl argv direct invocation and LaunchDaemons directory reading live in core/platform/darwin; this
// file only does action dispatch, plist / launchctl list output parsing, and ServiceUnit observation mapping
// (pure functions in service_launchd_model.go, no build tag, testable on Linux CI). Only
// system-domain LaunchDaemons are managed; launchctl modern verbs perform actions (bootout = stop,
// kickstart -k = restart, enable/disable write the disabled DB).

// LaunchdServiceProvider is the launchd service management Provider
type LaunchdServiceProvider struct{}

func NewLaunchdServiceProvider() *LaunchdServiceProvider {
	return &LaunchdServiceProvider{}
}

func (p *LaunchdServiceProvider) Type() string { return "service" }

func (p *LaunchdServiceProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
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

// scanPlistDaemons reads the platform-layer enumeration + lightweight plist parsing: a per-file parse
// failure is skipped (log); plists with no Label cannot be operated and are skipped
func (p *LaunchdServiceProvider) scanPlistDaemons() []LaunchdService {
	var out []LaunchdService
	for _, pl := range darwin.DaemonPlists() {
		svc, err := parsePlistDaemon(pl.Data)
		if err != nil {
			log.Printf("launchd scan: parse %s: %v", pl.Path, err)
			continue
		}
		if svc.Label == "" {
			continue // plist without a Label cannot be operated; skip
		}
		svc.Path = pl.Path
		out = append(out, svc)
	}
	return out
}

// List observation: launchctl list (runtime state) + LaunchDaemons directory scan (installed items +
// RunAtLoad/Disabled) merged by Label; entries appearing only in launchctl list are launchd
// built-in services (no plist), kept as-is with Path left empty
func (p *LaunchdServiceProvider) List() (interface{}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), serviceActionTimeout)
	defer cancel()
	out, stderr, err := darwin.Run(ctx, "list")
	if err != nil {
		return nil, fmt.Errorf("launchctl list: %s", commandErrSummary(stderr, err))
	}
	runtimes := parseLaunchctlList(string(out))

	plists := p.scanPlistDaemons()
	units := make([]ServiceUnit, 0, len(plists)+len(runtimes))
	seen := map[string]bool{}
	for _, svc := range plists {
		rt := runtimes[svc.Label]
		units = append(units, launchdToUnit(svc, &rt))
		seen[svc.Label] = true
	}
	for label, rt := range runtimes {
		if seen[label] {
			continue
		}
		units = append(units, launchdToUnit(LaunchdService{Label: label}, &rt))
	}
	sort.Slice(units, func(i, j int) bool { return units[i].Name < units[j].Name })
	return map[string]interface{}{"services": units}, nil
}

// Status overview: launchd has no global state concept (PID 1 is always present), systemState is always unknown
// (D10.5, the frontend hides this item by backend); only counts are provided
func (p *LaunchdServiceProvider) Status() (interface{}, error) {
	listRaw, err := p.List()
	if err != nil {
		return nil, err
	}
	units := listRaw.(map[string]interface{})["services"].([]ServiceUnit)
	active, failed, enabled := 0, 0, 0
	for _, u := range units {
		switch u.ActiveState {
		case "active":
			active++
		case "failed":
			failed++
		}
		if u.UnitFileState == "enabled" {
			enabled++
		}
	}
	return map[string]interface{}{
		"systemState": "unknown",
		"total":       len(units),
		"active":      active,
		"failed":      failed,
		"enabled":     enabled,
	}, nil
}

// DoAction runs a launchctl verb (argv direct call after whitelist validation, system-domain service target)
func (p *LaunchdServiceProvider) DoAction(name, action string) (interface{}, error) {
	if err := validateLaunchdUnit(name, action); err != nil {
		return nil, err
	}
	if action == "reload" {
		return nil, fmt.Errorf("reload is not supported on launchd backend")
	}
	target := "system/" + name
	ctx, cancel := context.WithTimeout(context.Background(), serviceActionTimeout)
	defer cancel()

	runLaunch := func(args ...string) error {
		_, stderr, err := darwin.Run(ctx, args...)
		if err != nil {
			return fmt.Errorf("launchctl %s: %s", strings.Join(args, " "), commandErrSummary(stderr, err))
		}
		return nil
	}

	switch action {
	case "start":
		// kickstart only works on loaded services; a bootout-ed service falls back to bootstrap via plist (D10.3)
		if err := runLaunch("kickstart", target); err != nil {
			plist, findErr := p.findLaunchdPlist(name)
			if findErr != nil {
				return nil, err // keep the original kickstart error
			}
			if err := runLaunch("bootstrap", "system", plist); err != nil {
				return nil, err
			}
		}
	case "stop":
		if err := runLaunch("bootout", target); err != nil {
			return nil, err
		}
	case "restart":
		if err := runLaunch("kickstart", "-k", target); err != nil {
			return nil, err
		}
	case "enable":
		if err := runLaunch("enable", target); err != nil {
			return nil, err
		}
	case "disable":
		if err := runLaunch("disable", target); err != nil {
			return nil, err
		}
	}
	return map[string]interface{}{"name": name, "action": action}, nil
}

// findLaunchdPlist reverse-looks-up the plist path by Label (used by start's bootstrap fallback)
func (p *LaunchdServiceProvider) findLaunchdPlist(label string) (string, error) {
	for _, svc := range p.scanPlistDaemons() {
		if svc.Label == label && svc.Path != "" {
			return svc.Path, nil
		}
	}
	return "", fmt.Errorf("no plist found for label %s", label)
}

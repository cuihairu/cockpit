package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// ============ Overlay M3: network join/leave + daemon service management ============
//
// Standalone deployment route (overlay-design.md M3, D21-D27): daemons belong to systemd,
// the agent only manages and never hosts -- this file is only a caller of CLI/systemctl and a reader of state,
// it never spawns/hosts any daemon process. Command argv passes straight through without a shell (D10 discipline),
// write operations are validated on both ends (the server blocks first, then here again, D23).

const (
	// overlayJoinTimeout per-command timeout for join/leave/systemctl (D23/D27)
	overlayJoinTimeout = 5 * time.Second
)

// overlayZTNetIDRe ZeroTier network ID: 16 hex digits (same rule as the server side, D23)
var overlayZTNetIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// overlayTailnetNameRe Tailscale tailnet name: `-` or a full tailnet DNS suffix
// (>= 2 labels, lowercase alphanumerics, dots/hyphens, each label starting with a letter or digit).
// Anchored as a whole -- if the alternation branches are not wrapped as one group, the latter half of `^-|xxx` degrades into an unanchored
// substring match and any string containing a valid domain name could slip past validation. Same rule on the server side (D24/D29)
var overlayTailnetNameRe = regexp.MustCompile(`^(-|[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+)$`)

// overlayDaemonUnit tool -> systemd unit-name hard whitelist (D27).
// Only these two units are allowed: the overlay page must never become a door to touching arbitrary systemd units
// (the generic service provider belongs to the /services page, a different permission resource).
var overlayDaemonUnit = map[string]string{
	"zerotier":  "zerotier-one.service",
	"tailscale": "tailscaled.service",
}

// overlayServiceActions systemctl verb whitelist (D27)
var overlayServiceActions = map[string]bool{
	"start": true, "stop": true, "enable": true, "disable": true,
}

// overlayDetectSystemd platform systemd probe (the var is only for test injection, same precedent as the
// bin names above -- CI containers lack /run/systemd/system, so the systemd branches of daemon/service
// must be assertable without a real machine)
var overlayDetectSystemd = DetectSystemd

// overlayStatusSnapshot fetch point that returns a snapshot after a successful join/leave (the var is only for
// test injection, same precedent as overlayDetectSystemd -- Status is fully degrade-by-design and never returns
// errors, the refresh-failure branch below is a defensive fallback that only a stub injection can cover)
var overlayStatusSnapshot = func(p *OverlayProvider) (interface{}, error) { return p.Status() }

// SetOverlayIdentityFn injects the extractor used to refresh identity after a successful join/leave
// (D26; detector.OverlayIdentity is injected in providers.go). When not injected the
// response carries no identity key -- the server skips the registry update, all other semantics unchanged.
func (p *OverlayProvider) SetOverlayIdentityFn(fn func() map[string]interface{}) {
	p.identityFn = fn
}

// Join joins a network: zerotier-cli join <16hex> / tailscale up (D23/D24)
func (p *OverlayProvider) Join(tool, netID string) (interface{}, error) {
	return p.changeNetwork("join", tool, netID)
}

// Leave leaves a network: zerotier-cli leave <16hex> / tailscale down (D23/D24)
func (p *OverlayProvider) Leave(tool, netID string) (interface{}, error) {
	return p.changeNetwork("leave", tool, netID)
}

// changeNetwork the shared join/leave flow: validate -> execute -> return the latest snapshot + identity.
// On failure no snapshot is fetched (the command did not even succeed, a snapshot would only mask the error);
// on success the snapshot comes back so the frontend avoids a second request (D26).
func (p *OverlayProvider) changeNetwork(verb, tool, netID string) (interface{}, error) {
	switch tool {
	case "zerotier":
		if !overlayZTNetIDRe.MatchString(netID) {
			return nil, fmt.Errorf("invalid zerotier network id %q (expect 16 hex)", netID)
		}
		out, stderr, err := p.overlayRun(overlayZTCliBin, verb, netID)
		if err != nil {
			return nil, fmt.Errorf("zerotier-cli %s %s: %s", verb, netID, commandErrSummary(stderr, err))
		}
		// zerotier-cli response codes: 200 success; 101 = already in the network (on the leave side it is 101 not
		// joined); both are semantically idempotent success, not treated as failure (D23)
		if code := strings.TrimSpace(string(out)); !strings.HasPrefix(code, "200") && !strings.HasPrefix(code, "101") {
			return nil, fmt.Errorf("zerotier-cli %s %s: unexpected response %q", verb, netID, clipLine(code, 120))
		}
	case "tailscale":
		if !overlayTailnetNameRe.MatchString(netID) {
			return nil, fmt.Errorf("invalid tailnet name %q", netID)
		}
		if verb == "leave" {
			// down: disconnects but keeps the login state, a later join can come back; never use logout
			// (it clears credentials -> interactive re-authentication, doubly destructive, D24)
			if _, stderr, err := p.overlayRun(overlayTailscaleBin, "down"); err != nil {
				return nil, fmt.Errorf("tailscale down: %s", commandErrSummary(stderr, err))
			}
		} else {
			// up when not logged in is an interactive auth flow (prints the auth URL and waits for a browser),
			// non-interactive execution always hangs -- check BackendState first, reject with guidance when not logged in (D24)
			state, dnsName, err := p.tailscaleBackend()
			if err != nil {
				return nil, err
			}
			if state != "Running" {
				return nil, fmt.Errorf("tailscale not logged in (state %s)；请先在该机执行 tailscale up 完成登录后再来面板管理", state)
			}
			if netID != "-" {
				if got := tailnetFromDNSName(dnsName); got != "" && !strings.EqualFold(got, netID) {
					return nil, fmt.Errorf("tailnet mismatch: device belongs to %q, not %q", got, netID)
				}
			}
			if _, stderr, err := p.overlayRun(overlayTailscaleBin, "up"); err != nil {
				return nil, fmt.Errorf("tailscale up: %s", commandErrSummary(stderr, err))
			}
		}
	default:
		// wireguard/frp have no join/leave semantics (D25), unknown tools are rejected the same way
		return nil, fmt.Errorf("tool %s does not support join/leave (supported: zerotier, tailscale)", tool)
	}

	result, err := overlayStatusSnapshot(p)
	if err != nil {
		return nil, fmt.Errorf("command succeeded but status refresh failed: %w", err)
	}
	data := map[string]interface{}{"status": result}
	if p.identityFn != nil {
		if id := p.identityFn(); id != nil {
			data["identity"] = id
		}
	}
	return data, nil
}

// tailscaleBackend reads BackendState and Self.DNSName (pre-join validation, D24).
// A failing status command is reported as-is -- if the pre-check fails, join simply cannot proceed; no re-wrapping needed.
func (p *OverlayProvider) tailscaleBackend() (state, dnsName string, err error) {
	out, stderr, err := p.overlayRun(overlayTailscaleBin, "status", "--json")
	if err != nil {
		return "", "", fmt.Errorf("tailscale status: %s", commandErrSummary(stderr, err))
	}
	var st struct {
		BackendState string `json:"BackendState"`
		Self         *struct {
			DNSName string `json:"DNSName"`
		} `json:"Self"`
	}
	if err := json.Unmarshal(clipOutput(out), &st); err != nil {
		return "", "", fmt.Errorf("invalid tailscale status json: %w", err)
	}
	if st.Self != nil {
		dnsName = st.Self.DNSName
	}
	return st.BackendState, dnsName, nil
}

// tailnetFromDNSName extracts the tailnet DNS suffix from "host.tailnet-name.ts.net."
// (drops the leading hostname segment, leaving "tailnet-name.ts.net", which is Tailscale's
// tailnet identifier form, same convention as the join input networkId). Fewer than 3 labels
// (hostname + >= 2 suffix segments cannot even be assembled) returns an empty string -- callers skip the consistency
// comparison on that (the DNSName shape of legacy/self-hosted coordination servers is not guaranteed; better not to compare than to wrongly kill).
func tailnetFromDNSName(dnsName string) string {
	dnsName = strings.TrimSuffix(dnsName, ".")
	parts := strings.Split(dnsName, ".")
	if len(parts) < 3 {
		return ""
	}
	return strings.Join(parts[1:], ".")
}

// Daemon reads each tool's daemon/service state (D27): CLI presence + version + systemd
// unit existence and running state. On non-systemd platforms the unit fields are absent (degradation, not an error).
func (p *OverlayProvider) Daemon() (interface{}, error) {
	return map[string]interface{}{"tools": []map[string]interface{}{
		p.daemonZeroTier(),
		p.daemonTailscale(),
	}}, nil
}

func (p *OverlayProvider) daemonZeroTier() map[string]interface{} {
	m := p.daemonBase("zerotier", overlayZTCliBin, overlayZTDaemonBin)
	if m["installed"] == true {
		if out, _, err := p.overlayRun(overlayZTCliBin, "--version"); err == nil {
			if v := firstLine(out); v != "" {
				m["version"] = v
			}
		}
	}
	return m
}

func (p *OverlayProvider) daemonTailscale() map[string]interface{} {
	m := p.daemonBase("tailscale", overlayTailscaleBin, overlayTSDaemonBin)
	if m["installed"] == true {
		if out, _, err := p.overlayRun(overlayTailscaleBin, "version"); err == nil {
			if v := firstLine(out); v != "" {
				m["version"] = v
			}
		}
	}
	return m
}

// daemonBase install state + systemd unit state + missing-install guidance. installed only checks the CLI
// (the daemon binary ships in the same package, no independent probe value -- e.g. tailscale/tailscaled
// are two paths but one package, zerotier-cli and zerotier-one are the same package).
func (p *OverlayProvider) daemonBase(tool, cliBin, daemonBin string) map[string]interface{} {
	m := map[string]interface{}{"tool": tool, "installed": false}
	if _, err := exec.LookPath(cliBin); err != nil {
		if _, dErr := exec.LookPath(daemonBin); dErr != nil {
			m["missingGuide"] = overlayInstallGuide(tool)
			return m
		}
	}
	m["installed"] = true
	if !overlayDetectSystemd() {
		return m
	}
	unit := overlayDaemonUnit[tool]
	// is-enabled exits 1 for a nonexistent unit; check existence with cat first, then take both states
	if _, _, err := p.overlayRun("systemctl", "cat", unit); err == nil {
		m["unitExists"] = true
		m["active"] = p.systemdFlag("is-active", unit)
		m["enabled"] = p.systemdFlag("is-enabled", unit)
	} else {
		m["unitExists"] = false
	}
	return m
}

// systemdFlag is-active/is-enabled exit code 0 = true (inactive/disabled/
// static all exit non-zero, semantically false, output does not participate in the decision)
func (p *OverlayProvider) systemdFlag(verb, unit string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), overlayJoinTimeout)
	defer cancel()
	_, _, err := p.run(ctx, "systemctl", verb, unit)
	return err == nil
}

// Service start/stop/enable management (D27): tool -> unit-name hard whitelist + verb whitelist,
// argv passed straight to systemctl.
func (p *OverlayProvider) Service(tool, action string) (interface{}, error) {
	unit, ok := overlayDaemonUnit[tool]
	if !ok {
		return nil, fmt.Errorf("tool %q has no manageable overlay daemon unit (supported: zerotier, tailscale)", tool)
	}
	if !overlayServiceActions[action] {
		return nil, fmt.Errorf("unsupported service action %q (allowed: start stop enable disable)", action)
	}
	if !overlayDetectSystemd() {
		return nil, fmt.Errorf("systemd not available on this platform")
	}
	if _, _, err := p.overlayRun("systemctl", "cat", unit); err != nil {
		return nil, fmt.Errorf("unit %s is not installed; install the %s package first", unit, tool)
	}
	if _, stderr, err := p.overlayRun("systemctl", action, unit); err != nil {
		return nil, fmt.Errorf("systemctl %s %s: %s", action, unit, commandErrSummary(stderr, err))
	}
	return map[string]interface{}{"tool": tool, "unit": unit, "action": action}, nil
}

// overlayInstallGuide missing-install guidance text (static strings, no probing executed -- agent
// package managers vary in shape, the panel only hints at install paths)
func overlayInstallGuide(tool string) string {
	switch tool {
	case "zerotier":
		return "未检测到 zerotier-cli。安装：curl -s https://install.zerotier.com | sudo bash（或发行版包 zerotier-one）"
	case "tailscale":
		return "未检测到 tailscale CLI。安装：curl -fsSL https://tailscale.com/install.sh | sh（或发行版包 tailscale）"
	}
	return ""
}

// overlayRun command execution for join/leave/service: argv passed straight through (D10), separate short timeout.
// Uses the same Commander injection point as read observation -- a test injects a fake executor and can assert argv.
func (p *OverlayProvider) overlayRun(name string, args ...string) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), overlayJoinTimeout)
	defer cancel()
	return p.run(ctx, name, args...)
}

// firstLine first line of the output (after TrimSpace), returns "" when all blank
func firstLine(out []byte) string {
	s := strings.TrimSpace(string(out))
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// clipLine truncates to a short summary (for error text, avoids stuffing the whole response into the error message)
func clipLine(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

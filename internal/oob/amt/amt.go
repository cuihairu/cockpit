// Package amt implements the Intel AMT discovery line of the OOB unified Provider (vPro terminals,
// docs/review/oob-management-2026-10-20.md landing tracker, P0 item 3).
//
// Scope of this file: **WS-Management Identify unauthenticated discovery** only (via internal/oob/wsman,
// shared with the DASH line, same source) — Identify only proves that the "AMT firmware network stack is present and currently reachable";
// enabled state (Provisioning) and per-capability surface (power/KVM/SOL, requiring authenticated wsman calls into
// AMT_GeneralSettings and other CIM classes) ship with the credentials piece via vault; any extra capability
// reported here would be guessing (review red line: three-state values are produced by detection, never guessed).
package amt

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/cuihairu/cockpit/internal/oob"
	"github.com/cuihairu/cockpit/internal/oob/wsman"
)

// Name is this Provider's name in the registry.
const Name = "amt"

// DefaultPort is the AMT plaintext wsman port (16993/TLS ships with the credentials piece, off by default, not guessed).
const DefaultPort = "16992"

// Options holds detector configuration.
type Options struct {
	// Wsman can inject the shared Identify client config (tests / multiple Providers).
	Wsman wsman.Options
}

// Provider is the AMT discovery line.
type Provider struct {
	wsman *wsman.Client
}

// New constructs the AMT Provider.
func New(opts Options) *Provider {
	return &Provider{wsman: wsman.New(opts.Wsman)}
}

// Name implements oob.Provider.
func (p *Provider) Name() string { return Name }

// isAMT reports whether the Identify response is Intel AMT: official firmware returns
// "Intel(r) Active Management Technology" (older firmware "Intel AMT").
func isAMT(r wsman.IdentifyResponse) bool {
	n := strings.ToLower(r.ProductName)
	return strings.Contains(n, "active management technology") || strings.Contains(n, "intel amt")
}

// Probe performs an AMT Identify discovery against the target:
//   - transport failure / non-wsman endpoint → error (not AMT or unreachable);
//   - 401/403 → endpoint present but no credentials, same policy as redfish: empty capability set recorded as-is, not an error;
//   - wsman endpoint but product is not AMT (DASH/generic WBEM) → error to refuse misidentification (the ops surface would pick the wrong protocol).
func (p *Provider) Probe(ctx context.Context, target oob.Target) (oob.DeviceInfo, error) {
	info := oob.DeviceInfo{Provider: Name, Capabilities: map[oob.Capability]oob.State{}}

	resp, status, err := p.wsman.Identify(ctx, normalizeBase(target.Address))
	if err != nil {
		if status == 401 || status == 403 {
			return info, nil // endpoint reachable, credentials not wired: if it cannot be judged, do not judge
		}
		if status != 0 {
			return oob.DeviceInfo{}, fmt.Errorf("amt: %w", err)
		}
		return oob.DeviceInfo{}, fmt.Errorf("amt: %w", err)
	}
	if !isAMT(resp) {
		return oob.DeviceInfo{}, fmt.Errorf("amt: wsman endpoint is not AMT (product %q)", resp.ProductName)
	}
	info.Discovered = true
	return info, nil
}

// normalizeBase completes the probe base address: no scheme defaults to http (16993/TLS with the credentials piece);
// no port defaults to :16992; trailing slashes are stripped. Addresses that already carry a scheme keep everything except the trailing slash.
func normalizeBase(addr string) string {
	out := strings.TrimRight(addr, "/")
	if !strings.Contains(out, "://") {
		if _, _, err := net.SplitHostPort(out); err != nil {
			out += ":" + DefaultPort
		}
		out = "http://" + out
	}
	return out
}

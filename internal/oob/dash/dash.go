// Package dash implements the AMD DASH discovery line of the OOB unified Provider (Ryzen PRO terminals,
// docs/review/oob-management-2026-10-20.md landing tracker, P0 item 4).
//
// Scope of this file: **WS-Management Identify unauthenticated discovery** only (via internal/oob/wsman,
// shared with the AMT line, same source) — Identify only proves that the "DASH firmware network stack is present and currently reachable";
// enabled state and per-capability surface (power/console/KVM, requiring authenticated wsman calls into DASH CIM classes) ship with the
// credentials piece via vault; any extra capability reported here would be guessing (review red line: three-state values are produced by detection, never guessed).
package dash

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/cuihairu/cockpit/internal/oob"
	"github.com/cuihairu/cockpit/internal/oob/wsman"
)

// Name is this Provider's name in the registry.
const Name = "dash"

// DefaultPort is the DASH plaintext wsman port (16993/TLS ships with the credentials piece, off by default, not guessed;
// the OpenWrt fallback-forwarded AMT/DASH pair shares 16992/16993).
const DefaultPort = "16992"

// Options holds detector configuration.
type Options struct {
	// Wsman can inject the shared Identify client config (tests / multiple Providers).
	Wsman wsman.Options
}

// Provider is the DASH discovery line.
type Provider struct {
	wsman *wsman.Client
}

// New constructs the DASH Provider.
func New(opts Options) *Provider {
	return &Provider{wsman: wsman.New(opts.Wsman)}
}

// Name implements oob.Provider.
func (p *Provider) Name() string { return Name }

// isDASH reports whether the Identify response is AMD DASH: official firmware ProductName returns
// "DASH"/"AMD DASH CIM"-style values (case and vendor suffix drift, matched uniformly in lowercase).
func isDASH(r wsman.IdentifyResponse) bool {
	return strings.Contains(strings.ToLower(r.ProductName), "dash")
}

// Probe performs a DASH Identify discovery against the target:
//   - transport failure / non-wsman endpoint → error (not DASH or unreachable);
//   - 401/403 → endpoint present but no credentials, same policy as AMT/redfish: empty capability set recorded as-is, not an error;
//   - wsman endpoint but product is not DASH (AMT/generic WBEM) → error to refuse misidentification (the ops surface would pick the wrong protocol).
func (p *Provider) Probe(ctx context.Context, target oob.Target) (oob.DeviceInfo, error) {
	info := oob.DeviceInfo{Provider: Name, Capabilities: map[oob.Capability]oob.State{}}

	resp, status, err := p.wsman.Identify(ctx, normalizeBase(target.Address))
	if err != nil {
		if status == 401 || status == 403 {
			return info, nil // endpoint reachable, credentials not wired: if it cannot be judged, do not judge
		}
		return oob.DeviceInfo{}, fmt.Errorf("dash: %w", err)
	}
	if !isDASH(resp) {
		return oob.DeviceInfo{}, fmt.Errorf("dash: wsman endpoint is not DASH (product %q)", resp.ProductName)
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

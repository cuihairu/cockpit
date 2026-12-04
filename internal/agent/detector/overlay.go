package detector

import (
	"os/exec"

	"github.com/cuihairu/cockpit/internal/protocol"
)

func init() {
	Register(&OverlayDetector{})
}

// The overlay probe command names are package-level variables only so tests can inject them; the defaults are the production values.
var (
	overlayZTCliBin     = "zerotier-cli"
	overlayTailscaleBin = "tailscale"
	overlayWGBin        = "wg"
	overlayFrpcBin      = "frpc"
	overlayFrpsBin      = "frps"
)

// OverlayDetector detects Overlay networking tools (see docs/guide/overlay-design.md).
// Any of ZeroTier / Tailscale / WireGuard / frp available → overlay capability;
// per-tool availability is self-checked by the provider's internal readers (D4).
type OverlayDetector struct{}

// Name returns the detector name
func (d *OverlayDetector) Name() string {
	return "overlay"
}

// Priority is the detection priority
func (d *OverlayDetector) Priority() int {
	return 16
}

// Detect detects the networking tools available on this machine
func (d *OverlayDetector) Detect() (*protocol.Capability, error) {
	features := make(map[string]any)

	if lookPath(overlayZTCliBin) {
		features["zerotier"] = true
	}
	if lookPath(overlayTailscaleBin) {
		features["tailscale"] = true
	}
	if lookPath(overlayWGBin) {
		features["wireguard"] = true
	}
	// Either an frp client or server being present grants frp observability qualification;
	// the reader side further splits things up by frpc/frps
	if lookPath(overlayFrpcBin) || lookPath(overlayFrpsBin) {
		features["frp"] = true
	}

	if len(features) == 0 {
		return nil, nil
	}

	// M2-B: virtual network identity extraction (D15/D16) —— a failure silently stays absent and does not block registration
	if id := extractIdentity(features); id != nil {
		features["identity"] = id
	}

	return &protocol.Capability{
		Type:     "overlay",
		Metadata: features,
	}, nil
}

// lookPath checks command existence
func lookPath(bin string) bool {
	_, err := exec.LookPath(bin)
	return err == nil
}

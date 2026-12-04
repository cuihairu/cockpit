package detector

import (
	"os/exec"

	"github.com/cuihairu/cockpit/internal/protocol"
)

func init() {
	Register(&FirewallDetector{})
}

// The probe functions are package-level variables only so tests can inject them (a real LookPath cannot pass a fake path)
var (
	firewallLookPath = exec.LookPath
	// firewallRunVersion runs `<bin> --version` to verify it is executable
	firewallRunVersion = runFirewallVersion
)

// runFirewallVersion is the default implementation of firewallRunVersion. It is a standalone named function so it can be
// covered directly by tests (this branch is also coverable in environments where the real binaries are missing).
func runFirewallVersion(bin string) error {
	return exec.Command(bin, "--version").Run()
}

// FirewallDetector is the firewall tool detector (see docs/guide/firewall-design.md D1)
type FirewallDetector struct{}

// Name returns the detector name
func (d *FirewallDetector) Name() string { return "firewall" }

// Priority is the detection priority
func (d *FirewallDetector) Priority() int { return 30 }

// Detect reports the firewall capability when either nft/iptables is available; when both are missing it returns
// nil (the page then takes the no-firewall-tool empty state, no error; smart D1 follows the same rule)
func (d *FirewallDetector) Detect() (*protocol.Capability, error) {
	features := make(map[string]any)
	if d.hasBin("nft") {
		features["nft"] = true
	}
	if d.hasBin("iptables") {
		features["iptables"] = true
	}
	if len(features) == 0 {
		return nil, nil
	}
	return &protocol.Capability{
		Type:     "firewall",
		Metadata: features,
	}, nil
}

// hasBin does LookPath plus one --version verification (nft/iptables --version needs
// no privilege at all, so it cannot false-report a permission problem)
func (d *FirewallDetector) hasBin(bin string) bool {
	if _, err := firewallLookPath(bin); err != nil {
		return false
	}
	return firewallRunVersion(bin) == nil
}

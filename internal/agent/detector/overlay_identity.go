package detector

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
)

// overlay virtual-network identity extraction (see docs/guide/overlay-design.md M2, D15/D16).
// Reported with the overlay capability metadata at Register time, for server-side CMDB cross-check
// (D17) and the web identity chip. Scope is ZeroTier / Tailscale only——only a centralized virtual network
// carries cloud-console cross-check semantics (self-built WireGuard has no control plane, frp has no member concept).
// 2s timeout per command; if any step fails that identity segment silently stays absent and never blocks registration (D16).

// overlayIdentityCmdTimeout the timeout for a single identity-extraction command (D16)
const overlayIdentityCmdTimeout = 2 * time.Second

// identity a single command execution; kept as an independent function so tests can inject it via a PATH stub (fakeBinDir)
func overlayIdentityRun(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), overlayIdentityCmdTimeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

// zerotierIdentity the ZeroTier-side identity: the node id is the cloud-console member id (D17 match key)
func zerotierIdentity() (map[string]any, bool) {
	out, err := overlayIdentityRun(overlayZTCliBin, "-j", "info")
	if err != nil {
		return nil, false
	}
	var info struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(out, &info); err != nil || info.Address == "" {
		return nil, false
	}

	id := map[string]any{"nodeId": info.Address}
	// listnetworks optional: daemon is up but the network-list fetch fails, only the networks segment is missing
	if out, err := overlayIdentityRun(overlayZTCliBin, "-j", "listnetworks"); err == nil {
		var nets []struct {
			ID                string   `json:"id"`
			Name              string   `json:"name"`
			Status            string   `json:"status"`
			AssignedAddresses []string `json:"assignedAddresses"`
		}
		if json.Unmarshal(out, &nets) == nil && len(nets) > 0 {
			networks := make([]map[string]any, 0, len(nets))
			for _, n := range nets {
				networks = append(networks, map[string]any{
					"id":        n.ID,
					"name":      n.Name,
					"status":    n.Status,
					"addresses": stripCIDRSuffixes(n.AssignedAddresses),
				})
			}
			id["networks"] = networks
		}
	}
	return id, true
}

// tailscaleIdentity the Tailscale-side identity: Self.ID is the cloud-console device id (D17).
// When not logged in, Self is null → identity is absent.
func tailscaleIdentity() (map[string]any, bool) {
	out, err := overlayIdentityRun(overlayTailscaleBin, "status", "--json")
	if err != nil {
		return nil, false
	}
	var status struct {
		Self *struct {
			ID           string   `json:"ID"`
			HostName     string   `json:"HostName"`
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
	}
	if err := json.Unmarshal(out, &status); err != nil || status.Self == nil || status.Self.ID == "" {
		return nil, false
	}
	id := map[string]any{"id": status.Self.ID}
	if status.Self.HostName != "" {
		id["hostName"] = status.Self.HostName
	}
	if status.Self.DNSName != "" {
		id["dnsName"] = status.Self.DNSName
	}
	if len(status.Self.TailscaleIPs) > 0 {
		id["addresses"] = status.Self.TailscaleIPs
	}
	return id, true
}

// stripCIDRSuffixes ZeroTier assignedAddresses look like "10.147.20.5/24",
// the cloud-side ipAssignments are bare addresses——strip the suffix to align with the D17 match caliber
func stripCIDRSuffixes(addrs []string) []string {
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, strings.SplitN(a, "/", 2)[0])
	}
	return out
}

// OverlayIdentity refreshes identity for the overlay.join/leave response payloads (M3 D26):
// independent of probe results, each tool runs its own command self-check (a missing command silently leaves that segment absent,
// same discipline as the registration path); returns nil when all empty, and the server skips the registry update accordingly.
func OverlayIdentity() map[string]any {
	return extractIdentity(map[string]any{"zerotier": true, "tailscale": true})
}

// extractIdentity extracts identity per the already-detected tools; returns nil when both tools are absent
// (metadata carries no identity key).
func extractIdentity(features map[string]any) map[string]any {
	identity := map[string]any{}
	if features["zerotier"] == true {
		if id, ok := zerotierIdentity(); ok {
			identity["zerotier"] = id
		}
	}
	if features["tailscale"] == true {
		if id, ok := tailscaleIdentity(); ok {
			identity["tailscale"] = id
		}
	}
	if len(identity) == 0 {
		return nil
	}
	return identity
}

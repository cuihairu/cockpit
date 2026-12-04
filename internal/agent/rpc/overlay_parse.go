package rpc

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ============ Overlay output parsing ============
//
// All are pure functions: raw CLI/admin API output in, whitelist-built display structures
// out (D6): the private-key/preshared-key columns of wg dump never enter the return values.

// overlayPeer peer node (tools[].peers and interfaces[].peers share the same shape)
type overlayPeer struct {
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	VirtualIPs    []string `json:"virtualIps,omitempty"`
	Version       string   `json:"version,omitempty"`
	LatencyMs     int      `json:"latencyMs,omitempty"`
	Online        bool     `json:"online"`
	Endpoint      string   `json:"endpoint,omitempty"`
	Relay         string   `json:"relay,omitempty"`
	Role          string   `json:"role,omitempty"`
	LastHandshake string   `json:"lastHandshake,omitempty"` // RFC3339 UTC
}

// clipOutput output truncation guard (on line boundaries, same discipline as logs)
func clipOutput(out []byte) []byte {
	if len(out) <= overlayMaxOutput {
		return out
	}
	cut := out[:overlayMaxOutput]
	if idx := strings.LastIndexByte(string(cut), '\n'); idx >= 0 {
		cut = cut[:idx+1]
	}
	return cut
}

// ============ ZeroTier ============

// parseZeroTierInfo parses zerotier-cli -j info
func parseZeroTierInfo(out []byte) (version string, online bool, err error) {
	var info struct {
		Version string `json:"version"`
		Online  bool   `json:"online"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return "", false, fmt.Errorf("invalid zerotier info json: %w", err)
	}
	return info.Version, info.Online, nil
}

// parseZeroTierNetworks parses zerotier-cli -j listnetworks
func parseZeroTierNetworks(out []byte) []map[string]interface{} {
	var nets []struct {
		NWID   string   `json:"nwid"`
		Name   string   `json:"name"`
		Status string   `json:"status"`
		Type   string   `json:"type"`
		Dev    string   `json:"dev"`
		IPs    []string `json:"ips"`
	}
	if err := json.Unmarshal(out, &nets); err != nil {
		return nil
	}
	result := make([]map[string]interface{}, 0, len(nets))
	for _, n := range nets {
		result = append(result, map[string]interface{}{
			"id":     n.NWID,
			"name":   n.Name,
			"status": n.Status,
			"type":   n.Type,
			"dev":    n.Dev,
			"ips":    n.IPs,
		})
	}
	return result
}

// parseZeroTierPeers parses zerotier-cli -j listpeers.
// online = an active path exists; endpoint takes the preferred and active one,
// otherwise any active one.
func parseZeroTierPeers(out []byte) []overlayPeer {
	var peers []struct {
		Address string `json:"address"`
		Version string `json:"version"`
		Latency int    `json:"latency"`
		Role    string `json:"role"`
		Paths   []struct {
			Address   string `json:"address"`
			Active    bool   `json:"active"`
			Preferred bool   `json:"preferred"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(out, &peers); err != nil {
		return nil
	}
	result := make([]overlayPeer, 0, len(peers))
	for _, p := range peers {
		peer := overlayPeer{
			ID:      p.Address,
			Version: p.Version,
			Role:    p.Role,
		}
		if p.Latency > 0 {
			peer.LatencyMs = p.Latency
		}
		var activeEndpoint string
		for _, path := range p.Paths {
			if !path.Active {
				continue
			}
			peer.Online = true
			if path.Preferred || activeEndpoint == "" {
				activeEndpoint = path.Address
			}
		}
		peer.Endpoint = activeEndpoint
		result = append(result, peer)
	}
	return result
}

// ============ Tailscale ============

// parseTailscaleStatus parses tailscale status --json.
// Self maps to one network, the Peer map expands into peers.
func parseTailscaleStatus(out []byte) (version string, networks []map[string]interface{}, peers []overlayPeer, err error) {
	var st struct {
		Version      string `json:"Version"`
		BackendState string `json:"BackendState"`
		Self         struct {
			HostName     string   `json:"HostName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
			Online       bool     `json:"Online"`
		} `json:"Self"`
		Peer map[string]struct {
			HostName      string    `json:"HostName"`
			DNSName       string    `json:"DNSName"`
			TailscaleIPs  []string  `json:"TailscaleIPs"`
			Online        bool      `json:"Online"`
			LastHandshake time.Time `json:"LastHandshake"`
			CurAddr       string    `json:"CurAddr"`
			Relay         string    `json:"Relay"`
		} `json:"Peer"`
	}
	if err := json.Unmarshal(out, &st); err != nil {
		return "", nil, nil, fmt.Errorf("invalid tailscale status json: %w", err)
	}

	networks = []map[string]interface{}{{
		"id":     "tailscale",
		"name":   st.Self.HostName,
		"status": st.BackendState,
		"online": st.Self.Online,
		"ips":    st.Self.TailscaleIPs,
	}}
	peers = make([]overlayPeer, 0, len(st.Peer))
	for _, p := range st.Peer {
		peer := overlayPeer{
			Name:       p.HostName,
			VirtualIPs: p.TailscaleIPs,
			Online:     p.Online,
			Endpoint:   p.CurAddr,
			Relay:      p.Relay,
		}
		if p.DNSName != "" {
			peer.ID = strings.TrimSuffix(p.DNSName, ".")
		} else {
			peer.ID = p.HostName
		}
		// zero time = never handshaked, not emitted
		if !p.LastHandshake.IsZero() && p.LastHandshake.Unix() > 0 {
			peer.LastHandshake = p.LastHandshake.UTC().Format(time.RFC3339)
		}
		peers = append(peers, peer)
	}
	return st.Version, networks, peers, nil
}

// ============ WireGuard ============

// wgHandshakeTime the window within which the latest handshake counts as online
var wgHandshakeOnline = 3 * time.Minute

// parseWGDump parses wg show all dump.
//
// dump line format (tab separated, first column is the interface name):
//
//	interface line: <iface> <private-key> <public-key> <listen-port> <fwmark>
//	              (wireguard-tools v1.0.20200513+ has a public-key column;
//	              older versions are <iface> <private-key> <listen-port> <fwmark>)
//	peer line:      <iface> <public-key> <preshared-key> <endpoint>
//	              <allowed-ips> <latest-handshake> <rx> <tx> <keepalive>
//
// the private-key and preshared-key columns (the sensitive column of each line) never enter the return values: the interface
// line only takes listen-port -- fwmark is always the last column, port comes from the second-to-last, so both layouts work
// (>= 9 fields counts as a peer line, the rest are handled as interface lines).
func parseWGDump(out []byte, now time.Time) []map[string]interface{} {
	type wgIface struct {
		name   string
		listen string
		peers  []overlayPeer
	}
	ifaces := map[string]*wgIface{}
	var order []string

	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 3 {
			continue
		}
		ifaceName := fields[0]
		iface, ok := ifaces[ifaceName]
		if !ok {
			iface = &wgIface{name: ifaceName}
			ifaces[ifaceName] = iface
			order = append(order, ifaceName)
		}
		if len(fields) >= 9 {
			// peer line: whitelist takes [1]pubkey [3]endpoint [4]allowed [5]handshake [6]rx [7]tx
			peer := overlayPeer{ID: fields[1], Endpoint: fields[3]}
			if ips := fields[4]; ips != "" && ips != "(none)" {
				peer.VirtualIPs = strings.Split(ips, ",")
			}
			if hs, err := strconv.ParseInt(fields[5], 10, 64); err == nil && hs > 0 {
				t := time.Unix(hs, 0)
				peer.LastHandshake = t.UTC().Format(time.RFC3339)
				peer.Online = now.Sub(t) < wgHandshakeOnline
			}
			iface.peers = append(iface.peers, peer)
			continue
		}
		// interface line: only take listen-port (second-to-last column, fwmark is always the last column --
		// new layout has port at fields[3], old layout at fields[2]);
		// private-key/public-key columns are dropped
		if len(fields) >= 3 {
			iface.listen = fields[len(fields)-2]
		}
	}

	result := make([]map[string]interface{}, 0, len(order))
	for _, name := range order {
		ifc := ifaces[name]
		peers := ifc.peers
		if len(peers) > overlayMaxPeers {
			peers = peers[:overlayMaxPeers]
		}
		result = append(result, map[string]interface{}{
			"name":       ifc.name,
			"listenPort": ifc.listen,
			"peerCount":  len(ifc.peers),
			"peers":      peers,
		})
	}
	return result
}

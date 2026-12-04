package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

// ============ Overlay Provider ============
//
// Read-only observation of overlay-network tool runtime (see docs/guide/overlay-design.md):
// ZeroTier / Tailscale / WireGuard go through local CLIs, frp goes through version + process + optional
// admin API (COCKPIT_FRPC_ADMIN / COCKPIT_FRPS_ADMIN, host:port).
// All output is whitelist-built (D6), one tool failing does not affect the others (D5).

const (
	// overlayCmdTimeout per CLI command timeout (D10)
	overlayCmdTimeout = 5 * time.Second
	// overlayMaxPeers per-tool peers output cap (D5)
	overlayMaxPeers = 200
	// overlayMaxOutput per-command output cap
	overlayMaxOutput = 1 << 20
	// overlayAdminTimeout frp admin API timeout
	overlayAdminTimeout = 3 * time.Second
)

// overlay CLI command names become variables only so tests can inject them
var (
	overlayZTCliBin     = "zerotier-cli"
	overlayZTDaemonBin  = "zerotier-one"
	overlayTailscaleBin = "tailscale"
	overlayTSDaemonBin  = "tailscaled"
	overlayWGBin        = "wg"
	overlayFrpcBin      = "frpc"
	overlayFrpsBin      = "frps"
	overlayPgrepBin     = "pgrep"
)

// OverlayProvider overlay-network tool observation
type OverlayProvider struct {
	run Commander
	// identityFn refreshes identity after a successful join/leave (M3 D26), see SetOverlayIdentityFn
	identityFn func() map[string]interface{}
}

// NewOverlayProvider creates the provider; uses real command execution when run is nil
func NewOverlayProvider(run Commander) *OverlayProvider {
	if run == nil {
		run = defaultCommander
	}
	return &OverlayProvider{run: run}
}

// Type RPC provider type
func (p *OverlayProvider) Type() string { return "overlay" }

// Call RPC dispatch
func (p *OverlayProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "status":
		return p.Status()
	case "join":
		return p.Join(paramString(params, "tool"), paramString(params, "networkId"))
	case "leave":
		return p.Leave(paramString(params, "tool"), paramString(params, "networkId"))
	case "daemon":
		return p.Daemon()
	case "service":
		return p.Service(paramString(params, "tool"), paramString(params, "action"))
	default:
		return nil, fmt.Errorf("unknown overlay action: %s", action)
	}
}

// overlayTool per-tool observation snapshot (the design doc's data model)
type overlayTool struct {
	Tool       string                   `json:"tool"`
	Status     string                   `json:"status"` // ok | degraded | error | unavailable
	Version    string                   `json:"version,omitempty"`
	Error      string                   `json:"error,omitempty"`
	Networks   []map[string]interface{} `json:"networks,omitempty"`
	Peers      []map[string]interface{} `json:"peers,omitempty"`
	Interfaces []map[string]interface{} `json:"interfaces,omitempty"`
	Extra      map[string]interface{}   `json:"extra,omitempty"`
}

// Status returns snapshots of all tools at once
func (p *OverlayProvider) Status() (interface{}, error) {
	tools := []overlayTool{
		*p.readZeroTier(),
		*p.readTailscale(),
		*p.readWireGuard(),
		*p.readFRP(),
	}
	return map[string]interface{}{"tools": tools}, nil
}

// toolCtx execution context for a single command
func toolCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), overlayCmdTimeout)
}

// degrade marks the tool as error and attaches a summary
func degrade(t *overlayTool, what string, err error) *overlayTool {
	t.Status, t.Error = "error", what+": "+err.Error()
	return t
}

// ============ ZeroTier ============

// readZeroTier zerotier-cli -j info / listnetworks / listpeers.
// Version and daemon online state come from info (no separate -v needed, and it inherently checks daemon reachability).
func (p *OverlayProvider) readZeroTier() *overlayTool {
	t := &overlayTool{Tool: "zerotier", Status: "ok"}

	ctx, cancel := toolCtx()
	defer cancel()
	out, _, err := p.run(ctx, overlayZTCliBin, "-j", "info")
	if err != nil {
		return toolUnavailable(t, err)
	}
	version, online, err := parseZeroTierInfo(clipOutput(out))
	if err != nil {
		return degrade(t, "parse info", err)
	}
	t.Version = version
	if !online {
		t.Status, t.Error = "degraded", "zerotier-core not online"
	}

	ctx2, cancel2 := toolCtx()
	defer cancel2()
	if out, _, err = p.run(ctx2, overlayZTCliBin, "-j", "listnetworks"); err == nil {
		t.Networks = clipPeers(parseZeroTierNetworks(clipOutput(out)), overlayMaxPeers)
	}

	ctx3, cancel3 := toolCtx()
	defer cancel3()
	if out, _, err = p.run(ctx3, overlayZTCliBin, "-j", "listpeers"); err != nil {
		if t.Status == "ok" {
			return degrade(t, "listpeers", err)
		}
		return t
	}
	peers := parseZeroTierPeers(clipOutput(out))
	if len(peers) > overlayMaxPeers {
		t.Error = strings.TrimSpace(t.Error + " peers truncated to " + itoa(overlayMaxPeers))
		peers = peers[:overlayMaxPeers]
	}
	t.Peers = toIfacePeers(peers)
	return t
}

// ============ Tailscale ============

// readTailscale tailscale status --json --peers (falls back when older versions do not know --peers).
// Version/local network come from the same output, Self maps to one network.
func (p *OverlayProvider) readTailscale() *overlayTool {
	t := &overlayTool{Tool: "tailscale", Status: "ok"}

	ctx, cancel := toolCtx()
	defer cancel()
	out, _, err := p.run(ctx, overlayTailscaleBin, "status", "--json", "--peers")
	if err != nil {
		if !errors.Is(err, exec.ErrNotFound) {
			// older versions do not know --peers, retry once with the basic form
			ctx2, cancel2 := toolCtx()
			defer cancel2()
			out, _, err = p.run(ctx2, overlayTailscaleBin, "status", "--json")
		}
	}
	if err != nil {
		return toolUnavailable(t, err)
	}
	version, networks, peers, err := parseTailscaleStatus(clipOutput(out))
	if err != nil {
		return degrade(t, "parse status", err)
	}
	t.Version = version
	t.Networks = networks
	if len(peers) > overlayMaxPeers {
		t.Error = "peers truncated to " + itoa(overlayMaxPeers)
		peers = peers[:overlayMaxPeers]
	}
	t.Peers = toIfacePeers(peers)
	return t
}

// ============ WireGuard ============

// readWireGuard wg show all dump. Interfaces and peers all come from the same dump.
func (p *OverlayProvider) readWireGuard() *overlayTool {
	t := &overlayTool{Tool: "wireguard", Status: "ok"}

	ctx, cancel := toolCtx()
	defer cancel()
	out, _, err := p.run(ctx, overlayWGBin, "--version")
	if err != nil {
		return toolUnavailable(t, err)
	}
	// wireguard-tools output looks like "wireguard-tools v1.0.2020511" (Windows) or
	// "wireguard-tools v1.0.2" (Linux); strip the prefix and keep the version
	if v := strings.TrimSpace(string(out)); v != "" {
		t.Version = strings.TrimPrefix(v, "wireguard-tools ")
	}

	ctx2, cancel2 := toolCtx()
	defer cancel2()
	out, _, err = p.run(ctx2, overlayWGBin, "show", "all", "dump")
	if err != nil {
		return degrade(t, "wg show", err)
	}
	t.Interfaces = parseWGDump(clipOutput(out), time.Now())
	return t
}

// ============ frp ============

// readFRP frpc/frps version + process liveness + optional admin API (D7).
// Basic observation exists with zero config; after COCKPIT_FRPC_ADMIN / COCKPIT_FRPS_ADMIN is configured,
// tunnel-level status is added on top.
func (p *OverlayProvider) readFRP() *overlayTool {
	t := &overlayTool{Tool: "frp", Status: "ok"}
	extra := map[string]interface{}{}

	ctx, cancel := toolCtx()
	defer cancel()
	out, _, frpcErr := p.run(ctx, overlayFrpcBin, "-v")
	if frpcErr != nil {
		// frpc is unavailable, check frps; when both are missing, frpc's error decides unavailable vs error
		ctxF, cancelF := toolCtx()
		defer cancelF()
		out2, _, frpsErr := p.run(ctxF, overlayFrpsBin, "-v")
		if frpsErr != nil {
			return toolUnavailable(t, frpcErr)
		}
		t.Version = strings.TrimSpace(string(out2))
	} else {
		t.Version = strings.TrimSpace(string(out))
	}

	extra["frpc"] = map[string]interface{}{
		"running": p.processRunning(overlayFrpcBin),
	}
	extra["frps"] = map[string]interface{}{
		"running": p.processRunning(overlayFrpsBin),
	}

	if admin := os.Getenv("COCKPIT_FRPC_ADMIN"); admin != "" {
		tunnels, err := fetchFRPAdminTunnelCount(admin)
		if err != nil {
			t.Status = "degraded"
			extra["frpc"].(map[string]interface{})["adminError"] = err.Error()
		} else {
			extra["frpc"].(map[string]interface{})["tunnels"] = tunnels
		}
	}
	if admin := os.Getenv("COCKPIT_FRPS_ADMIN"); admin != "" {
		proxies, err := fetchFRPSAdminProxyCount(admin)
		if err != nil {
			t.Status = "degraded"
			extra["frps"].(map[string]interface{})["adminError"] = err.Error()
		} else {
			extra["frps"].(map[string]interface{})["proxies"] = proxies
		}
	}

	t.Extra = extra
	return t
}

// processRunning pgrep -x process liveness check; a missing pgrep or no match both count as not running
func (p *OverlayProvider) processRunning(name string) bool {
	ctx, cancel := toolCtx()
	defer cancel()
	_, _, err := p.run(ctx, overlayPgrepBin, "-x", name)
	return err == nil
}

// fetchFRPAdminTunnelCount counts tunnel/proxy entries from the frp admin API /api/status.
// Return structures differ across versions (top-level lists grouped by type), so this only counts rows and never passes through the raw structure.
func fetchFRPAdminTunnelCount(addr string) (int, error) {
	client := &http.Client{Timeout: overlayAdminTimeout}
	url := "http://" + strings.TrimPrefix(strings.TrimPrefix(addr, "http://"), "https://") + "/api/status"
	resp, err := client.Get(url)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, overlayMaxOutput))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("admin api status %d", resp.StatusCode)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return 0, fmt.Errorf("invalid admin api json: %w", err)
	}
	count := 0
	for _, raw := range doc {
		var rows []json.RawMessage
		if json.Unmarshal(raw, &rows) == nil {
			count += len(rows)
		}
	}
	return count, nil
}

// fetchFRPSAdminProxyCount frps management-plane proxy count: the sum of /api/serverinfo's
// proxyTypeCount. frps does not have frpc's /api/status (verified as 404 on a real frp 0.61.2 box -- that route
// belongs to frpc); frps dashboard's stable route is /api/serverinfo.
func fetchFRPSAdminProxyCount(addr string) (int, error) {
	client := &http.Client{Timeout: overlayAdminTimeout}
	url := "http://" + strings.TrimPrefix(strings.TrimPrefix(addr, "http://"), "https://") + "/api/serverinfo"
	resp, err := client.Get(url)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, overlayMaxOutput))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("admin api status %d", resp.StatusCode)
	}
	var doc struct {
		ProxyTypeCount map[string]int `json:"proxyTypeCount"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return 0, fmt.Errorf("invalid admin api json: %w", err)
	}
	count := 0
	for _, n := range doc.ProxyTypeCount {
		count += n
	}
	return count, nil
}

// ============ small helpers ============

// toolUnavailable command not found -> unavailable (anything else -> error)
func toolUnavailable(t *overlayTool, err error) *overlayTool {
	if errors.Is(err, exec.ErrNotFound) || isNotFoundErr(err) {
		t.Status = "unavailable"
		return t
	}
	return degrade(t, "execute", err)
}

// isNotFoundErr recognizes the exec.Error returned by an injected Commander (the exec.LookPath failure shape)
func isNotFoundErr(err error) bool {
	var execErr *exec.Error
	return errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound)
}

// toIfacePeers overlayPeer slice -> generic map slice (reused by wireguard interfaces peers)
func toIfacePeers(peers []overlayPeer) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(peers))
	for _, p := range peers {
		m := map[string]interface{}{
			"id":     p.ID,
			"online": p.Online,
		}
		if p.Name != "" {
			m["name"] = p.Name
		}
		if len(p.VirtualIPs) > 0 {
			m["virtualIps"] = p.VirtualIPs
		}
		if p.Version != "" {
			m["version"] = p.Version
		}
		if p.LatencyMs > 0 {
			m["latencyMs"] = p.LatencyMs
		}
		if p.Endpoint != "" {
			m["endpoint"] = p.Endpoint
		}
		if p.Relay != "" {
			m["relay"] = p.Relay
		}
		if p.Role != "" {
			m["role"] = p.Role
		}
		if p.LastHandshake != "" {
			m["lastHandshake"] = p.LastHandshake
		}
		out = append(out, m)
	}
	return out
}

// clipPeers truncates a map-typed peers list
func clipPeers(peers []map[string]interface{}, max int) []map[string]interface{} {
	if len(peers) > max {
		return peers[:max]
	}
	return peers
}

// itoa small integer to string (avoids pulling in strconv for a single call site)
func itoa(n int) string {
	return fmt.Sprintf("%d", n)
}

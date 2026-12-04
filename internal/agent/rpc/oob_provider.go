package rpc

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/oob/liveness"
	"github.com/cuihairu/cockpit/internal/oob/redirect"
	"github.com/cuihairu/cockpit/internal/oob/wol"
	"github.com/cuihairu/cockpit/internal/openwrt"
)

// netInterfaces / ifaceAddrs coverage injection points (same pattern as agent.localip.go interfaceAddrs):
// unexported package-level vars whose defaults are the production values; same-package tests inject fake NICs
// and fake addresses, covering the default construction branch without depending on the CI machine's NIC layout
// or real broadcast addresses (since Go 1.27 net.Interface is a struct, addresses come straight from system state, not fakeable per instance).
var (
	netInterfaces = func() ([]net.Interface, error) { return net.Interfaces() }
	ifaceAddrs    = func(ifc net.Interface) ([]net.Addr, error) { return ifc.Addrs() }
)

// ============ Oob Provider (out-of-band fallback action surface) ============

// OobProvider out-of-band management action surface: Wake-on-LAN wake-up. WOL is an unauthenticated LAN-local
// action, so this provider needs no credentials; sending is done by the in-LAN agent emitting UDP broadcasts
// directly, idempotent (resending is harmless). Design: docs/design/oob-openwrt-bootstrap.md fragment A.
type OobProvider struct {
	sender *wol.Sender                                                     // test injects a fake dialer
	ifaces func() ([]net.Interface, error)                                 // test injects NIC enumeration
	probe  func(context.Context, string, liveness.Options) liveness.Report // test injects a liveness stub
}

// NewOobProvider builds the out-of-band provider; when any injection point is nil it uses real UDP, local NICs,
// and the real three-source liveness probe.
func NewOobProvider(sender *wol.Sender, ifaces func() ([]net.Interface, error),
	probe func(context.Context, string, liveness.Options) liveness.Report) *OobProvider {
	if sender == nil {
		sender = wol.New(wol.Options{})
	}
	if ifaces == nil {
		ifaces = netInterfaces
	}
	if probe == nil {
		probe = liveness.Probe
	}
	return &OobProvider{sender: sender, ifaces: ifaces, probe: probe}
}

// Type returns the provider type (RPC method prefix oob.<action>).
func (p *OobProvider) Type() string { return "oob" }

// Call dispatches an action.
func (p *OobProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "wol":
		return p.WakeOnLan(params)
	case "probe":
		return p.ProbeHost(params)
	case "redirect":
		return p.ApplyRedirect(params)
	case "redirect.remove":
		return p.RemoveRedirect(params)
	case "redirect.list":
		return p.ListRedirects(params)
	case "redirect.sweep":
		return p.SweepRedirects(params)
	}
	return nil, fmt.Errorf("unknown action: %s", action)
}

// wolParams wake-up parameters.
type wolParams struct {
	mac    string
	target string // explicit target ip or ip:port (takes priority over NIC-derived broadcast)
	iface  string // NIC name (defaults to the first broadcastable non-loopback IPv4)
	port   int
}

// parseWolParams parses the WOL parameters: mac required, target/iface/port optional.
func parseWolParams(params map[string]interface{}) (wolParams, error) {
	out := wolParams{port: wol.DefaultPort}
	if params == nil {
		return out, fmt.Errorf("oob.wol: params required")
	}
	mac, ok := params["mac"].(string)
	if !ok || strings.TrimSpace(mac) == "" {
		return out, fmt.Errorf("oob.wol: mac required")
	}
	out.mac = strings.TrimSpace(mac)
	if v, ok := params["target"].(string); ok {
		out.target = strings.TrimSpace(v)
	}
	if v, ok := params["iface"].(string); ok {
		out.iface = strings.TrimSpace(v)
	}
	if v, ok := params["port"]; ok {
		port := paramInt(v)
		if port < 0 {
			return out, fmt.Errorf("oob.wol: invalid port")
		}
		if port > 0 {
			out.port = port
		}
	}
	return out, nil
}

// paramInt extracts a port parameter (JSON numbers are float64); invalid or missing returns -1.
func paramInt(v interface{}) int {
	switch n := v.(type) {
	case float64:
		i := int(n)
		if float64(i) != n || i < 0 || i > 65535 {
			return -1
		}
		return i
	case int:
		if n < 0 || n > 65535 {
			return -1
		}
		return n
	case string:
		i, err := strconv.Atoi(n)
		if err != nil || i < 0 || i > 65535 {
			return -1
		}
		return i
	}
	return -1
}

// resolveTarget computes the send target (ip:port): an explicit target wins, otherwise the broadcast address
// is computed from the NIC subnet.
func (p *OobProvider) resolveTarget(w wolParams) (string, error) {
	if w.target != "" {
		host, _, err := net.SplitHostPort(w.target)
		if err == nil {
			if net.ParseIP(host) == nil {
				return "", fmt.Errorf("oob.wol: invalid target host %q", host)
			}
			return w.target, nil
		}
		if net.ParseIP(w.target) == nil {
			return "", fmt.Errorf("oob.wol: invalid target %q (want ip:port or ip)", w.target)
		}
		return fmt.Sprintf("%s:%d", w.target, w.port), nil
	}
	ifaces, err := p.ifaces()
	if err != nil {
		return "", fmt.Errorf("oob.wol: list interfaces: %w", err)
	}
	for _, ifc := range ifaces {
		if w.iface != "" && ifc.Name != w.iface {
			continue
		}
		if ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := ifaceAddrs(ifc)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() {
				continue
			}
			ones, _ := ipNet.Mask.Size()
			broadcast, err := wol.SubnetBroadcast(ip4.String(), strconv.Itoa(ones))
			if err != nil {
				continue
			}
			return fmt.Sprintf("%s:%d", broadcast, w.port), nil
		}
	}
	return "", fmt.Errorf("oob.wol: no broadcastable ipv4 interface found")
}

// WakeOnLan sends the magic packet (action "wol"). Returns the sent byte count and target address for the audit trail.
func (p *OobProvider) WakeOnLan(params map[string]interface{}) (interface{}, error) {
	w, err := parseWolParams(params)
	if err != nil {
		return nil, err
	}
	target, err := p.resolveTarget(w)
	if err != nil {
		return nil, err
	}
	sent, err := p.sender.Send(context.Background(), target, w.mac)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"sent":   sent,
		"target": target,
		"mac":    w.mac,
	}, nil
}

// probeParams liveness probe parameters.
type probeParams struct {
	ip      string
	ports   []int
	timeout time.Duration // 0 -> liveness.DefaultTimeout
}

// parseProbeParams parses the probe parameters: ip required; ports/timeout (seconds) optional.
func parseProbeParams(params map[string]interface{}) (probeParams, error) {
	out := probeParams{}
	if params == nil {
		return out, fmt.Errorf("oob.probe: params required")
	}
	ip, ok := params["ip"].(string)
	if !ok || strings.TrimSpace(ip) == "" {
		return out, fmt.Errorf("oob.probe: ip required")
	}
	out.ip = strings.TrimSpace(ip)
	if net.ParseIP(out.ip) == nil {
		return out, fmt.Errorf("oob.probe: invalid ip %q", out.ip)
	}
	if v, ok := params["ports"].([]interface{}); ok {
		for _, item := range v {
			port := paramInt(item)
			if port <= 0 {
				return out, fmt.Errorf("oob.probe: invalid port %v", item)
			}
			out.ports = append(out.ports, port)
		}
	}
	if v, ok := params["timeout"]; ok {
		secs := paramInt(v)
		if secs <= 0 || secs > 60 {
			return out, fmt.Errorf("oob.probe: invalid timeout")
		}
		out.timeout = time.Duration(secs) * time.Second
	}
	return out, nil
}

// ProbeHost three-source liveness probe (action "probe"): returns liveness.Report as-is (the three-state
// verdict is produced on the agent side, the server only forwards and audits).
func (p *OobProvider) ProbeHost(params map[string]interface{}) (interface{}, error) {
	q, err := parseProbeParams(params)
	if err != nil {
		return nil, err
	}
	return p.probe(context.Background(), q.ip, liveness.Options{Timeout: q.timeout, Ports: q.ports}), nil
}

// redirectExecutor the redirect-rule action surface (same capabilities as the internal/openwrt client;
// the injection point lets tests avoid standing up a ubus endpoint).
type redirectExecutor interface {
	AddFirewallRedirect(map[string]interface{}) error
	RemoveFirewallRedirect(string) error
	ListFirewallRedirects() ([]map[string]interface{}, error)
}

// newRedirectExecutor client assembly injection point: credentials are passed per call and the client is
// built and discarded per use (same precedent as the SSH agent passphrase, in memory only, never in logs or error text).
var newRedirectExecutor = func(cfg openwrt.Config) redirectExecutor {
	return openwrt.NewClient(cfg)
}

// redirectConn connection parameters for a single redirect action (host required, the rest optional).
type redirectConn struct {
	host     string
	port     int
	username string
	password string
	insecure bool
}

// parseRedirectConn takes connection parameters from the RPC params; an unreadable or non-positive port is ignored (falls back to http).
func parseRedirectConn(params map[string]interface{}) (redirectConn, error) {
	var out redirectConn
	host, _ := params["host"].(string)
	out.host = strings.TrimSpace(host)
	if out.host == "" {
		return out, fmt.Errorf("host required")
	}
	if p := paramInt(params["port"]); p > 0 {
		out.port = p
	}
	out.username, _ = params["username"].(string)
	out.password, _ = params["password"].(string)
	out.insecure, _ = params["insecure_tls"].(bool)
	return out, nil
}

// redirectConnConfig converts the connection parameters into client config.
func (c redirectConn) config() openwrt.Config {
	return openwrt.Config{
		Host:        c.host,
		Port:        c.port,
		Username:    c.username,
		Password:    c.password,
		InsecureTLS: c.insecure,
	}
}

// redirectSpecParams redirect spec + connection parameters (fragment C).
type redirectSpecParams struct {
	spec redirect.Spec
	conn redirectConn
}

// parseRedirectSpecParams parses the delivery spec: connection and spec validated field by field; credentials stay in memory only.
func parseRedirectSpecParams(params map[string]interface{}) (redirectSpecParams, error) {
	var out redirectSpecParams
	if params == nil {
		return out, fmt.Errorf("oob.redirect: params required")
	}
	conn, err := parseRedirectConn(params)
	if err != nil {
		return out, fmt.Errorf("oob.redirect: %w", err)
	}
	out.conn = conn

	spec := redirect.Spec{}
	spec.Label, _ = params["label"].(string)
	spec.Proto, _ = params["proto"].(string)
	spec.SrcZone, _ = params["src_zone"].(string)
	spec.DstZone, _ = params["dst_zone"].(string)
	spec.SrcIP, _ = params["src_ip"].(string)
	spec.DstIP, _ = params["dst_ip"].(string)
	if p := paramInt(params["src_port"]); p >= 0 {
		spec.SrcPort = p
	}
	if p := paramInt(params["dst_port"]); p > 0 {
		spec.DstPort = p
	}
	if secs := paramInt(params["ttl_seconds"]); secs > 0 {
		spec.TTL = time.Duration(secs) * time.Second
	}
	if err := spec.Validate(); err != nil {
		return out, fmt.Errorf("oob.redirect: %w", err)
	}
	out.spec = spec
	return out, nil
}

// ApplyRedirect delivers one fallback redirect rule (action "redirect"): the rule name is generated on the
// agent side from the spec and the local clock (the expiry time goes into the name, so the expiry ledger
// survives restarts); returns the rule name and expiry time for server audit and display.
func (p *OobProvider) ApplyRedirect(params map[string]interface{}) (interface{}, error) {
	q, err := parseRedirectSpecParams(params)
	if err != nil {
		return nil, err
	}
	name := redirect.RuleName(q.spec, time.Now())
	exec := newRedirectExecutor(q.conn.config())
	if err := exec.AddFirewallRedirect(redirect.ApplyPayload(q.spec, name)); err != nil {
		return nil, fmt.Errorf("oob.redirect: failed to apply redirect: %w", err)
	}
	_, expiry, _ := redirect.SplitRuleName(name)
	return map[string]interface{}{
		"name":        name,
		"expiry":      expiry.Unix(),
		"ttl_seconds": int64(q.spec.EffectiveTTL() / time.Second),
	}, nil
}

// RemoveRedirect tears down by rule name (action "redirect.remove"): accepts only rule names with the cockpit
// prefix (the name implies ownership), never deletes user-created rules on their behalf.
func (p *OobProvider) RemoveRedirect(params map[string]interface{}) (interface{}, error) {
	if params == nil {
		return nil, fmt.Errorf("oob.redirect.remove: params required")
	}
	name, _ := params["name"].(string)
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("oob.redirect.remove: name required")
	}
	if !redirect.Owned(name) {
		return nil, fmt.Errorf("oob.redirect.remove: %q is not a cockpit-owned rule", name)
	}
	conn, err := parseRedirectConn(params)
	if err != nil {
		return nil, fmt.Errorf("oob.redirect.remove: %w", err)
	}
	exec := newRedirectExecutor(conn.config())
	if err := exec.RemoveFirewallRedirect(name); err != nil {
		return nil, fmt.Errorf("oob.redirect.remove: failed to remove redirect: %w", err)
	}
	return map[string]interface{}{"name": name}, nil
}

// ListRedirects reads all of the device's current redirect rules (action "redirect.list"):
// everything is returned; the display side then distinguishes cockpit-created from user-created rules by the cockpit_ prefix.
func (p *OobProvider) ListRedirects(params map[string]interface{}) (interface{}, error) {
	if params == nil {
		return nil, fmt.Errorf("oob.redirect.list: params required")
	}
	conn, err := parseRedirectConn(params)
	if err != nil {
		return nil, fmt.Errorf("oob.redirect.list: %w", err)
	}
	exec := newRedirectExecutor(conn.config())
	body, err := exec.ListFirewallRedirects()
	if err != nil {
		return nil, fmt.Errorf("oob.redirect.list: failed to list redirects: %w", err)
	}
	return map[string]interface{}{"redirects": body}, nil
}

// SweepRedirects sweeps expired fallback redirect rules on the device (action "redirect.sweep"):
// the expiry ledger lives in the rule name (cockpit_ prefix + expiry Unix time, see internal/oob/redirect);
// only prefix-owned rules whose time has passed are removed -- user-created and unexpired ones are never touched; a single
// removal failure aborts with an error (never silently swallowed; better to sweep once). Returns the rule names actually removed.
func (p *OobProvider) SweepRedirects(params map[string]interface{}) (interface{}, error) {
	if params == nil {
		return nil, fmt.Errorf("oob.redirect.sweep: params required")
	}
	conn, err := parseRedirectConn(params)
	if err != nil {
		return nil, fmt.Errorf("oob.redirect.sweep: %w", err)
	}
	exec := newRedirectExecutor(conn.config())
	rules, err := exec.ListFirewallRedirects()
	if err != nil {
		return nil, fmt.Errorf("oob.redirect.sweep: failed to list redirects: %w", err)
	}
	now := time.Now()
	removed := []string{}
	for _, rule := range rules {
		name, _ := rule["name"].(string)
		if !redirect.Owned(name) || !redirect.IsExpired(name, now) {
			continue
		}
		if err := exec.RemoveFirewallRedirect(name); err != nil {
			return nil, fmt.Errorf("oob.redirect.sweep: failed to remove %q: %w", name, err)
		}
		removed = append(removed, name)
	}
	return map[string]interface{}{"removed": removed, "count": len(removed)}, nil
}

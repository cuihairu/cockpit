package rpc

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// ============ DDNS Provider ============
//
// Public egress IP probing (see docs/guide/ddns-design.md D3/D4): outbound access to
// IP echo services, tried in order taking the first success. Only answers "the egress IP
// of the network this machine sits on"; config and DNS are written on the server (D1). The ddns
// capability is always reported (stdlib implementation with no external deps, same rule as the file capability).

const (
	// ddnsSourceTimeout per-source timeout (D3)
	ddnsSourceTimeout = 5 * time.Second
	// ddnsFamilyTimeout total timeout for one family (v4/v6)
	ddnsFamilyTimeout = 15 * time.Second
	// ddnsMaxBody a normal echo-service response is only tens of bytes, exceeding this is abnormal
	ddnsMaxBody = 256
)

// IP echo service source list (ordered fallback; a variable only so tests can inject)
var (
	ddnsIPv4Sources = []string{
		"https://api.ipify.org",
		"https://api-ipv4.ip.sb",
		"https://ipv4.icanhazip.com",
		"https://4.ipw.cn",
	}
	ddnsIPv6Sources = []string{
		"https://api6.ipify.org",
		"https://api-ipv6.ip.sb",
		"https://ipv6.icanhazip.com",
		"https://6.ipw.cn",
	}
	// ddnsFamilyContext ctx constructor for the family total timeout (tests inject a short timeout to cover
	// the ctx.Done branch; the default implementation behavior is unchanged)
	ddnsFamilyContext = func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), ddnsFamilyTimeout)
	}
	// ddnsFetchOne single-source probe (tests can swap in a hanging/fixed response)
	ddnsFetchOne = (*DDNSProvider).fetchOne
)

// DDNSProvider public IP probe
type DDNSProvider struct {
	client *http.Client
}

// NewDDNSProvider creates the provider; when client is nil it uses an http.Client with the default timeout
func NewDDNSProvider(client *http.Client) *DDNSProvider {
	if client == nil {
		client = &http.Client{Timeout: ddnsSourceTimeout}
	}
	return &DDNSProvider{client: client}
}

// Type RPC provider type
func (p *DDNSProvider) Type() string { return "ddns" }

// Call RPC dispatch
func (p *DDNSProvider) Call(action string, _ map[string]interface{}) (interface{}, error) {
	if action != "ip" {
		return nil, fmt.Errorf("unsupported action %q", action)
	}
	return p.probeIPs()
}

// probeIPs probes IPv4/IPv6 egress IPs; families that yield nothing are omitted (D4, no error)
func (p *DDNSProvider) probeIPs() (interface{}, error) {
	result := map[string]interface{}{}
	if ip := p.probeFamily(ddnsIPv4Sources, false); ip != "" {
		result["ipv4"] = ip
	}
	if ip := p.probeFamily(ddnsIPv6Sources, true); ip != "" {
		result["ipv6"] = ip
	}
	return result, nil
}

// probeFamily tries the sources of one family in order; the first response passing validation wins
func (p *DDNSProvider) probeFamily(sources []string, wantV6 bool) string {
	ctx, cancel := ddnsFamilyContext()
	defer cancel()

	for _, src := range sources {
		select {
		case <-ctx.Done():
			return "" // family total timeout, remaining sources are not tried
		default:
		}
		if ip := ddnsFetchOne(p, ctx, src, wantV6); ip != "" {
			return ip
		}
	}
	return ""
}

// fetchOne requests a single echo service and validates the response (D12: net.ParseIP + address family match)
func (p *DDNSProvider) fetchOne(ctx context.Context, src string, wantV6 bool) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return ""
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ddnsMaxBody))
	if err != nil {
		return ""
	}
	ip := net.ParseIP(strings.TrimSpace(string(body)))
	if ip == nil {
		return ""
	}
	if wantV6 != (ip.To4() == nil) {
		return "" // address family mismatch (guards against misconfigured echo services)
	}
	return ip.String()
}

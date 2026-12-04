// Package overlay provides the overlay networking cloud management plane API client (M2: ZeroTier Central /
// Tailscale). The server connects directly to the external control plane (same outbound path as DNS management, ACME),
// the Agent does not participate. See docs/guide/overlay-design.md M2 (D11/D20).
package overlay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// cloudTimeout is the cloud API single-request timeout (same policy as the dns client)
const cloudTimeout = 15 * time.Second

// UpstreamError is a non-2xx upstream response. The raw Body is not passed to the end user (it contains cloud-side diagnostics,
// possibly echoing request context); only a summary is taken.
type UpstreamError struct {
	StatusCode int
	Body       string
}

func (e *UpstreamError) Error() string {
	summary := e.Body
	if len(summary) > 200 {
		summary = summary[:200]
	}
	if summary == "" {
		return fmt.Sprintf("overlay cloud api status %d", e.StatusCode)
	}
	return fmt.Sprintf("overlay cloud api status %d: %s", e.StatusCode, summary)
}

// doRequest is the unified request execution: Bearer header, status code check, response body read limit.
// sends a bodyless request when body is nil.
func doRequest(ctx context.Context, client *http.Client, method, url, token string, body []byte) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Body: string(data)}
	}
	return data, nil
}

// ============ ZeroTier Central (api.zerotier.com/api/v1) ============

// ZeroTierClient is the ZeroTier Central API v1 client (D11: account-level token manages all network members)
type ZeroTierClient struct {
	token string
	base  string
	http  *http.Client
}

// NewZeroTier creates a ZeroTier Central client (production endpoint)
func NewZeroTier(token string) *ZeroTierClient {
	return &ZeroTierClient{token: token, base: "https://api.zerotier.com/api/v1", http: &http.Client{Timeout: cloudTimeout}}
}

// NewZeroTierWithBase creates a client for a given endpoint (for httptest injection, D20)
func NewZeroTierWithBase(token, base string) *ZeroTierClient {
	return &ZeroTierClient{token: token, base: base, http: &http.Client{Timeout: cloudTimeout}}
}

// ZeroTierMember is a network member (allowlist construction, D20)
type ZeroTierMember struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Authorized bool     `json:"authorized"`
	Online     bool     `json:"online"`
	IPs        []string `json:"ips,omitempty"`
	Version    string   `json:"version,omitempty"`
	LastSeen   string   `json:"lastSeen,omitempty"`
}

// ZeroTierNetwork is a network with its members
type ZeroTierNetwork struct {
	ID      string           `json:"id"`
	Name    string           `json:"name"`
	Members []ZeroTierMember `json:"members"`
}

// Networks fetches all networks and members under the account (Central /network + per-network /member).
// If a single network's member fetch fails it degrades to an empty member table and the remaining networks continue.
func (c *ZeroTierClient) Networks(ctx context.Context) ([]ZeroTierNetwork, error) {
	data, err := doRequest(ctx, c.http, http.MethodGet, c.base+"/network", c.token, nil)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID     string `json:"id"`
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("invalid zerotier network list: %w", err)
	}

	networks := make([]ZeroTierNetwork, 0, len(raw))
	for _, n := range raw {
		net := ZeroTierNetwork{ID: n.ID, Name: n.Config.Name}
		if members, err := c.members(ctx, n.ID); err == nil {
			net.Members = members
		}
		networks = append(networks, net)
	}
	return networks, nil
}

// members fetches a single network's member list and maps it into the allowlist form
func (c *ZeroTierClient) members(ctx context.Context, networkID string) ([]ZeroTierMember, error) {
	data, err := doRequest(ctx, c.http, http.MethodGet, c.base+"/network/"+networkID+"/member", c.token, nil)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Authorized bool   `json:"authorized"`
		Online     bool   `json:"online"`
		LastSeen   int64  `json:"lastSeen"`
		Version    string `json:"version"`
		Config     struct {
			IPAssignments []string `json:"ipAssignments"`
		} `json:"config"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("invalid zerotier member list: %w", err)
	}
	out := make([]ZeroTierMember, 0, len(raw))
	for _, m := range raw {
		// Central lastSeen is a millisecond timestamp, normalized to RFC3339 (consistent with the M1 peers policy)
		lastSeen := ""
		if m.LastSeen > 0 {
			lastSeen = time.UnixMilli(m.LastSeen).UTC().Format(time.RFC3339)
		}
		out = append(out, ZeroTierMember{
			ID:         m.ID,
			Name:       m.Name,
			Authorized: m.Authorized,
			Online:     m.Online,
			IPs:        m.Config.IPAssignments,
			Version:    m.Version,
			LastSeen:   lastSeen,
		})
	}
	return out, nil
}

// SetMemberAuthorized authorizes / unauthorizes a member (POST body {authorized})
func (c *ZeroTierClient) SetMemberAuthorized(ctx context.Context, networkID, memberID string, authorized bool) error {
	body, _ := json.Marshal(map[string]bool{"authorized": authorized})
	_, err := doRequest(ctx, c.http, http.MethodPost,
		c.base+"/network/"+networkID+"/member/"+memberID, c.token, body)
	return err
}

// DeleteMember removes a member (a device can be re-authorized after re-joining, member id = node id unchanged)
func (c *ZeroTierClient) DeleteMember(ctx context.Context, networkID, memberID string) error {
	_, err := doRequest(ctx, c.http, http.MethodDelete,
		c.base+"/network/"+networkID+"/member/"+memberID, c.token, nil)
	return err
}

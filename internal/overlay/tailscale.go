package overlay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// ============ Tailscale (api.tailscale.com/api/v2) ============

// TailscaleClient is the Tailscale API v2 client (D12: empty tailnet = "-" default shorthand)
type TailscaleClient struct {
	token   string
	tailnet string
	base    string
	http    *http.Client
}

// NewTailscale creates a Tailscale client (production endpoint); empty tailnet takes "-"
func NewTailscale(token, tailnet string) *TailscaleClient {
	if tailnet == "" {
		tailnet = "-"
	}
	return &TailscaleClient{token: token, tailnet: tailnet, base: "https://api.tailscale.com/api/v2", http: &http.Client{Timeout: cloudTimeout}}
}

// NewTailscaleWithBase creates a client with an explicit endpoint (for httptest injection, D20)
func NewTailscaleWithBase(token, tailnet, base string) *TailscaleClient {
	c := NewTailscale(token, tailnet)
	c.base = base
	return c
}

// TailnetName returns the tailnet identifier in effect (for web display)
func (c *TailscaleClient) TailnetName() string { return c.tailnet }

// TailscaleDevice is a device (allow-list construction, D20)
type TailscaleDevice struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Addresses  []string `json:"addresses,omitempty"`
	User       string   `json:"user,omitempty"`
	OS         string   `json:"os,omitempty"`
	Authorized bool     `json:"authorized"`
	Online     bool     `json:"online"`
	KeyExpiry  string   `json:"keyExpiry,omitempty"`
	LastSeen   string   `json:"lastSeen,omitempty"`
}

// Devices fetches every device in the tailnet
func (c *TailscaleClient) Devices(ctx context.Context) ([]TailscaleDevice, error) {
	data, err := doRequest(ctx, c.http, http.MethodGet,
		c.base+"/tailnet/"+c.tailnet+"/devices", c.token, nil)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Devices []struct {
			ID         string   `json:"id"`
			Name       string   `json:"name"`
			Addresses  []string `json:"addresses"`
			User       string   `json:"user"`
			OS         string   `json:"os"`
			Authorized bool     `json:"authorized"`
			Online     bool     `json:"online"`
			KeyExpiry  string   `json:"keyExpiry"`
			LastSeen   string   `json:"lastSeen"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("invalid tailscale device list: %w", err)
	}
	out := make([]TailscaleDevice, 0, len(doc.Devices))
	for _, d := range doc.Devices {
		out = append(out, TailscaleDevice{
			ID:         d.ID,
			Name:       d.Name,
			Addresses:  d.Addresses,
			User:       d.User,
			OS:         d.OS,
			Authorized: d.Authorized,
			Online:     d.Online,
			KeyExpiry:  d.KeyExpiry,
			LastSeen:   d.LastSeen,
		})
	}
	return out, nil
}

// AuthorizeDevice authorizes a device (POST /device/{id}/authorize, no request body)
func (c *TailscaleClient) AuthorizeDevice(ctx context.Context, deviceID string) error {
	_, err := doRequest(ctx, c.http, http.MethodPost,
		c.base+"/device/"+deviceID+"/authorize", c.token, nil)
	return err
}

// DeleteDevice deletes a device (the device must log in again to rejoin the tailnet, more destructive than ZT removal)
func (c *TailscaleClient) DeleteDevice(ctx context.Context, deviceID string) error {
	_, err := doRequest(ctx, c.http, http.MethodDelete,
		c.base+"/device/"+deviceID, c.token, nil)
	return err
}

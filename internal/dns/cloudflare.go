// Package dns provides DNS provider API clients (M1: Cloudflare).
// The server connects directly to the external API (same outbound path as probe checks and notification channels); the agent is not involved.
// See docs/guide/dns-design.md.
package dns

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Zone a DNS managed zone (the source of truth on the Cloudflare side, not stored in the DB)
type Zone struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Status      string   `json:"status"`
	NameServers []string `json:"name_servers"`
}

// Record a DNS record
type Record struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
	Locked  bool   `json:"locked"`
}

// RecordInput create/update input (empty TTL = 1 = auto)
type RecordInput struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

// RecordsPage a paginated records result
type RecordsPage struct {
	Records   []Record `json:"records"`
	Page      int      `json:"page"`
	TotalPage int      `json:"total_pages"`
}

// Provider a DNS provider abstraction (further DNSPod/AlibabaCloud implementations only add to it)
type Provider interface {
	ListZones(ctx context.Context) ([]Zone, error)
	ListRecords(ctx context.Context, zoneID, recordType string, page int) (*RecordsPage, error)
	CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error)
	UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error)
	DeleteRecord(ctx context.Context, zoneID, recordID string) error
}

// AllowedTypes record type whitelist (D8)
var AllowedTypes = map[string]bool{
	"A": true, "AAAA": true, "CNAME": true, "MX": true,
	"TXT": true, "NS": true, "SRV": true, "CAA": true,
}

// ValidateInput input validation with the same rule on both ends (enforced here on the server, the Web form uses the same rule)
func ValidateInput(in RecordInput) error {
	in.Type = strings.ToUpper(strings.TrimSpace(in.Type))
	in.Name = strings.TrimSpace(in.Name)
	in.Content = strings.TrimSpace(in.Content)
	if !AllowedTypes[in.Type] {
		return fmt.Errorf("unsupported record type %q", in.Type)
	}
	if in.Name == "" || in.Content == "" {
		return fmt.Errorf("name and content are required")
	}
	// TTL 0/1 = auto (sent as 1 when left blank); all other values must be >= 60
	if in.TTL < 0 || (in.TTL > 1 && in.TTL < 60) {
		return fmt.Errorf("ttl must be 1 (auto) or >= 60")
	}
	return nil
}

// cloudflareProvider the Cloudflare API v4 implementation
type cloudflareProvider struct {
	token  string
	base   string
	client *http.Client
}

// NewCloudflare creates a Cloudflare client; returns nil when the token is empty (unconfigured semantics)
func NewCloudflare(token string) Provider {
	if token == "" {
		return nil
	}
	return &cloudflareProvider{
		token:  token,
		base:   "https://api.cloudflare.com/client/v4",
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

// NewCloudflareWithBase for testing: specify a base URL (httptest mock)
func NewCloudflareWithBase(token, base string) Provider {
	return &cloudflareProvider{
		token:  token,
		base:   base,
		client: &http.Client{Timeout: 5 * time.Second},
	}
}

// cfEnvelope the Cloudflare uniform response envelope
type cfEnvelope struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result json.RawMessage `json:"result"`
	// result_info (list endpoints only)
	ResultInfo *struct {
		Page       int `json:"page"`
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

// do sends a request and unwraps the envelope; non-2xx or success=false are all normalized to an error
// (the error message carries only the code/message returned by Cloudflare, never the token, D7)
func (p *cloudflareProvider) do(ctx context.Context, method, path string, body interface{}) (*cfEnvelope, error) {
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request: %w", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, reader)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cloudflare request: %w", err)
	}
	defer resp.Body.Close()
	var env cfEnvelope
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return nil, fmt.Errorf("decode cloudflare response (status %d): %w", resp.StatusCode, err)
	}
	if !env.Success {
		if len(env.Errors) > 0 {
			return nil, fmt.Errorf("cloudflare error %d: %s", env.Errors[0].Code, env.Errors[0].Message)
		}
		return nil, fmt.Errorf("cloudflare error (status %d)", resp.StatusCode)
	}
	return &env, nil
}

// ListZones fetches the zone list (per_page=50 single page, enough for personal use)
func (p *cloudflareProvider) ListZones(ctx context.Context) ([]Zone, error) {
	env, err := p.do(ctx, http.MethodGet, "/zones?per_page=50", nil)
	if err != nil {
		return nil, err
	}
	var zones []Zone
	if err := json.Unmarshal(env.Result, &zones); err != nil {
		return nil, fmt.Errorf("unmarshal zones: %w", err)
	}
	return zones, nil
}

// ListRecords fetches records paginated (recordType is an optional filter)
func (p *cloudflareProvider) ListRecords(ctx context.Context, zoneID, recordType string, page int) (*RecordsPage, error) {
	if page < 1 {
		page = 1
	}
	path := fmt.Sprintf("/zones/%s/dns_records?per_page=50&page=%d", zoneID, page)
	if recordType != "" {
		path += "&type=" + strings.ToUpper(recordType)
	}
	env, err := p.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var records []Record
	if err := json.Unmarshal(env.Result, &records); err != nil {
		return nil, fmt.Errorf("unmarshal records: %w", err)
	}
	out := &RecordsPage{Records: records, Page: page}
	if env.ResultInfo != nil {
		out.TotalPage = env.ResultInfo.TotalPages
	}
	return out, nil
}

// normalizeInput validates and normalizes (type uppercased, trimmed at both ends); TTL=0 is treated as 1 (auto)
func normalizeInput(in RecordInput) (RecordInput, error) {
	in.Type = strings.ToUpper(strings.TrimSpace(in.Type))
	in.Name = strings.TrimSpace(in.Name)
	in.Content = strings.TrimSpace(in.Content)
	if err := ValidateInput(in); err != nil {
		return in, err
	}
	if in.TTL == 0 {
		in.TTL = 1
	}
	return in, nil
}

// CreateRecord creates a record
func (p *cloudflareProvider) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	input, err := normalizeInput(input)
	if err != nil {
		return nil, err
	}
	env, err := p.do(ctx, http.MethodPost, "/zones/"+zoneID+"/dns_records", input)
	if err != nil {
		return nil, err
	}
	var rec Record
	if err := json.Unmarshal(env.Result, &rec); err != nil {
		return nil, fmt.Errorf("unmarshal record: %w", err)
	}
	return &rec, nil
}

// UpdateRecord updates a record (all fields)
func (p *cloudflareProvider) UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error) {
	input, err := normalizeInput(input)
	if err != nil {
		return nil, err
	}
	env, err := p.do(ctx, http.MethodPut, "/zones/"+zoneID+"/dns_records/"+recordID, input)
	if err != nil {
		return nil, err
	}
	var rec Record
	if err := json.Unmarshal(env.Result, &rec); err != nil {
		return nil, fmt.Errorf("unmarshal record: %w", err)
	}
	return &rec, nil
}

// DeleteRecord deletes a record
func (p *cloudflareProvider) DeleteRecord(ctx context.Context, zoneID, recordID string) error {
	_, err := p.do(ctx, http.MethodDelete, "/zones/"+zoneID+"/dns_records/"+recordID, nil)
	return err
}

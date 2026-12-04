package dns

// dnspod.go DNSPod (Tencent Cloud) provider: a hand-written form client connecting directly to dnsapi.cn,
// M2 D12. Isomorphic to cloudflare.go (hand-written net/http, testable with httptest); errors carry only
// status.code/message, the token never appears (D7). Zone.ID is the domain name itself (D14).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// dnsSubDomain full-name to subdomain semantics (shared by both APIs, D14): www.example.com→www,
// example.com or @→@; case-insensitive, a trailing dot is stripped. When the input is not a subdomain of zone,
// it is returned as-is and left to the API to error.
func dnsSubDomain(name, zone string) string {
	n := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	z := strings.ToLower(strings.TrimSpace(zone))
	if n == z || n == "" {
		return "@"
	}
	return strings.TrimSuffix(n, "."+z)
}

// dnsFullName subdomain semantics to full name (@→zone, www→www.zone), used by List output
func dnsFullName(sub, zone string) string {
	if sub == "@" || sub == "" {
		return zone
	}
	return sub + "." + zone
}

// dnspodMXContent splits MX/SRV content: the first word is the priority (DNSPod's separate mx field, D15).
// The remaining three SRV segments (weight port target) form the value as a whole.
func dnspodMXContent(recordType, content string) (priority string, value string, err error) {
	if recordType != "MX" && recordType != "SRV" {
		return "", content, nil
	}
	want := 2
	if recordType == "SRV" {
		want = 4
	}
	parts := strings.SplitN(content, " ", want)
	if len(parts) != want {
		return "", "", fmt.Errorf("%s content must have %d fields, got %q", strings.ToLower(recordType), want, content)
	}
	return parts[0], strings.Join(parts[1:], " "), nil
}

// dnspodJoinMX read side rejoins the "priority value" form
func dnspodJoinMX(recordType string, priority int, value string) string {
	if (recordType == "MX" || recordType == "SRV") && priority > 0 {
		return strconv.Itoa(priority) + " " + value
	}
	return value
}

const (
	dnspodDefaultBase = "https://dnsapi.cn"
	dnspodPageSize    = 50
	dnspodDomainBatch = 400 // Domain.List single-page cap (no pagination for personal use)
)

// New builds the DNS management client per dns.provider (M2 D11: shares the same
// provider key and credentials with ACME D13). Empty = cloudflare for backward compatibility; missing credentials return nil
// (server side applies a uniform 503 guidance semantics); an unknown provider also returns nil.
func New(provider, cloudflareToken, dnspodToken, aliAccessKey, aliSecretKey string) Provider {
	switch provider {
	case "", "cloudflare": // empty = cloudflare (backward compatible)
		return NewCloudflare(cloudflareToken)
	case "dnspod":
		return NewDNSPod(dnspodToken)
	case "alidns":
		return NewAliDNS(aliAccessKey, aliSecretKey)
	default:
		return nil
	}
}

// dnspodProvider the DNSPod implementation (login_token is the combined "ID,Token" format)
type dnspodProvider struct {
	loginToken string
	base       string
	client     *http.Client
}

// NewDNSPod creates a DNSPod client; returns nil when the token is empty (unconfigured semantics)
func NewDNSPod(loginToken string) Provider {
	if loginToken == "" {
		return nil
	}
	return &dnspodProvider{
		loginToken: loginToken,
		base:       dnspodDefaultBase,
		client:     &http.Client{Timeout: 15 * time.Second},
	}
}

// NewDNSPodWithBase for testing: specify a base URL (httptest mock)
func NewDNSPodWithBase(loginToken, base string) Provider {
	return &dnspodProvider{
		loginToken: loginToken,
		base:       base,
		client:     &http.Client{Timeout: 5 * time.Second},
	}
}

// dpEnvelope the DNSPod uniform response envelope; business data from list endpoints is decoded again via RawMessage
type dpEnvelope struct {
	Status struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"status"`
	Domains json.RawMessage `json:"domains"`
	Records json.RawMessage `json:"records"`
	Info    struct {
		RecordTotal int `json:"record_total"`
	} `json:"info"`
	Record json.RawMessage `json:"record"`
}

// dpRecord a DNSPod record entry (id is a string; mx carries the MX/SRV priority)
type dpRecord struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
	MX    int    `json:"mx"`
}

func (r dpRecord) toRecord(zoneID string) Record {
	return Record{
		ID:      r.ID,
		Type:    r.Type,
		Name:    dnsFullName(r.Name, zoneID),
		Content: dnspodJoinMX(r.Type, r.MX, r.Value),
		TTL:     r.TTL,
	}
}

// do sends a request and judges success by status.code; business data is decoded from the envelope by the caller
func (p *dnspodProvider) do(ctx context.Context, action string, form url.Values) (*dpEnvelope, error) {
	if form == nil {
		form = url.Values{}
	}
	form.Set("login_token", p.loginToken)
	form.Set("format", "json")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/"+action, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dnspod request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read dnspod response: %w", err)
	}
	var env dpEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode dnspod response (status %d): %w", resp.StatusCode, err)
	}
	if env.Status.Code != "1" {
		// DNSPod occasionally returns a response without status (gateway layer); fallback message
		if env.Status.Code == "" {
			return nil, fmt.Errorf("dnspod error (status %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return nil, fmt.Errorf("dnspod error %s: %s", env.Status.Code, env.Status.Message)
	}
	return &env, nil
}

// ListZones fetches the domain list (single page of 400, enough for personal use); Zone.ID is the domain name (D14)
func (p *dnspodProvider) ListZones(ctx context.Context) ([]Zone, error) {
	env, err := p.do(ctx, "Domain.List", url.Values{
		"offset": {"0"},
		"length": {strconv.Itoa(dnspodDomainBatch)},
	})
	if err != nil {
		return nil, err
	}
	var domains []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(env.Domains, &domains); err != nil {
		return nil, fmt.Errorf("unmarshal domains: %w", err)
	}
	zones := make([]Zone, 0, len(domains))
	for _, d := range domains {
		zones = append(zones, Zone{ID: d.Name, Name: d.Name, Status: "active"})
	}
	return zones, nil
}

// ListRecords fetches records paginated (offset/length paging + server-side record_type filter)
func (p *dnspodProvider) ListRecords(ctx context.Context, zoneID, recordType string, page int) (*RecordsPage, error) {
	if page < 1 {
		page = 1
	}
	form := url.Values{
		"domain": {zoneID},
		"offset": {strconv.Itoa((page - 1) * dnspodPageSize)},
		"length": {strconv.Itoa(dnspodPageSize)},
	}
	if recordType != "" {
		form.Set("record_type", strings.ToUpper(recordType))
	}
	env, err := p.do(ctx, "Record.List", form)
	if err != nil {
		return nil, err
	}
	var records []dpRecord
	if err := json.Unmarshal(env.Records, &records); err != nil {
		return nil, fmt.Errorf("unmarshal records: %w", err)
	}
	out := &RecordsPage{Records: make([]Record, 0, len(records)), Page: page}
	for _, r := range records {
		out.Records = append(out.Records, r.toRecord(zoneID))
	}
	out.TotalPage = (env.Info.RecordTotal + dnspodPageSize - 1) / dnspodPageSize
	if out.TotalPage < 1 {
		out.TotalPage = 1
	}
	return out, nil
}

// dnspodRecordForm the shared Create/Modify form: subdomain + type + default line +
// MX/SRV split/join + TTL (omitted when 1=auto, letting the API apply its default, D15)
func dnspodRecordForm(zoneID string, in RecordInput, form url.Values) error {
	form.Set("domain", zoneID)
	form.Set("sub_domain", dnsSubDomain(in.Name, zoneID))
	form.Set("record_type", in.Type)
	form.Set("record_line", "默认") // smart line editing is fixed to default (M2 does not handle lines)
	priority, value, err := dnspodMXContent(in.Type, in.Content)
	if err != nil {
		return err
	}
	form.Set("value", value)
	if priority != "" {
		form.Set("mx", priority)
	}
	if in.TTL > 1 {
		form.Set("ttl", strconv.Itoa(in.TTL))
	}
	return nil
}

// CreateRecord creates a record
func (p *dnspodProvider) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	input, err := normalizeInput(input)
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	if err := dnspodRecordForm(zoneID, input, form); err != nil {
		return nil, err
	}
	env, err := p.do(ctx, "Record.Create", form)
	if err != nil {
		return nil, err
	}
	var r dpRecord
	if err := json.Unmarshal(env.Record, &r); err != nil {
		return nil, fmt.Errorf("unmarshal record: %w", err)
	}
	rec := r.toRecord(zoneID)
	rec.TTL = input.TTL // when the ttl param is omitted the API returns a default; echo the request semantics
	return &rec, nil
}

// UpdateRecord updates a record (all fields)
func (p *dnspodProvider) UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error) {
	input, err := normalizeInput(input)
	if err != nil {
		return nil, err
	}
	form := url.Values{"record_id": {recordID}}
	if err := dnspodRecordForm(zoneID, input, form); err != nil {
		return nil, err
	}
	if _, err := p.do(ctx, "Record.Modify", form); err != nil {
		return nil, err
	}
	return &Record{ID: recordID, Type: input.Type, Name: input.Name, Content: input.Content, TTL: input.TTL}, nil
}

// DeleteRecord deletes a record
func (p *dnspodProvider) DeleteRecord(ctx context.Context, zoneID, recordID string) error {
	_, err := p.do(ctx, "Record.Remove", url.Values{
		"domain":    {zoneID},
		"record_id": {recordID},
	})
	return err
}

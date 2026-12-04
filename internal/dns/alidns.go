package dns

// alidns.go is the Alibaba Cloud DNS provider: a hand-written RPC V1 signed client connecting straight to
// alidns.aliyuncs.com (GET query), M2 D13. The SDK (tea stack) makes httptest
// endpoint injection hard; hand-written signing costs ~40 lines for full-path testability and three-client isomorphism.
// Zone.ID is the domain name itself (D14); MX/SRV Priority is a separate parameter (D15).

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

	"github.com/cuihairu/cockpit/internal/alisign"
)

const (
	aliDefaultBase = "https://alidns.aliyuncs.com"
	aliAPIVersion  = "2015-01-09"
	aliPageSize    = 50
)

// aliProvider is the Alibaba Cloud implementation (RPC V1 signing)
type aliProvider struct {
	accessKey string
	secretKey string
	base      string
	client    *http.Client
}

// NewAliDNS creates an Alibaba Cloud client; if either key is empty it returns nil (not-configured semantics)
func NewAliDNS(accessKey, secretKey string) Provider {
	if accessKey == "" || secretKey == "" {
		return nil
	}
	return &aliProvider{
		accessKey: accessKey,
		secretKey: secretKey,
		base:      aliDefaultBase,
		client:    &http.Client{Timeout: 15 * time.Second},
	}
}

// NewAliDNSWithBase is for tests: specifies the base URL (httptest server)
func NewAliDNSWithBase(accessKey, secretKey, base string) Provider {
	return &aliProvider{
		accessKey: accessKey,
		secretKey: secretKey,
		base:      base,
		client:    &http.Client{Timeout: 5 * time.Second},
	}
}

// do builds the common parameters, signs and sends the GET; callers decode the business data. Any non-200 is normalized to
// an error (the error message only carries the Code/Message returned by Alibaba Cloud, never AccessKey/secret, D7)
func (p *aliProvider) do(ctx context.Context, action string, params url.Values) ([]byte, error) {
	if params == nil {
		params = url.Values{}
	}
	params.Set("Action", action)
	params.Set("Format", "json")
	params.Set("Version", aliAPIVersion)
	params.Set("AccessKeyId", p.accessKey)
	params.Set("SignatureMethod", "HMAC-SHA1")
	params.Set("SignatureVersion", "1.0")
	params.Set("SignatureNonce", alisign.Nonce())
	params.Set("Timestamp", time.Now().UTC().Format("2006-01-02T15:04:05Z"))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/?"+alisign.SignQuery(p.secretKey, params), nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("alidns request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read alidns response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// RPC error response: {"RequestId","Code","Message",...}
		var e struct {
			Code    string `json:"Code"`
			Message string `json:"Message"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(body))
		}
		if e.Code != "" {
			return nil, fmt.Errorf("alidns error %s: %s", e.Code, e.Message)
		}
		return nil, fmt.Errorf("alidns error: %s", e.Message)
	}
	return body, nil
}

// ListZones fetches the domain list (50 per page, enough for personal scenarios); Zone.ID is the domain (D14)
func (p *aliProvider) ListZones(ctx context.Context) ([]Zone, error) {
	body, err := p.do(ctx, "DescribeDomains", url.Values{
		"PageSize":   {"50"},
		"PageNumber": {"1"},
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Domains struct {
			Domain []struct {
				DomainName string `json:"DomainName"`
			} `json:"Domain"`
		} `json:"Domains"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal domains: %w", err)
	}
	zones := make([]Zone, 0, len(resp.Domains.Domain))
	for _, d := range resp.Domains.Domain {
		zones = append(zones, Zone{ID: d.DomainName, Name: d.DomainName, Status: "active"})
	}
	return zones, nil
}

// ListRecords fetches records with paging; DescribeDomainRecords has no exact type filter parameter,
// so recordType is filtered client-side (TotalPage is still computed over the full set, which may page into an empty page)
func (p *aliProvider) ListRecords(ctx context.Context, zoneID, recordType string, page int) (*RecordsPage, error) {
	if page < 1 {
		page = 1
	}
	body, err := p.do(ctx, "DescribeDomainRecords", url.Values{
		"DomainName": {zoneID},
		"PageNumber": {strconv.Itoa(page)},
		"PageSize":   {strconv.Itoa(aliPageSize)},
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Records struct {
			TotalCount int         `json:"TotalCount"`
			Record     []aliRecord `json:"Record"`
		} `json:"Records"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal records: %w", err)
	}
	out := &RecordsPage{Records: make([]Record, 0, len(resp.Records.Record)), Page: page}
	for _, r := range resp.Records.Record {
		if recordType != "" && r.Type != strings.ToUpper(recordType) {
			continue
		}
		out.Records = append(out.Records, r.toRecord(zoneID))
	}
	out.TotalPage = (resp.Records.TotalCount + aliPageSize - 1) / aliPageSize
	if out.TotalPage < 1 {
		out.TotalPage = 1
	}
	return out, nil
}

// aliRecord is an Alibaba Cloud record entry (RR carries subdomain semantics; Priority is only set for MX/SRV)
type aliRecord struct {
	RecordId string `json:"RecordId"`
	Type     string `json:"Type"`
	RR       string `json:"RR"`
	Value    string `json:"Value"`
	TTL      int64  `json:"TTL"`
	Priority *int64 `json:"Priority"`
}

func (r aliRecord) toRecord(zoneID string) Record {
	rec := Record{
		ID:      r.RecordId,
		Type:    r.Type,
		Name:    dnsFullName(r.RR, zoneID),
		Content: r.Value,
		TTL:     int(r.TTL),
	}
	if (r.Type == "MX" || r.Type == "SRV") && r.Priority != nil && *r.Priority > 0 {
		rec.Content = strconv.FormatInt(*r.Priority, 10) + " " + r.Value
	}
	return rec
}

// aliRecordValue splits MX/SRV content: the leading priority word goes into the Priority parameter (Alibaba Cloud
// SRV value is the three-part "weight port target", D15)
func aliRecordValue(params url.Values, in RecordInput) error {
	if in.Type != "MX" && in.Type != "SRV" {
		params.Set("Value", in.Content)
		return nil
	}
	priority, value, err := dnspodMXContent(in.Type, in.Content)
	if err != nil {
		return err
	}
	params.Set("Value", value)
	params.Set("Priority", priority)
	return nil
}

// CreateRecord creates a record
func (p *aliProvider) CreateRecord(ctx context.Context, zoneID string, input RecordInput) (*Record, error) {
	input, err := normalizeInput(input)
	if err != nil {
		return nil, err
	}
	params := url.Values{
		"DomainName": {zoneID},
		"RR":         {dnsSubDomain(input.Name, zoneID)},
		"Type":       {input.Type},
	}
	if err := aliRecordValue(params, input); err != nil {
		return nil, err
	}
	if input.TTL > 1 {
		params.Set("TTL", strconv.Itoa(input.TTL))
	}
	body, err := p.do(ctx, "AddDomainRecord", params)
	if err != nil {
		return nil, err
	}
	var resp struct {
		RecordId string `json:"RecordId"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal record: %w", err)
	}
	return &Record{ID: resp.RecordId, Type: input.Type, Name: input.Name, Content: input.Content, TTL: input.TTL}, nil
}

// UpdateRecord updates a record (all fields)
func (p *aliProvider) UpdateRecord(ctx context.Context, zoneID, recordID string, input RecordInput) (*Record, error) {
	input, err := normalizeInput(input)
	if err != nil {
		return nil, err
	}
	params := url.Values{
		"RecordId": {recordID},
		"RR":       {dnsSubDomain(input.Name, zoneID)},
		"Type":     {input.Type},
	}
	if err := aliRecordValue(params, input); err != nil {
		return nil, err
	}
	if input.TTL > 1 {
		params.Set("TTL", strconv.Itoa(input.TTL))
	}
	if _, err := p.do(ctx, "UpdateDomainRecord", params); err != nil {
		return nil, err
	}
	return &Record{ID: recordID, Type: input.Type, Name: input.Name, Content: input.Content, TTL: input.TTL}, nil
}

// DeleteRecord deletes a record
func (p *aliProvider) DeleteRecord(ctx context.Context, zoneID, recordID string) error {
	_, err := p.do(ctx, "DeleteDomainRecord", url.Values{"RecordId": {recordID}})
	return err
}

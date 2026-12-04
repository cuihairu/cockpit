// Package wsman provides the WS-Management Identify probe (DMTF WS-Management
// Identity 1.0: a single unauthenticated SOAP round-trip), shared by the AMT/DASH probe line.
// Boundary: this package does only the Identify discovery surface; the operational surface (SOAP Enumerate/Get/Put, which needs
// auth) lands with each vendor's operation piece and is not preset here.
package wsman

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// identifyAction is the Identify action URI of WS-Management Identity 1.0.
const identifyAction = "http://schemas.dmtf.org/wbem/wsman/identity/1/wsidentity"

// identifyRequest is the Identify request envelope for SOAP 1.2 + WS-Addressing
// (empty Body, the action lives in the Header; the implementation sends the 2005/08 addressing namespace, compatible with 2004/08 endpoints).
const identifyRequest = `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:a="http://www.w3.org/2005/08/addressing"><s:Header><a:Action>` + identifyAction + `</a:Action></s:Header><s:Body/></s:Envelope>`

// identifyTimeout the default timeout for one Identify round.
const identifyTimeout = 5 * time.Second

// Options the probe client configuration.
type Options struct {
	// Client injectable (tests use an httptest server over http); nil uses the default client.
	Client *http.Client
}

// Client the WS-Management Identify client.
type Client struct {
	client *http.Client
}

// New constructs the Identify client.
func New(opts Options) *Client {
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: identifyTimeout}
	}
	return &Client{client: opts.Client}
}

// IdentifyResponse takes only the discovery-surface fields (product vendor identification is matched by each Provider itself).
type IdentifyResponse struct {
	ProductVendor   string
	ProductName     string
	ProductVersion  string
	ProtocolVersion string
}

// decode decodes by local name (namespace-prefix drift does not matter: implementations use s:/a:/w: inconsistently).
type decode struct {
	Body struct {
		IdentifyResponse struct {
			ProductVendor   string `xml:"ProductVendor"`
			ProductName     string `xml:"ProductName"`
			ProductVersion  string `xml:"ProductVersion"`
			ProtocolVersion string `xml:"ProtocolVersion"`
		} `xml:"IdentifyResponse"`
	} `xml:"Body"`
}

// Identify sends one unauthenticated Identify to baseURL.
// status==0 means transport-layer failure (err non-nil); non-2xx returns the status code and an error;
// 2xx but not an IdentifyResponse document (no product fields at all) returns the status code and a decode error.
func (c *Client) Identify(ctx context.Context, baseURL string) (IdentifyResponse, int, error) {
	url := strings.TrimRight(baseURL, "/") + "/wsman"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte(identifyRequest)))
	if err != nil {
		return IdentifyResponse{}, 0, err
	}
	req.Header.Set("Content-Type", "application/soap+xml; charset=UTF-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return IdentifyResponse{}, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return IdentifyResponse{}, resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return IdentifyResponse{}, resp.StatusCode, fmt.Errorf("wsman: endpoint status %d", resp.StatusCode)
	}

	var doc decode
	if err := xml.Unmarshal(body, &doc); err != nil {
		return IdentifyResponse{}, resp.StatusCode, fmt.Errorf("wsman: not a wsman identify response: %w", err)
	}
	ir := doc.Body.IdentifyResponse
	if ir.ProductName == "" && ir.ProductVendor == "" && ir.ProductVersion == "" && ir.ProtocolVersion == "" {
		return IdentifyResponse{}, resp.StatusCode, fmt.Errorf("wsman: 2xx body lacks IdentifyResponse product fields, not a wsman endpoint")
	}
	return IdentifyResponse{
		ProductVendor:   ir.ProductVendor,
		ProductName:     ir.ProductName,
		ProductVersion:  ir.ProductVersion,
		ProtocolVersion: ir.ProtocolVersion,
	}, resp.StatusCode, nil
}

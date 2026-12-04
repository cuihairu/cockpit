// Package aliyun implements the Aliyun ECS ComputeProvider adapter: a hand-written RPC V1 client
// (signing reuses internal/alisign) connects directly to ecs.aliyuncs.com (GET query); design at
// docs/design/cloud-provider.md slice 3. The SDK (tea stack) makes it hard to inject an httptest endpoint,
// so a hand-written client buys full-chain testability (same as internal/dns convention).
// Quota/Billing sub-slice not landed: the quota service contract is unverified against a real account, so nothing is fabricated (unlocked with slice 4 acceptance).
package aliyun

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
	"github.com/cuihairu/cockpit/internal/cloud"
)

const (
	apiVersion  = "2014-05-26"
	defaultBase = "https://ecs.aliyuncs.com"
	pageSize    = 100
	maxPages    = 100
)

// Provider is the Aliyun ECS adapter (cloud.ComputeProvider).
type Provider struct {
	accessKey string
	secretKey string
	region    string
	base      string
	client    *http.Client
}

// New creates the adapter; returns nil if accessKey/secretKey/region is empty (unconfigured semantics),
// and the wiring layer skips registration accordingly, same as the internal/dns convention. region
// is the default region for list queries and creation (the ECS API carries RegionId per request, with no account-level global list).
func New(accessKey, secretKey, region string) *Provider {
	if accessKey == "" || secretKey == "" || region == "" {
		return nil
	}
	return &Provider{
		accessKey: accessKey,
		secretKey: secretKey,
		region:    region,
		base:      defaultBase,
		client:    &http.Client{Timeout: 15 * time.Second},
	}
}

// NewWithBase is for testing: specifies the base URL (httptest server).
func NewWithBase(accessKey, secretKey, region, base string) *Provider {
	return &Provider{
		accessKey: accessKey,
		secretKey: secretKey,
		region:    region,
		base:      base,
		client:    &http.Client{Timeout: 5 * time.Second},
	}
}

// Identity is the vendor identifier.
func (p *Provider) Identity() cloud.ProviderIdentity {
	return cloud.ProviderIdentity{
		Vendor:      "aliyun",
		DisplayName: "阿里云 ECS",
		Regions:     []string{p.region},
	}
}

// Capabilities declares only compute in this slice; quota/billing is declared after the sub-slice lands
// (registry fail-closed: declaring validates the implementation, see internal/cloud/registry.go).
func (p *Provider) Capabilities() []cloud.Capability {
	return []cloud.Capability{cloud.CapabilityCompute}
}

// ecsInstance is a DescribeInstances entry (only the fields needed by the adapter).
type ecsInstance struct {
	InstanceId         string `json:"InstanceId"`
	InstanceName       string `json:"InstanceName"`
	Status             string `json:"Status"`
	InstanceType       string `json:"InstanceType"`
	ZoneId             string `json:"ZoneId"`
	RegionId           string `json:"RegionId"`
	InstanceChargeType string `json:"InstanceChargeType"`
	SpotStrategy       string `json:"SpotStrategy"`
}

// instancesResponse is the DescribeInstances response (shared by list and by-ID lookup).
type instancesResponse struct {
	TotalCount int `json:"TotalCount"`
	Instances  struct {
		Instance []ecsInstance `json:"Instance"`
	} `json:"Instances"`
}

// mapInstance normalizes the resource model. AccountID is left empty: account ownership is filled by the wiring layer from
// cloud_accounts; the adapter does not guess. Status maps only the raw values of the vendor's documented
// enums; transitional states (Starting/Stopping/Rebooting) map to unknown with the raw value preserved,
// never inferred. BillingContinues is filled only from billing facts: monthly keeps billing until expiry, independent of
// power state; on-demand instances stop compute fees after shutdown (disk billed separately), not inferred as continuing.
func mapInstance(e ecsInstance) cloud.Instance {
	return cloud.Instance{
		NativeID:         e.InstanceId,
		Name:             e.InstanceName,
		Region:           e.RegionId,
		Zone:             e.ZoneId,
		Spec:             e.InstanceType,
		Status:           mapStatus(e.Status),
		BillingMode:      mapBilling(e.InstanceChargeType, e.SpotStrategy),
		BillingContinues: e.InstanceChargeType == "PrePaid",
		RawVendorStatus:  e.Status,
	}
}

// mapStatus vendor status → unified enum; undocumented values are unknown.
func mapStatus(s string) cloud.InstanceStatus {
	switch s {
	case "Pending":
		return cloud.InstanceCreating
	case "Running":
		return cloud.InstanceRunning
	case "Stopped":
		return cloud.InstanceStopped
	case "Deleting":
		return cloud.InstanceDeleting
	default:
		return cloud.InstanceUnknown
	}
}

// mapBilling billing mode: when SpotStrategy carries evidence of bidding, classify as spot first; then by
// InstanceChargeType (documented enums only PrePaid/PostPaid, default on-demand).
func mapBilling(charge, spotStrategy string) cloud.BillingMode {
	switch {
	case spotStrategy == "SpotWithPrice" || spotStrategy == "SpotAsPriceGo":
		return cloud.BillingSpot
	case charge == "PrePaid":
		return cloud.BillingPrepaid
	default:
		return cloud.BillingOnDemand
	}
}

// do builds common parameters and signs, then issues a GET; business data is decoded by the caller. Non-200 is
// normalized to error (the message carries only the Code/Message returned by Aliyun, never AccessKey/secret, D7).
func (p *Provider) do(ctx context.Context, action string, params url.Values) ([]byte, error) {
	params.Set("Action", action)
	params.Set("Format", "json")
	params.Set("Version", apiVersion)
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
		return nil, fmt.Errorf("ecs request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read ecs response: %w", err)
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
			return nil, fmt.Errorf("ecs error %s: %s", e.Code, e.Message)
		}
		return nil, fmt.Errorf("ecs error: %s", e.Message)
	}
	return body, nil
}

// ListInstances pages through all ECS instances in the region (page size 100). A vendor pagination anomaly
// (non-empty pages but TotalCount never satisfied) trips the page-limit circuit breaker with an error rather than silently truncating.
func (p *Provider) ListInstances(ctx context.Context) ([]cloud.Instance, error) {
	var out []cloud.Instance
	for page := 1; page <= maxPages; page++ {
		body, err := p.do(ctx, "DescribeInstances", url.Values{
			"RegionId":   {p.region},
			"PageSize":   {strconv.Itoa(pageSize)},
			"PageNumber": {strconv.Itoa(page)},
		})
		if err != nil {
			return nil, err
		}
		var resp instancesResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("unmarshal instances: %w", err)
		}
		for _, it := range resp.Instances.Instance {
			out = append(out, mapInstance(it))
		}
		if len(resp.Instances.Instance) == 0 || len(out) >= resp.TotalCount {
			return out, nil
		}
	}
	return nil, fmt.Errorf("ecs describe instances: pagination exceeded %d pages", maxPages)
}

// getInstance fetches exactly one by ID (the InstanceIds JSON array of DescribeInstances).
func (p *Provider) getInstance(ctx context.Context, id string) (ecsInstance, bool, error) {
	ids, _ := json.Marshal([]string{id})
	body, err := p.do(ctx, "DescribeInstances", url.Values{
		"RegionId":    {p.region},
		"InstanceIds": {string(ids)},
	})
	if err != nil {
		return ecsInstance{}, false, err
	}
	var resp instancesResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return ecsInstance{}, false, fmt.Errorf("unmarshal instances: %w", err)
	}
	if len(resp.Instances.Instance) == 0 {
		return ecsInstance{}, false, nil
	}
	return resp.Instances.Instance[0], true, nil
}

// CreateInstance issues RunInstances (single instance). Missing required fields are rejected client-side
// without a vendor request; spot goes SpotAsPriceGo (system-priced, no price-limit parameters).
func (p *Provider) CreateInstance(ctx context.Context, spec cloud.InstanceSpec) (cloud.Operation, error) {
	region := spec.Region
	if region == "" {
		region = p.region
	}
	if spec.Spec == "" {
		return cloud.Operation{}, fmt.Errorf("ecs create: instance type (spec) is required")
	}
	if spec.ImageID == "" {
		return cloud.Operation{}, fmt.Errorf("ecs create: image id is required")
	}
	if spec.SecurityGroupID == "" {
		return cloud.Operation{}, fmt.Errorf("ecs create: security group id is required")
	}
	params := url.Values{
		"RegionId":           {region},
		"InstanceType":       {spec.Spec},
		"ImageId":            {spec.ImageID},
		"SecurityGroupId":    {spec.SecurityGroupID},
		"InstanceChargeType": {"PostPaid"},
	}
	if spec.BillingMode == cloud.BillingPrepaid {
		params.Set("InstanceChargeType", "PrePaid")
	}
	if spec.BillingMode == cloud.BillingSpot {
		params.Set("SpotStrategy", "SpotAsPriceGo")
	}
	if spec.Zone != "" {
		params.Set("ZoneId", spec.Zone)
	}
	if spec.Name != "" {
		params.Set("InstanceName", spec.Name)
	}
	body, err := p.do(ctx, "RunInstances", params)
	if err != nil {
		return cloud.Operation{}, err
	}
	var resp struct {
		RequestId      string `json:"RequestId"`
		InstanceIdSets struct {
			InstanceId []string `json:"InstanceId"`
		} `json:"InstanceIdSets"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return cloud.Operation{}, fmt.Errorf("unmarshal run instances: %w", err)
	}
	if len(resp.InstanceIdSets.InstanceId) == 0 {
		return cloud.Operation{}, fmt.Errorf("ecs create: response carries no instance id")
	}
	op := cloud.NewOperation(cloud.OperationCreate, resp.RequestId, time.Now().UTC())
	op.NativeID = resp.InstanceIdSets.InstanceId[0]
	return op, nil
}

// StartInstance is asynchronous power-on (ECS StartInstance).
func (p *Provider) StartInstance(ctx context.Context, id string) (cloud.Operation, error) {
	return p.instanceAction(ctx, cloud.OperationStart, "StartInstance", id)
}

// StopInstance is asynchronous power-off (ECS StopInstance, default is a safe shutdown without ForceStop).
func (p *Provider) StopInstance(ctx context.Context, id string) (cloud.Operation, error) {
	return p.instanceAction(ctx, cloud.OperationStop, "StopInstance", id)
}

// DeleteInstance is asynchronous release (ECS DeleteInstance, without Force).
func (p *Provider) DeleteInstance(ctx context.Context, id string) (cloud.Operation, error) {
	return p.instanceAction(ctx, cloud.OperationDelete, "DeleteInstance", id)
}

// instanceAction handles single-instance actions: ECS start/stop/delete are isomorphic (InstanceId → RequestId);
// errors are returned synchronously (acceptance means no error), and the terminal state is advanced by GetOperation polling the instance status.
func (p *Provider) instanceAction(ctx context.Context, kind cloud.OperationKind, action, id string) (cloud.Operation, error) {
	if id == "" {
		return cloud.Operation{}, fmt.Errorf("ecs %s: instance id is required", kind)
	}
	body, err := p.do(ctx, action, url.Values{"InstanceId": {id}})
	if err != nil {
		return cloud.Operation{}, err
	}
	var resp struct {
		RequestId string `json:"RequestId"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return cloud.Operation{}, fmt.Errorf("unmarshal %s: %w", action, err)
	}
	op := cloud.NewOperation(kind, resp.RequestId, time.Now().UTC())
	op.NativeID = id
	return op, nil
}

// GetOperation polls to advance operation status. ECS has no task-query API, so it infers from the target instance status:
// create=succeeds once the instance appears; start=Running; stop=Stopped; delete=succeeds once it is not found.
// Until the terminal state it reports running. ECS failure is synchronous at request time (do reports an error on non-200),
// so this side never fabricates a failed state.
func (p *Provider) GetOperation(ctx context.Context, op cloud.Operation) (cloud.Operation, error) {
	if op.IsTerminal() {
		return op, nil
	}
	if op.Kind != cloud.OperationCreate && op.Kind != cloud.OperationStart &&
		op.Kind != cloud.OperationStop && op.Kind != cloud.OperationDelete {
		return op, fmt.Errorf("ecs get operation: unknown operation kind %q", op.Kind)
	}
	it, found, err := p.getInstance(ctx, op.NativeID)
	if err != nil {
		return op, err
	}
	var done bool
	switch op.Kind {
	case cloud.OperationCreate:
		done = found
	case cloud.OperationStart:
		done = found && it.Status == "Running"
	case cloud.OperationStop:
		done = found && it.Status == "Stopped"
	default: // delete (the kinds above already narrow to four)
		done = !found
	}
	cur := op
	if cur.Status == cloud.OperationPending {
		// pending → running is always legal (terminal states were excluded above); the error branch is unreachable.
		cur, _ = cur.WithStatus(cloud.OperationRunning, time.Now().UTC())
	}
	if !done {
		return cur, nil
	}
	// running → succeeded is always legal (same as above).
	finished, _ := cur.MarkSucceeded(cur.NativeID, time.Now().UTC())
	return finished, nil
}

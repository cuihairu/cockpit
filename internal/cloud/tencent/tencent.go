// Package tencent implements the Tencent Cloud CVM ComputeProvider adapter: a hand-written API 3.0
// client (signing reuses internal/tcsign) connects directly to cvm.tencentcloudapi.com (POST JSON, region via
// the X-TC-Region header); design at docs/design/cloud-provider.md slice 4, same approach as Aliyun.
// The SDK makes httptest injection hard, so a hand-written client buys full-chain testability.
// Quota/Billing sub-slice not landed: the quota service contract is unverified against a real account, so nothing is fabricated (unlocked with slice 4 acceptance).
package tencent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/cloud"
	"github.com/cuihairu/cockpit/internal/tcsign"
)

const (
	apiVersion  = "2017-03-12"
	service     = "cvm"
	defaultBase = "https://cvm.tencentcloudapi.com"
	pageSize    = 100
	maxPages    = 100
)

// Provider is the Tencent Cloud CVM adapter (cloud.ComputeProvider).
type Provider struct {
	secretID  string
	secretKey string
	region    string
	base      string
	client    *http.Client
}

// New creates the adapter; returns nil if secretID/secretKey/region is empty (unconfigured
// semantics), and the wiring layer skips registration accordingly, same as the internal/dns and aliyun convention. region
// is the default region for list queries and creation (the CVM API carries the region via the X-TC-Region header, with no account-level global list).
func New(secretID, secretKey, region string) *Provider {
	if secretID == "" || secretKey == "" || region == "" {
		return nil
	}
	return &Provider{
		secretID:  secretID,
		secretKey: secretKey,
		region:    region,
		base:      defaultBase,
		client:    &http.Client{Timeout: 15 * time.Second},
	}
}

// NewWithBase is for testing: specifies the base URL (httptest server).
func NewWithBase(secretID, secretKey, region, base string) *Provider {
	return &Provider{
		secretID:  secretID,
		secretKey: secretKey,
		region:    region,
		base:      base,
		client:    &http.Client{Timeout: 5 * time.Second},
	}
}

// Identity is the vendor identifier.
func (p *Provider) Identity() cloud.ProviderIdentity {
	return cloud.ProviderIdentity{
		Vendor:      "tencent",
		DisplayName: "腾讯云 CVM",
		Regions:     []string{p.region},
	}
}

// Capabilities declares only compute in this slice; quota/billing is declared after the sub-slice lands
// (registry fail-closed: declaring validates the implementation, see internal/cloud/registry.go).
func (p *Provider) Capabilities() []cloud.Capability {
	return []cloud.Capability{cloud.CapabilityCompute}
}

// cvmInstance is a DescribeInstances entry (only the fields needed by the adapter).
type cvmInstance struct {
	InstanceId    string `json:"InstanceId"`
	InstanceName  string `json:"InstanceName"`
	InstanceState string `json:"InstanceState"`
	InstanceType  string `json:"InstanceType"`
	ChargeType    string `json:"ChargeType"`
	Placement     struct {
		Zone string `json:"Zone"`
	} `json:"Placement"`
}

// mapInstance normalizes the resource model. AccountID is left empty: account ownership is filled by the wiring layer from
// cloud_accounts; the adapter does not guess. Region takes the queried region (CVM entries carry no region, and
// DescribeInstances is a region-scoped query, so it is not inferred). Status maps only the raw values of the
// vendor's documented enums; transitional states (STARTING/STOPPING/REBOOTING/SHUTDOWN) and abnormal states
// (LAUNCH_FAILED) map to unknown with the raw value preserved, never inferred. BillingContinues is filled only
// from billing facts: PREPAID keeps billing until expiry, independent of power state.
func mapInstance(e cvmInstance, region string) cloud.Instance {
	return cloud.Instance{
		NativeID:         e.InstanceId,
		Name:             e.InstanceName,
		Region:           region,
		Zone:             e.Placement.Zone,
		Spec:             e.InstanceType,
		Status:           mapState(e.InstanceState),
		BillingMode:      mapBilling(e.ChargeType),
		BillingContinues: e.ChargeType == "PREPAID",
		RawVendorStatus:  e.InstanceState,
	}
}

// mapState vendor status → unified enum; undocumented values are unknown.
func mapState(s string) cloud.InstanceStatus {
	switch s {
	case "PENDING":
		return cloud.InstanceCreating
	case "RUNNING":
		return cloud.InstanceRunning
	case "STOPPED":
		return cloud.InstanceStopped
	case "TERMINATING":
		return cloud.InstanceDeleting
	default:
		return cloud.InstanceUnknown
	}
}

// mapBilling billing mode: documented enums PREPAID/SPOTPAID/POSTPAID_BY_HOUR, default is on-demand.
func mapBilling(charge string) cloud.BillingMode {
	switch charge {
	case "PREPAID":
		return cloud.BillingPrepaid
	case "SPOTPAID":
		return cloud.BillingSpot
	default:
		return cloud.BillingOnDemand
	}
}

// do builds the TC3 signature and issues a POST in parallel; it returns the unwrapped, error-free Response body.
// Non-200 and 200 carrying an Error are both normalized to error (the message carries only the Code/Message
// returned by Tencent Cloud, never the secret, D7). The region is given by the caller per request semantics
// (queried region for lists, overridable for creation) and joins the signature via the X-TC-Region header.
func (p *Provider) do(ctx context.Context, action, region string, payload []byte) (json.RawMessage, error) {
	// host participates in the signature (TC3 signs the content-type/host/x-tc-action three headers); take the Host
	// actually sent: the default endpoint is cvm.tencentcloudapi.com, the test endpoint is 127.0.0.1:port.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	ts := time.Now().Unix()
	auth := tcsign.Authorization(p.secretID, p.secretKey, service, req.URL.Host, action, ts, payload)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("X-TC-Action", action)
	req.Header.Set("X-TC-Version", apiVersion)
	req.Header.Set("X-TC-Region", region)
	req.Header.Set("X-TC-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("Authorization", auth)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cvm request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read cvm response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Response struct {
				Error struct {
					Code    string `json:"Code"`
					Message string `json:"Message"`
				} `json:"Error"`
			} `json:"Response"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Response.Error.Code != "" {
			return nil, fmt.Errorf("cvm error %s: %s", e.Response.Error.Code, e.Response.Error.Message)
		}
		return nil, fmt.Errorf("cvm error: %s", strings.TrimSpace(string(body)))
	}
	// 200 is also checked for Response.Error: some products wrap failure in the 200 response body, fail-closed.
	var env struct {
		Response json.RawMessage `json:"Response"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("unmarshal cvm response: %w", err)
	}
	var errBox struct {
		Error struct {
			Code    string `json:"Code"`
			Message string `json:"Message"`
		} `json:"Error"`
	}
	if err := json.Unmarshal(env.Response, &errBox); err != nil {
		return nil, fmt.Errorf("unmarshal cvm response: %w", err)
	}
	if errBox.Error.Code != "" || errBox.Error.Message != "" {
		return nil, fmt.Errorf("cvm error %s: %s", errBox.Error.Code, errBox.Error.Message)
	}
	return env.Response, nil
}

// ListInstances pages through all CVM instances in the region (page size 100). A vendor pagination anomaly
// (non-empty pages but TotalCount never satisfied) trips the page-limit circuit breaker with an error rather than silently truncating.
func (p *Provider) ListInstances(ctx context.Context) ([]cloud.Instance, error) {
	var out []cloud.Instance
	for page := 1; page <= maxPages; page++ {
		raw, err := p.do(ctx, "DescribeInstances", p.region, mustJSON(map[string]int{
			"Limit": pageSize, "Offset": (page - 1) * pageSize,
		}))
		if err != nil {
			return nil, err
		}
		var resp struct {
			TotalCount  int           `json:"TotalCount"`
			InstanceSet []cvmInstance `json:"InstanceSet"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("unmarshal DescribeInstances response: %w", err)
		}
		for _, it := range resp.InstanceSet {
			out = append(out, mapInstance(it, p.region))
		}
		if len(resp.InstanceSet) == 0 || len(out) >= resp.TotalCount {
			return out, nil
		}
	}
	return nil, fmt.Errorf("cvm describe instances: pagination exceeded %d pages", maxPages)
}

// getInstance fetches exactly one by ID (DescribeInstances InstanceIds filter).
func (p *Provider) getInstance(ctx context.Context, id string) (cvmInstance, bool, error) {
	raw, err := p.do(ctx, "DescribeInstances", p.region, mustJSON(struct {
		InstanceIds []string `json:"InstanceIds"`
	}{InstanceIds: []string{id}}))
	if err != nil {
		return cvmInstance{}, false, err
	}
	var resp struct {
		InstanceSet []cvmInstance `json:"InstanceSet"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return cvmInstance{}, false, fmt.Errorf("unmarshal DescribeInstances response: %w", err)
	}
	if len(resp.InstanceSet) == 0 {
		return cvmInstance{}, false, nil
	}
	return resp.InstanceSet[0], true, nil
}

// CreateInstance issues RunInstances (single instance). Missing required fields are rejected
// client-side without a vendor request; spot goes SPOTPAID, monthly goes PREPAID, default POSTPAID_BY_HOUR.
func (p *Provider) CreateInstance(ctx context.Context, spec cloud.InstanceSpec) (cloud.Operation, error) {
	region := spec.Region
	if region == "" {
		region = p.region
	}
	if spec.Spec == "" {
		return cloud.Operation{}, fmt.Errorf("cvm create: instance type (spec) is required")
	}
	if spec.ImageID == "" {
		return cloud.Operation{}, fmt.Errorf("cvm create: image id is required")
	}
	if spec.SecurityGroupID == "" {
		return cloud.Operation{}, fmt.Errorf("cvm create: security group id is required")
	}
	charge := "POSTPAID_BY_HOUR"
	switch spec.BillingMode {
	case cloud.BillingPrepaid:
		charge = "PREPAID"
	case cloud.BillingSpot:
		charge = "SPOTPAID"
	}
	req := struct {
		InstanceType string `json:"InstanceType"`
		ImageId      string `json:"ImageId"`
		Placement    *struct {
			Zone string `json:"Zone,omitempty"`
		} `json:"Placement,omitempty"`
		InstanceChargeType  string `json:"InstanceChargeType"`
		InstanceCount       int    `json:"InstanceCount"`
		VirtualPrivateCloud *struct {
			SecurityGroupIds []string `json:"SecurityGroupIds,omitempty"`
		} `json:"VirtualPrivateCloud,omitempty"`
		InstanceName string `json:"InstanceName,omitempty"`
	}{
		InstanceType:       spec.Spec,
		ImageId:            spec.ImageID,
		InstanceChargeType: charge,
		InstanceCount:      1,
		InstanceName:       spec.Name,
	}
	if spec.Zone != "" {
		req.Placement = &struct {
			Zone string `json:"Zone,omitempty"`
		}{Zone: spec.Zone}
	}
	req.VirtualPrivateCloud = &struct {
		SecurityGroupIds []string `json:"SecurityGroupIds,omitempty"`
	}{SecurityGroupIds: []string{spec.SecurityGroupID}}

	raw, err := p.do(ctx, "RunInstances", region, mustJSON(req))
	if err != nil {
		return cloud.Operation{}, err
	}
	var resp struct {
		RequestId     string   `json:"RequestId"`
		InstanceIdSet []string `json:"InstanceIdSet"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return cloud.Operation{}, fmt.Errorf("unmarshal RunInstances response: %w", err)
	}
	if len(resp.InstanceIdSet) == 0 {
		return cloud.Operation{}, fmt.Errorf("cvm create: response carries no instance id")
	}
	op := cloud.NewOperation(cloud.OperationCreate, resp.RequestId, time.Now().UTC())
	op.NativeID = resp.InstanceIdSet[0]
	return op, nil
}

// StartInstance is asynchronous power-on (CVM StartInstances).
func (p *Provider) StartInstance(ctx context.Context, id string) (cloud.Operation, error) {
	return p.instanceAction(ctx, cloud.OperationStart, "StartInstances", id)
}

// StopInstance is asynchronous power-off (CVM StopInstances, default is a soft shutdown without force).
func (p *Provider) StopInstance(ctx context.Context, id string) (cloud.Operation, error) {
	return p.instanceAction(ctx, cloud.OperationStop, "StopInstances", id)
}

// DeleteInstance is asynchronous destruction (CVM TerminateInstances, default destroys only billable resources).
func (p *Provider) DeleteInstance(ctx context.Context, id string) (cloud.Operation, error) {
	return p.instanceAction(ctx, cloud.OperationDelete, "TerminateInstances", id)
}

// instanceAction handles single-instance actions: CVM start/stop/delete are isomorphic (InstanceIds array → RequestId);
// errors are returned synchronously (acceptance means no error), and the terminal state is advanced by GetOperation polling the instance status.
func (p *Provider) instanceAction(ctx context.Context, kind cloud.OperationKind, action, id string) (cloud.Operation, error) {
	if id == "" {
		return cloud.Operation{}, fmt.Errorf("cvm %s: instance id is required", kind)
	}
	raw, err := p.do(ctx, action, p.region, mustJSON(struct {
		InstanceIds []string `json:"InstanceIds"`
	}{InstanceIds: []string{id}}))
	if err != nil {
		return cloud.Operation{}, err
	}
	var resp struct {
		RequestId string `json:"RequestId"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return cloud.Operation{}, fmt.Errorf("unmarshal %s response: %w", action, err)
	}
	op := cloud.NewOperation(kind, resp.RequestId, time.Now().UTC())
	op.NativeID = id
	return op, nil
}

// GetOperation polls to advance operation status. CVM has no task-query API, so it infers from the target instance status:
// create=succeeds once the instance appears; start=RUNNING; stop=STOPPED; delete=succeeds once it is not found.
// Until the terminal state it reports running. CVM failure is synchronous at request time (do reports an error on non-200
// or an Error field), so this side never fabricates a failed state.
func (p *Provider) GetOperation(ctx context.Context, op cloud.Operation) (cloud.Operation, error) {
	if op.IsTerminal() {
		return op, nil
	}
	if op.Kind != cloud.OperationCreate && op.Kind != cloud.OperationStart &&
		op.Kind != cloud.OperationStop && op.Kind != cloud.OperationDelete {
		return op, fmt.Errorf("cvm get operation: unknown operation kind %q", op.Kind)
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
		done = found && it.InstanceState == "RUNNING"
	case cloud.OperationStop:
		done = found && it.InstanceState == "STOPPED"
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

// mustJSON serializes the request body; serialization cannot fail (pure struct/map), so it panics defensively.
func mustJSON(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic("cvm: marshal request payload: " + err.Error())
	}
	return b
}

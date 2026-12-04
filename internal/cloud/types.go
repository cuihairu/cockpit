// Package cloud defines the base types of the multi-cloud resource control plane: capability declarations, async operations, resource and cost models.
// Design doc: docs/design/cloud-provider.md (review import: docs/review/chatgpt-2026-10-20-multicloud-positioning.md).
package cloud

import "time"

// Capability is the Provider's declarative capability identifier.
type Capability string

const (
	// CapabilityCompute declares compute lifecycle support (list/create/start/stop/release/op polling).
	CapabilityCompute Capability = "compute"
	// CapabilityBilling declares billing query support.
	CapabilityBilling Capability = "billing"
	// CapabilityQuota declares quota query support.
	CapabilityQuota Capability = "quota"
)

// ProviderIdentity is the vendor's stable identifier.
type ProviderIdentity struct {
	Vendor      string   `json:"vendor"`
	DisplayName string   `json:"display_name"`
	Regions     []string `json:"regions,omitempty"`
}

// OperationKind is the category of an async cloud operation.
type OperationKind string

const (
	OperationCreate OperationKind = "create"
	OperationStart  OperationKind = "start"
	OperationStop   OperationKind = "stop"
	OperationDelete OperationKind = "delete"
)

// OperationStatus is the status of an async cloud operation. State machine: pending → running → succeeded|failed.
type OperationStatus string

const (
	OperationPending   OperationStatus = "pending"
	OperationRunning   OperationStatus = "running"
	OperationSucceeded OperationStatus = "succeeded"
	OperationFailed    OperationStatus = "failed"
)

// Operation represents a single async cloud operation. A cloud API returning success does not mean the resource is in place (e.g. CVM returning
// a RequestId still needs polling); tracked uniformly with this model. VendorRequestID is kept verbatim as an audit credential.
type Operation struct {
	ID              string          `json:"id"`
	Kind            OperationKind   `json:"kind"`
	NativeID        string          `json:"native_id,omitempty"`
	VendorRequestID string          `json:"vendor_request_id"`
	Status          OperationStatus `json:"status"`
	Error           string          `json:"error,omitempty"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

// InstanceStatus is the normalized runtime state of a resource.
type InstanceStatus string

const (
	InstanceCreating InstanceStatus = "creating"
	InstanceRunning  InstanceStatus = "running"
	InstanceStopped  InstanceStatus = "stopped"
	InstanceDeleting InstanceStatus = "deleting"
	InstanceUnknown  InstanceStatus = "unknown"
)

// BillingMode is the billing mode. Pay-as-you-go / annual-monthly / spot cannot share one reclamation strategy.
type BillingMode string

const (
	BillingOnDemand BillingMode = "on-demand"
	BillingPrepaid  BillingMode = "prepaid"
	BillingSpot     BillingMode = "spot"
)

// Instance is the unified resource model of a cloud instance (new table, does not touch the existing ComputeInstance).
type Instance struct {
	AccountID        string         `json:"account_id"`
	NativeID         string         `json:"native_id"`
	Name             string         `json:"name"`
	Region           string         `json:"region"`
	Zone             string         `json:"zone,omitempty"`
	Spec             string         `json:"spec,omitempty"`
	Status           InstanceStatus `json:"status"`
	BillingMode      BillingMode    `json:"billing_mode"`
	BillingContinues bool           `json:"billing_continues"` // resource state ≠ billing state: filled by the adapter per vendor facts, no inference
	RawVendorStatus  string         `json:"raw_vendor_status,omitempty"`
}

// InstanceSpec is the intent description for creating an instance.
type InstanceSpec struct {
	Name    string `json:"name"`
	Region  string `json:"region"`
	Zone    string `json:"zone,omitempty"`
	Spec    string `json:"spec"`
	ImageID string `json:"image_id"`
	// SecurityGroupID is the security group joined at creation time (Alibaba Cloud SecurityGroupId /
	// Tencent Cloud SecurityGroupIds in single-group form); most vendors make the security group a creation requirement.
	SecurityGroupID string      `json:"security_group_id,omitempty"`
	BillingMode     BillingMode `json:"billing_mode"`
}

// CostKind distinguishes the three cost layers: estimate (quoted), run estimate, actual bill.
type CostKind string

const (
	CostEstimated   CostKind = "estimated"
	CostRunEstimate CostKind = "run-estimate"
	CostActual      CostKind = "actual"
)

// CostQuery is the billing query condition.
type CostQuery struct {
	AccountID string    `json:"account_id,omitempty"`
	Region    string    `json:"region,omitempty"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
}

// CostRecord is a cost record. Actual bills may be delayed (Alibaba Cloud about a day) and cannot be used as real-time data.
type CostRecord struct {
	AccountID string    `json:"account_id"`
	NativeID  string    `json:"native_id"`
	Kind      CostKind  `json:"kind"`
	Currency  string    `json:"currency"`
	Amount    float64   `json:"amount"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
}

// Quota is a per-region quota item. Total < 0 means the vendor provides no upper limit.
type Quota struct {
	Region string `json:"region"`
	Metric string `json:"metric"`
	Used   int64  `json:"used"`
	Total  int64  `json:"total"`
}

package cloud

import (
	"context"
	"errors"
)

// ErrNotSupported means the provider does not offer the capability (adapters return it when explicitly unsupported, instead of faking success).
var ErrNotSupported = errors.New("cloud: capability not supported by provider")

// Provider is the minimal common surface for all provider adapters: identity + capability declarations.
// No giant interface is designed: compute/billing/quota stay independent, see docs/design/cloud-provider.md section 3.
type Provider interface {
	Identity() ProviderIdentity
	Capabilities() []Capability
}

// ComputeProvider is the compute lifecycle capability. The asynchrony of cloud APIs is expressed via Operation:
// Create/Start/Stop/Delete return an accepted Operation, and completion is polled through GetOperation.
type ComputeProvider interface {
	ListInstances(ctx context.Context) ([]Instance, error)
	CreateInstance(ctx context.Context, spec InstanceSpec) (Operation, error)
	StartInstance(ctx context.Context, id string) (Operation, error)
	StopInstance(ctx context.Context, id string) (Operation, error)
	DeleteInstance(ctx context.Context, id string) (Operation, error)
	GetOperation(ctx context.Context, op Operation) (Operation, error)
}

// BillingProvider is the billing query capability.
type BillingProvider interface {
	QueryCosts(ctx context.Context, q CostQuery) ([]CostRecord, error)
}

// QuotaProvider is the quota query capability.
type QuotaProvider interface {
	QueryQuotas(ctx context.Context, region string) ([]Quota, error)
}

// Supports reports whether a provider declares a given capability.
func Supports(p Provider, c Capability) bool {
	for _, have := range p.Capabilities() {
		if have == c {
			return true
		}
	}
	return false
}

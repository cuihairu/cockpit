package cloud

import (
	"fmt"
	"sort"
	"sync"
)

// Registry is the in-process registry for provider adapters.
// Registration validates: every declared capability must have a matching interface implementation (fail-closed),
// so upstream does not mistake a "declared but not implemented" provider for an available one.
type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{providers: map[string]Provider{}}
}

// Register adds a provider adapter. Validation order: vendor non-empty → every declared capability has an implementation → no duplicate.
func (r *Registry) Register(p Provider) error {
	id := p.Identity()
	if id.Vendor == "" {
		return fmt.Errorf("cloud: provider identity vendor must not be empty")
	}
	for _, c := range p.Capabilities() {
		if err := checkImplementation(p, c); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.providers[id.Vendor]; dup {
		return fmt.Errorf("cloud: provider %q already registered", id.Vendor)
	}
	r.providers[id.Vendor] = p
	return nil
}

// checkImplementation verifies one capability declaration against the interface implementation.
func checkImplementation(p Provider, c Capability) error {
	vendor := p.Identity().Vendor
	switch c {
	case CapabilityCompute:
		if _, ok := p.(ComputeProvider); !ok {
			return fmt.Errorf("cloud: provider %q declares %s without implementing ComputeProvider", vendor, c)
		}
	case CapabilityBilling:
		if _, ok := p.(BillingProvider); !ok {
			return fmt.Errorf("cloud: provider %q declares %s without implementing BillingProvider", vendor, c)
		}
	case CapabilityQuota:
		if _, ok := p.(QuotaProvider); !ok {
			return fmt.Errorf("cloud: provider %q declares %s without implementing QuotaProvider", vendor, c)
		}
	default:
		return fmt.Errorf("cloud: provider %q declares unknown capability %q", vendor, c)
	}
	return nil
}

// Get looks up an adapter by provider identity.
func (r *Registry) Get(vendor string) (Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[vendor]
	return p, ok
}

// List returns all registered adapters, sorted by vendor (stable iteration, friendly to UI and tests).
func (r *Registry) List() []Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	vendors := make([]string, 0, len(r.providers))
	for v := range r.providers {
		vendors = append(vendors, v)
	}
	sort.Strings(vendors)
	out := make([]Provider, 0, len(vendors))
	for _, v := range vendors {
		out = append(out, r.providers[v])
	}
	return out
}

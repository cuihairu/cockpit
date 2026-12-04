package oob

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

// Registry is the in-process registry of out-of-band Providers (same discipline as internal/cloud.Registry).
type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{providers: map[string]Provider{}}
}

// Register registers a Provider: the name must be non-empty and unique.
func (r *Registry) Register(p Provider) error {
	if p.Name() == "" {
		return fmt.Errorf("oob: provider name must not be empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.providers[p.Name()]; dup {
		return fmt.Errorf("oob: provider %q already registered", p.Name())
	}
	r.providers[p.Name()] = p
	return nil
}

// MustRegister registers Provider and panics on invalid input. It is for
// compile-time provider sets whose names are package constants.
func (r *Registry) MustRegister(p Provider) {
	if err := r.Register(p); err != nil {
		panic(err)
	}
}

// List returns every Provider, sorted by name (stable traversal).
func (r *Registry) List() []Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.providers))
	for n := range r.providers {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]Provider, 0, len(names))
	for _, n := range names {
		out = append(out, r.providers[n])
	}
	return out
}

// ProbeResult is one Provider's probe output. Errors are kept as-is, never swallowed (repo discipline).
type ProbeResult struct {
	Provider string
	Info     DeviceInfo
	Err      error
}

// ProbeAll probes every Provider concurrently and returns results lane by lane; one failing lane does not affect the others.
func (r *Registry) ProbeAll(ctx context.Context, target Target) []ProbeResult {
	providers := r.List()
	results := make([]ProbeResult, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Add(1)
		go func(i int, p Provider) {
			defer wg.Done()
			info, err := p.Probe(ctx, target)
			results[i] = ProbeResult{Provider: p.Name(), Info: info, Err: err}
		}(i, p)
	}
	wg.Wait()
	return results
}

// ProbeOne probes a single registered Provider directly (located by name, avoiding
// probing Providers one by one). A missing name returns an error; probe errors are kept as-is, never swallowed (repo discipline).
func (r *Registry) ProbeOne(ctx context.Context, name string, target Target) (ProbeResult, error) {
	r.mu.RLock()
	p, ok := r.providers[name]
	r.mu.RUnlock()
	if !ok {
		return ProbeResult{}, fmt.Errorf("oob: provider %q not registered", name)
	}
	info, err := p.Probe(ctx, target)
	return ProbeResult{Provider: p.Name(), Info: info, Err: err}, nil
}

// DeviceView is the merged out-of-band device profile across all lanes.
type DeviceView struct {
	Architecture string   `json:"architecture,omitempty"`
	Providers    []string `json:"providers"`
	// Capabilities takes the highest three-state rank for each capability and records the source Provider (auditable arbitration).
	Capabilities map[Capability]CapabilityView `json:"capabilities"`
}

// CapabilityView is a capability state annotated with its source.
type CapabilityView struct {
	State  State  `json:"state"`
	Source string `json:"source"`
}

// Merge combines the multi-lane probe results into the overall profile:
//   - only successful lanes take part in the merge; failing lanes stay in ProbeResult for the caller to handle;
//   - for the same capability the higher rank wins, ties go first-come (Provider name order is stable, so the result is deterministic);
//   - unknown capability entries are not dropped (forward compatibility); Architecture takes the first non-empty value.
func Merge(results []ProbeResult) DeviceView {
	view := DeviceView{Capabilities: map[Capability]CapabilityView{}}
	seen := map[string]bool{}
	for _, res := range results {
		if res.Err != nil {
			continue
		}
		if !seen[res.Provider] {
			seen[res.Provider] = true
			view.Providers = append(view.Providers, res.Provider)
		}
		if view.Architecture == "" {
			view.Architecture = res.Info.Architecture
		}
		for capName, state := range res.Info.Capabilities {
			cur, exists := view.Capabilities[capName]
			if !exists || state.rank() > cur.State.rank() {
				view.Capabilities[capName] = CapabilityView{State: state, Source: res.Provider}
			}
		}
	}
	sort.Strings(view.Providers)
	return view
}

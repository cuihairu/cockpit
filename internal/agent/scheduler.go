package agent

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// RPC scheduling resource isolation (P0 Agent part 2, 2026-11-21, see
// docs/design/agent-scheduling-isolation.md): admission control for inbound
// RPC on the agent side — dual-priority lanes + bounded concurrency + admission timeout budget.
//
// Boundary: provider.Provider.Call has no ctx (internal/agent/provider/provider.go:9),
// so the budget applies only to admission waiting, not to in-flight Provider calls.

// rpcLane scheduling lane
type rpcLane int

const (
	// laneHigh control-plane lane: short admission wait, its own small slot pool, not squeezed out by normal tasks
	laneHigh rpcLane = iota
	// laneNormal normal lane: batch/resource-heavy actions
	laneNormal
)

// Scheduling defaults (used when Config is zero; clamping in NewScheduler)
const (
	// DefaultRPCMaxConcurrent concurrency cap for the normal lane
	DefaultRPCMaxConcurrent = 8
	// DefaultRPCMaxHighConcurrent concurrency cap for the control-plane lane
	DefaultRPCMaxHighConcurrent = 2
	// DefaultRPCAdmissionTimeout admission wait budget for the normal lane
	DefaultRPCAdmissionTimeout = 5 * time.Second
	// DefaultRPCHighAdmissionTimeout admission wait budget for the control-plane lane
	DefaultRPCHighAdmissionTimeout = 500 * time.Millisecond
	// rpcMaxConcurrentCap concurrency cap clamp (guards a bad config from starving the agent)
	rpcMaxConcurrentCap = 64
)

// Scheduler RPC admission scheduler: bounded slots for two independent lanes + admission timeouts.
type Scheduler struct {
	high      chan struct{}
	normal    chan struct{}
	highWait  time.Duration
	normalWait time.Duration
}

// NewScheduler creates a scheduler; zero/invalid limits use defaults and are clamped to [1, rpcMaxConcurrentCap]
func NewScheduler(maxNormal, maxHigh int, normalWait, highWait time.Duration) *Scheduler {
	return &Scheduler{
		high:       make(chan struct{}, clampLaneSize(maxHigh, DefaultRPCMaxHighConcurrent)),
		normal:     make(chan struct{}, clampLaneSize(maxNormal, DefaultRPCMaxConcurrent)),
		highWait:   defaultDuration(highWait, DefaultRPCHighAdmissionTimeout),
		normalWait: defaultDuration(normalWait, DefaultRPCAdmissionTimeout),
	}
}

// clampLaneSize slot clamping: <=0 uses def, >cap uses cap
func clampLaneSize(n, def int) int {
	if n <= 0 {
		return def
	}
	if n > rpcMaxConcurrentCap {
		return rpcMaxConcurrentCap
	}
	return n
}

// defaultDuration zero/negative values use the default
func defaultDuration(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// classifyMethod classifies a lane by method name: control-plane methods go high, the rest normal.
// Control plane = methods that must be low-latency reachable (system.* status, job.cancel, probe.*);
// methods without a dot fall back to the system provider (see rpc.parseMethod) and also go high.
func classifyMethod(method string) rpcLane {
	switch {
	case method == "":
		return laneNormal
	case method == "job.cancel", strings.HasPrefix(method, "job.cancel."):
		return laneHigh
	case strings.HasPrefix(method, "system"), strings.HasPrefix(method, "probe."):
		return laneHigh
	case !strings.Contains(method, "."):
		// single-segment methods fall back to the system provider as a whole (rpc.parseMethod:125), so control plane
		return laneHigh
	default:
		return laneNormal
	}
}

// Acquire takes a slot from one lane; on success returns a release callback, on admission timeout/ctx cancel an error.
// An empty method is treated as the normal lane (unknown methods fail-normal, never mis-upgraded to the control plane).
func (s *Scheduler) Acquire(ctx context.Context, method string) (func(), error) {
	var slots chan struct{}
	var wait time.Duration
	if classifyMethod(method) == laneHigh {
		slots, wait = s.high, s.highWait
	} else {
		slots, wait = s.normal, s.normalWait
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-timer.C:
		return nil, fmt.Errorf("rpc admission timeout (%s)", method)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Lane lane slot capacity (for diagnostics; tests can assert the clamped result)
func (s *Scheduler) Lane(lane rpcLane) int {
	if lane == laneHigh {
		return cap(s.high)
	}
	return cap(s.normal)
}
package server

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
	"github.com/gorilla/websocket"
)

// Agent represents a connected Agent
type Agent struct {
	ID             string
	Conn           *websocket.Conn
	Location       protocol.Location
	Capabilities   []protocol.Capability
	Hostname       string
	IP             string
	LocalIPs       []string
	Virtualization *protocol.VirtualizationInfo
	Labels         map[string]interface{}
	Metadata       map[string]interface{}
	Send           chan *protocol.Message
	// nasVaultTargets is the vault NAS target guidance received at registration (vault-design.md V6):
	// agent capability detection happens before connection, so pure-vault deployments are marked into NAS patrol by this;
	// registration assigns serially, no concurrent writes
	nasVaultTargets bool
	mu              sync.RWMutex
	closed          atomic.Bool
	// sendMu guards the Send channel's close against enqueue, eliminating the concurrent-send
	// send-on-closed-channel panic (the old implementation relied on recover, which still counts as a data race)
	sendMu   sync.Mutex
	LastSeen time.Time
	// Version is the binary version (reported at registration)
	Version string
	// StartedAt is the process start time (reported at registration, continuously refreshed by heartbeats)
	StartedAt time.Time
	// Services is the local exposed service surface (registration baseline + heartbeat refresh)
	Services []storage.AgentService
}

// NewAgent creates a new Agent instance
func NewAgent(id string, conn *websocket.Conn) *Agent {
	return &Agent{
		ID:       id,
		Conn:     conn,
		Send:     make(chan *protocol.Message, 4096),
		LastSeen: time.Now(),
	}
}

// Update updates Agent information
func (a *Agent) Update(info *protocol.RegisterPayload) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.Location = info.Location
	a.Capabilities = info.Capabilities
	a.Hostname = info.Hostname
	a.IP = info.IP
	a.LocalIPs = info.LocalIPs
	a.Virtualization = info.Virtualization
	a.Labels = info.Labels
	a.Metadata = info.Metadata
	a.Version = info.Version
	if info.StartedAt > 0 {
		a.StartedAt = time.Unix(info.StartedAt, 0)
	}
	if info.Services != nil {
		a.Services = AgentServicesFromPayload(info.Services)
	}
	a.LastSeen = time.Now()
}

// UpdatePresence refreshes the start time and service surface on the heartbeat path (synced within at most one cycle after an agent re-probe)
func (a *Agent) UpdatePresence(startedAt time.Time, services []storage.AgentService) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !startedAt.IsZero() {
		a.StartedAt = startedAt
	}
	if services != nil {
		a.Services = services
	}
}

// AgentServicesFromPayload maps protocol-layer service surface report items → storage-layer model.
// DetectedAt is Unix seconds in the protocol; stored as time.Time.
func AgentServicesFromPayload(in []protocol.RemoteServicePayload) []storage.AgentService {
	out := make([]storage.AgentService, 0, len(in))
	for _, s := range in {
		out = append(out, storage.AgentService{
			Protocol:    s.Protocol,
			Host:        s.Host,
			Port:        s.Port,
			Name:        s.Name,
			Running:     s.Running,
			AuthMethods: s.AuthMethods,
			DetectedAt:  time.Unix(s.DetectedAt, 0),
		})
	}
	return out
}

// GetLocation gets location information
func (a *Agent) GetLocation() protocol.Location {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.Location
}

// GetCapabilities gets the capability list
func (a *Agent) GetCapabilities() []protocol.Capability {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.Capabilities
}

// NasObservationReady reports whether it can be included in NAS patrol: declares the nas capability, or received
// vault NAS target guidance at registration (vault-design.md V6 pure vault deployment)
func (a *Agent) NasObservationReady() bool {
	return a.HasCapability("nas") || a.nasVaultTargets
}

// HasCapability checks whether the specified capability exists
func (a *Agent) HasCapability(capType string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, cap := range a.Capabilities {
		if cap.Type == capType {
			return true
		}
	}
	return false
}

// GetCapability gets detailed information for the specified capability
func (a *Agent) GetCapability(capType string) *protocol.Capability {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, cap := range a.Capabilities {
		if cap.Type == capType {
			return &cap
		}
	}
	return nil
}

// CanWrite reports whether the agent exposes the specified capability with writable permission (first slice of the P0 Agent contract,
// 2026-11-21, see docs/design/agent-capability-contract.md §4.2).
//
// fail-closed: return true only if the capability exists and Access == writable; missing Access
// (old agents do not report it) is always treated as readonly → false, so old nodes are not wrongly judged to support write actions.
// No such capability → false.
func (a *Agent) CanWrite(capType string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, cap := range a.Capabilities {
		if cap.Type == capType {
			return cap.Access == protocol.CapabilityWritable
		}
	}
	return false
}

// CapabilityVersion returns the capability version reported for the specified capability (returns an empty string
// when the capability is absent or an old agent does not report a version).
func (a *Agent) CapabilityVersion(capType string) string {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, cap := range a.Capabilities {
		if cap.Type == capType {
			return cap.Version
		}
	}
	return ""
}

// CapabilitySatisfies is the capability gate (fail-closed), used by action dispatch to decide per contract:
//
//  1. the capability must exist (type matches);
//  2. when requireWrite, Access must == writable (missing is treated as readonly → reject);
//  3. when minVersion is non-empty, the actual version must be >= minVersion (missing or too low → reject).
//
// When requireWrite=false and minVersion is empty it is equivalent to HasCapability (decided by type only),
// so the semantics of existing read-only gates (e.g. HasCapability call sites) are unchanged.
func (a *Agent) CapabilitySatisfies(capType, minVersion string, requireWrite bool) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()

	for _, cap := range a.Capabilities {
		if cap.Type != capType {
			continue
		}
		if requireWrite && cap.Access != protocol.CapabilityWritable {
			return false
		}
		if minVersion != "" && !protocol.VersionSatisfies(cap.Version, minVersion) {
			return false
		}
		return true
	}
	return false
}

// Heartbeat updates the heartbeat time
func (a *Agent) Heartbeat() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.LastSeen = time.Now()
}

// UpdateOverlayIdentity refreshes in place the identity reported by the overlay capability (M3 D26).
// after a successful join/leave the agent returns the new identity via the response payload, and the server updates the registry
// in-memory state accordingly -- the WebSocket protocol surface is untouched (register still only on the connection's first frame).
//
// Concurrency: same "swap in a new slice" strategy as Update -- copy-on-write produces a new slice + new
// metadata map then assigns them wholesale, never rewriting the old backing array in place, guaranteeing that GetCapabilities
// hands out old slice headers without a data race. Ignored when there is no overlay capability (such an agent
// has no networking identity to begin with; this is an abnormal payload, so silently drop it instead of creating a capability entry).
func (a *Agent) UpdateOverlayIdentity(identity map[string]interface{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.Capabilities {
		if a.Capabilities[i].Type != "overlay" {
			continue
		}
		newCaps := make([]protocol.Capability, len(a.Capabilities))
		copy(newCaps, a.Capabilities)
		newMeta := make(map[string]interface{}, len(a.Capabilities[i].Metadata)+1)
		for k, v := range a.Capabilities[i].Metadata {
			newMeta[k] = v
		}
		newMeta["identity"] = identity
		newCaps[i].Metadata = newMeta
		a.Capabilities = newCaps
		return
	}
}

// IsOnline checks whether it is online (based on heartbeat)
func (a *Agent) IsOnline(timeout time.Duration) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return time.Since(a.LastSeen) < timeout
}

// Close closes the connection
func (a *Agent) Close() {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()

	if a.closed.CompareAndSwap(false, true) {
		close(a.Send)
	}

	if a.Conn != nil {
		a.Conn.Close()
	}
}

// AgentID implements the mgr.AgentConn interface
func (a *Agent) AgentID() string {
	return a.ID
}

// trySendLocked attempts to enqueue one message (must hold sendMu).
// Returns whether the enqueue succeeded and whether the channel is closed.
func (a *Agent) trySendLocked(msg *protocol.Message) (queued, closed bool) {
	if a.closed.Load() {
		return false, true
	}
	select {
	case a.Send <- msg:
		return true, false
	default:
		return false, false
	}
}

// SendMessage sends a message to the Agent
func (a *Agent) SendMessage(msg *protocol.Message) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()

	queued, closed := a.trySendLocked(msg)
	switch {
	case queued:
		return nil
	case closed:
		return fmt.Errorf("agent %s is closed", a.ID)
	default:
		return fmt.Errorf("agent %s send channel full", a.ID)
	}
}

// SendWithTimeout keeps trying to enqueue within timeout (retries at short intervals when the channel is full).
// Concurrency-safe with Close; used by senders that can wait, such as RPC requests.
func (a *Agent) SendWithTimeout(msg *protocol.Message, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		a.sendMu.Lock()
		queued, closed := a.trySendLocked(msg)
		a.sendMu.Unlock()

		if queued {
			return nil
		}
		if closed {
			return fmt.Errorf("agent %s is closed", a.ID)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("agent %s send timeout", a.ID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

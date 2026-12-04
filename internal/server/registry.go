package server

import (
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
)

// Registry manages the Agent connection pool
type Registry struct {
	agents   map[string]*Agent
	mu       sync.RWMutex
	timeouts struct {
		Heartbeat time.Duration
	}
	pendingResponse map[string]chan *protocol.Message
	responseMu      sync.RWMutex
}

// NewRegistry creates a new Registry
func NewRegistry() *Registry {
	r := &Registry{
		agents:          make(map[string]*Agent),
		pendingResponse: make(map[string]chan *protocol.Message),
	}
	r.timeouts.Heartbeat = 60 * time.Second
	return r
}

// Register registers a new Agent
func (r *Registry) Register(agent *Agent) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.agents[agent.ID]; exists {
		return ErrAgentAlreadyExists
	}

	r.agents[agent.ID] = agent
	return nil
}

// Unregister unregisters an Agent
func (r *Registry) Unregister(agentID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if agent, exists := r.agents[agentID]; exists {
		delete(r.agents, agentID)
		agent.Close()
	}
}

// Get retrieves an Agent
func (r *Registry) Get(agentID string) (*Agent, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	agent, exists := r.agents[agentID]
	return agent, exists
}

// List lists all Agents
func (r *Registry) List() []*Agent {
	r.mu.RLock()
	defer r.mu.RUnlock()

	agents := make([]*Agent, 0, len(r.agents))
	for _, agent := range r.agents {
		agents = append(agents, agent)
	}
	return agents
}

// ListByLocation lists Agents by location
func (r *Registry) ListByLocation(region, zone string) []*Agent {
	r.mu.RLock()
	defer r.mu.RUnlock()

	agents := make([]*Agent, 0)
	for _, agent := range r.agents {
		loc := agent.GetLocation()
		if (region == "" || loc.Region == region) &&
			(zone == "" || loc.Zone == zone) {
			agents = append(agents, agent)
		}
	}
	return agents
}

// ListByCapability lists Agents by capability
func (r *Registry) ListByCapability(capType string) []*Agent {
	r.mu.RLock()
	defer r.mu.RUnlock()

	agents := make([]*Agent, 0)
	for _, agent := range r.agents {
		if agent.HasCapability(capType) {
			agents = append(agents, agent)
		}
	}
	return agents
}

// UpdateHeartbeat updates the heartbeat
func (r *Registry) UpdateHeartbeat(agentID string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	agent, exists := r.agents[agentID]
	if !exists {
		return false
	}
	agent.Heartbeat()
	return true
}

// CleanupOffline cleans up offline Agents
func (r *Registry) CleanupOffline() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var removed []string
	for id, agent := range r.agents {
		if !agent.IsOnline(r.timeouts.Heartbeat) {
			delete(r.agents, id)
			agent.Close()
			removed = append(removed, id)
		}
	}
	return removed
}

// RegisterPendingResponse registers a request waiting for a response
func (r *Registry) RegisterPendingResponse(msgID string, ch chan *protocol.Message) {
	r.responseMu.Lock()
	defer r.responseMu.Unlock()
	r.pendingResponse[msgID] = ch
}

// UnregisterPendingResponse unregisters a request waiting for a response
func (r *Registry) UnregisterPendingResponse(msgID string) {
	r.responseMu.Lock()
	defer r.responseMu.Unlock()
	delete(r.pendingResponse, msgID)
}

// GetPendingResponse gets the channel waiting for a response
func (r *Registry) GetPendingResponse(msgID string) (chan *protocol.Message, bool) {
	r.responseMu.RLock()
	defer r.responseMu.RUnlock()
	ch, exists := r.pendingResponse[msgID]
	return ch, exists
}

// Error definitions
var (
	ErrAgentAlreadyExists = &Error{Code: "agent_exists", Message: "agent already exists"}
	ErrAgentNotFound      = &Error{Code: "agent_not_found", Message: "agent not found"}
)

// Error custom error type
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	return e.Code + ": " + e.Message
}

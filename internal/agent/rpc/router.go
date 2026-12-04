package rpc

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/core/execlog"
	"github.com/cuihairu/cockpit/internal/agent/provider"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Handler is the RPC handler
type Handler struct {
	mu        sync.RWMutex
	providers map[string]provider.Provider // provider type -> provider instance
	exec      *execlog.Recorder            // execution audit recorder (optional: nil=no recording, behavior unchanged)
}

// SetExecLogger attaches the execution audit recorder (P5b): every provider's Call goes through Handle as a
// single instrumentation point, zero per-provider changes; service_health self-healing calls the engine directly,
// bypassing this path — it already has its own audit chain (service_health_scan collection) and is not double-recorded.
func (h *Handler) SetExecLogger(r *execlog.Recorder) {
	h.exec = r
}

// NewHandler creates an RPC handler
func NewHandler() *Handler {
	return &Handler{
		providers: make(map[string]provider.Provider),
	}
}

// RegisterProvider registers a Provider
func (h *Handler) RegisterProvider(p provider.Provider) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.providers[p.Type()] = p
	log.Printf("Registered provider: %s", p.Type())
}

// Provider fetches the registered provider by type (register-response bootstrap path: when a vault NAS target
// is dispatched, locate the existing provider and hot-update it, vault-design.md V6).
func (h *Handler) Provider(providerType string) provider.Provider {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.providers[providerType]
}

// RegisteredTypes returns the provider types currently registered, sorted.
// Useful for diagnostics and tests that need to assert which providers
// setupProviders wired up.
func (h *Handler) RegisteredTypes() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()

	types := make([]string, 0, len(h.providers))
	for t := range h.providers {
		types = append(types, t)
	}
	sort.Strings(types)
	return types
}

// Handle processes an RPC request
func (h *Handler) Handle(msg *protocol.Message) (*protocol.Message, error) {
	req, err := protocol.DecodeRPCRequest(msg)
	if err != nil {
		return nil, fmt.Errorf("invalid rpc request: %w", err)
	}
	if req.Method == "" {
		return nil, fmt.Errorf("invalid method")
	}

	// Parse the method format: <provider>.<action>
	// e.g. pve.list_vms, docker.list_containers
	providerType, action, ok := parseMethod(req.Method)
	if !ok {
		return nil, fmt.Errorf("invalid method")
	}

	h.mu.RLock()
	p, ok := h.providers[providerType]
	h.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("unknown provider: %s", providerType)
	}

	// Call the Provider (execution audit: only real executions recorded; decode failures / unknown providers not)
	start := time.Now()
	result, err := p.Call(action, req.Params)
	if h.exec != nil {
		h.exec.RecordCall(providerType, action, time.Since(start), err, req.Params)
	}
	if err != nil {
		return nil, err
	}

	resp := protocol.NewMessage(protocol.MessageTypeRPCResponse, map[string]interface{}{
		"status": "success",
		"data":   result,
	})
	resp.ID = msg.ID // correlate the request ID
	return resp, nil
}

// parseMethod parses an RPC method string
//
// Supported formats:
//   - "pve.list" -> provider=pve, action=list
//   - "docker.containers.list" -> provider=docker, action=containers.list
//   - "status" -> provider=system, action=status (default)
//
// parseMethod splits the method name: a single segment falls back to the system provider, all-empty
// segments (".") is treated as invalid. Returns ok instead of error: splitting itself has no failure mode; the only failure is when no segment can be split out.
func parseMethod(method string) (provider, action string, ok bool) {
	parts := splitMethod(method)
	if len(parts) == 0 {
		return "", "", false
	}
	if len(parts) == 1 {
		return "system", parts[0], true
	}

	return parts[0], joinMethod(parts[1:]), true
}

// splitMethod splits a method string on dots, ignoring empty segments
func splitMethod(s string) []string {
	parts := strings.Split(s, ".")
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}

// joinMethod joins method segments with a dot
func joinMethod(parts []string) string {
	return strings.Join(parts, ".")
}

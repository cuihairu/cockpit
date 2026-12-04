package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/cuihairu/cockpit/internal/storage"
)

// handleAgentsList gets the Agent list
func (s *Server) handleAgentsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	agents, err := s.db.ListAgents()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to list agents")
		return
	}

	// Attach tags and system snapshots in batch (system/arch columns), avoiding N+1 queries
	agentIDs := make([]string, 0, len(agents))
	for _, a := range agents {
		agentIDs = append(agentIDs, a.ID)
	}
	tagsByAgent, err := s.db.TagsForAgents(agentIDs)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to load tags")
		return
	}
	snapshots, err := s.db.ListSystemInfoSnapshotsByAgent(agentIDs)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to load system info")
		return
	}

	result := make([]map[string]interface{}, 0, len(agents))
	for _, agent := range agents {
		item := storageAgentToResponse(agent)
		tags := tagsByAgent[agent.ID]
		tagList := make([]map[string]string, 0, len(tags))
		for _, t := range tags {
			tagList = append(tagList, map[string]string{"id": t.ID, "name": t.Name, "color": t.Color})
		}
		item["tags"] = tagList
		if snap, ok := snapshots[agent.ID]; ok {
			item["osName"] = snap.OSName
			item["osVersion"] = snap.OSVersion
			item["arch"] = snap.Arch
		}
		result = append(result, item)
	}

	s.writeJSON(w, http.StatusOK, result)
}

// handleAgentGet gets a single Agent's details
func (s *Server) handleAgentGet(w http.ResponseWriter, r *http.Request, id string) {
	switch r.Method {
	case http.MethodGet:
		agent, err := s.db.GetAgent(id)
		if err != nil {
			s.handleError(w, r, http.StatusNotFound, "Agent not found")
			return
		}
		s.writeJSON(w, http.StatusOK, storageAgentToResponse(agent))

	case http.MethodDelete:
		// First disconnect the active connection from the in-memory registry
		if a, ok := s.registry.Get(id); ok {
			a.Close()
			s.registry.Unregister(id)
		}
		if err := s.db.DeleteAgent(id); err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "Failed to delete agent")
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": id})

	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleAgentsCleanup cleans up offline Agents (RBAC: inventory:write)
// POST /api/agents/cleanup — the body may carry thresholdMinutes (a minute count; rows are filtered by last_seen
// cutoff, covering dead rows whose status still shows online); default/empty body/0 = clean up all offline
// (clean all by default). The threshold is freely filled by the frontend (N minutes/hours/days); the server only honors minutes.
// First mark agents in the DB that are "online" but not in the in-memory registry as offline, then clean up uniformly.
func (s *Server) handleAgentsCleanup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	// Optional body: {"thresholdMinutes": N}; empty body/missing field = 0 (all offline).
	// Negative numbers are meaningless; return 400 directly to prevent accidental cleanup.
	var body struct {
		ThresholdMinutes int `json:"thresholdMinutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}
	if body.ThresholdMinutes < 0 {
		s.handleError(w, r, http.StatusBadRequest, "thresholdMinutes must be >= 0")
		return
	}

	// 1. Mark agents in the DB marked online but actually disconnected as offline
	dbAgents, err := s.db.ListAgents()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to list agents")
		return
	}
	for _, a := range dbAgents {
		if a.Status == "online" {
			if _, active := s.registry.Get(a.ID); !active {
				_ = s.db.UpdateAgentStatus(a.ID, "offline", a.LastSeen)
			}
		}
	}

	// 2. Clean up by threshold (0 = all offline)
	removed, err := s.db.CleanupOfflineAgents(time.Duration(body.ThresholdMinutes) * time.Minute)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to cleanup agents")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "ok",
		"removed": removed,
		"count":   len(removed),
	})
}

// handleAgentSecret manages Agent secrets (RBAC: inventory:write)
func (s *Server) handleAgentSecret(w http.ResponseWriter, r *http.Request, id string) {
	agent, err := s.db.GetAgent(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "Agent not found")
		return
	}

	switch r.Method {
	case http.MethodPost:
		// Regenerate the secret
		newSecret, err := s.db.RegenerateAgentSecret(id)
		if err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "Failed to regenerate secret")
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"agentId": id,
			"secret":  newSecret,
			"message": "Agent secret regenerated. Save this secret, it won't be shown again.",
		})
	case http.MethodGet:
		// Check secret status
		hasSecret := agent.SecretHash != ""
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"agentId":    id,
			"hasSecret":  hasSecret,
			"configured": hasSecret,
		})
	case http.MethodDelete:
		// Delete the secret (will allow unauthenticated connections; not recommended)
		if err := s.db.UpdateAgentSecret(id, ""); err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "Failed to remove secret")
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"message": "Agent secret removed (authentication disabled)",
		})
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// storageAgentToResponse converts a storage Agent to the API response format
func storageAgentToResponse(agent *storage.Agent) map[string]interface{} {
	// capabilities stays as an array of objects (type/version/endpoint/metadata) -- web/mobile's
	// Capability.fromJson and workbench getRemoteServices both read cap.type/cap.metadata;
	// previously flattening it to []string broke all frontend capability checks (found during real-device acceptance, 2026-09-30).
	capabilities := agent.Capabilities
	if capabilities == nil {
		capabilities = []storage.Capability{}
	}

	return map[string]interface{}{
		"id":           agent.ID,
		"hostname":     agent.Hostname,
		"ip":           agent.IP,
		"localIps":     agent.LocalIPs,
		"region":       agent.Region,
		"zone":         agent.Zone,
		"capabilities": capabilities,
		"status":       agent.Status,
		"lastSeen":     agent.LastSeen.Unix(),
		"labels":       agent.Labels,
		"metadata":     agent.Metadata,
		"version":      agent.Version,
		"startedAt":    agent.StartedAt.Unix(),
		"virtType":     agent.VirtType,
		"virtRole":     agent.VirtRole,
		"services":     agent.Services,
	}
}

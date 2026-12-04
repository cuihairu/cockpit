package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Drift detection API (see docs/guide/drift-design.md for the design).
// Mounted under /api/agents/{id}/drift/... (the /agents/ branch of serveAPI forwards here):
//
//	POST /api/agents/{id}/drift/check  full comparison (nginx/cron/stack baseline vs current)
//	POST /api/agents/{id}/drift/diff   both sides' full text of a single object (M3, {kind, name})
//	POST /api/agents/{id}/drift/record manually record a baseline "current state wins" (M4, audited)
//
// The server purely forwards without persisting (D11); browse-style operations (check/diff) record no audit; agent-side
// errors are passed through verbatim.

// driftDiffKinds are the object kinds allowed by drift.diff (matching the agent-side whitelist)
var driftDiffKinds = map[string]bool{"nginx": true, "traefik": true, "cron": true, "stack": true}

// driftDiffMaxNameLen is the length limit for the diff target name (same rules as the agent side, defense on both ends)
const driftDiffMaxNameLen = 128

// handleDriftConfig handles the global scan config: GET returns the current interval and range; PUT validates then writes
// to Setting (see drift-design.md M2/D17). The path is global (/api/drift/config),
// not mounted under /agents/{id} - the scan config is not per-agent.
func (s *Server) handleDriftConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"scan_interval_seconds": s.GetDriftScanInterval(),
			"min":                   driftMinIntervalSeconds,
			"max":                   driftMaxIntervalSeconds,
			"default":               driftDefaultInterval,
		})
	case http.MethodPut:
		var req struct {
			ScanIntervalSeconds int `json:"scan_interval_seconds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
			return
		}
		if err := s.SetDriftScanInterval(req.ScanIntervalSeconds); err != nil {
			s.handleError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"scan_interval_seconds": req.ScanIntervalSeconds,
		})
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleAgentDriftAPI dispatches /api/agents/{id}/drift/{sub}
// rest is the part after "/agents/" (of the form "{agentID}/drift/check")
func (s *Server) handleAgentDriftAPI(w http.ResponseWriter, r *http.Request, rest string) {
	const suffix = "/drift/"
	idx := strings.Index(rest, suffix)
	if idx <= 0 {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	agentID := rest[:idx]
	sub := rest[idx+len(suffix):]
	if agentID == "" || sub == "" {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	if _, ok := s.registry.Get(agentID); !ok {
		s.handleError(w, r, http.StatusServiceUnavailable, "agent offline")
		return
	}

	switch {
	case sub == "check":
		if r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.forwardDriftRPC(w, r, agentID, "drift.check", nil)
	case sub == "diff":
		s.handleDriftDiff(w, r, agentID)
	case sub == "record":
		s.handleDriftRecord(w, r, agentID)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// decodeDriftTarget parses and validates {kind, name} (shared by diff and record, same rules on both ends)
func decodeDriftTarget(r *http.Request) (kind, name string, errMsg string, code int) {
	var req struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return "", "", "Invalid request body", http.StatusBadRequest
	}
	if !driftDiffKinds[req.Kind] {
		return "", "", "unknown kind (want nginx, traefik, cron or stack)", http.StatusBadRequest
	}
	if req.Name == "" {
		return "", "", "name required", http.StatusBadRequest
	}
	if len(req.Name) > driftDiffMaxNameLen {
		return "", "", fmt.Sprintf("name too long (max %d bytes)", driftDiffMaxNameLen), http.StatusBadRequest
	}
	return req.Kind, req.Name, "", 0
}

// handleDriftDiff handles POST /drift/diff: {kind, name} validated with the same rules as the agent, then forwarded
// (M3/D21). Browse in nature, no audit, same as check.
func (s *Server) handleDriftDiff(w http.ResponseWriter, r *http.Request, agentID string) {
	if r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	kind, name, errMsg, code := decodeDriftTarget(r)
	if errMsg != "" {
		s.handleError(w, r, code, errMsg)
		return
	}
	s.forwardDriftRPC(w, r, agentID, "drift.diff", map[string]interface{}{
		"kind": kind,
		"name": name,
	})
}

// handleDriftRecord handles POST /drift/record: record a baseline from the current content (M4/D24).
// The user actively changes the drift criteria - audit only after a successful forward (separated from the check/diff browse flow).
func (s *Server) handleDriftRecord(w http.ResponseWriter, r *http.Request, agentID string) {
	if r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	kind, name, errMsg, code := decodeDriftTarget(r)
	if errMsg != "" {
		s.handleError(w, r, code, errMsg)
		return
	}
	if !s.forwardDriftRPC(w, r, agentID, "drift.record", map[string]interface{}{
		"kind": kind,
		"name": name,
	}) {
		return
	}
	s.auditDriftRecord(r, agentID, kind, name)
}

// auditDriftRecord audits baseline registration (resourceID = kind/name, detail records the agent)
func (s *Server) auditDriftRecord(r *http.Request, agentID, kind, name string) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, audit.ActionDriftRecord, audit.ResourceDriftBaseline,
		kind+"/"+name,
		map[string]interface{}{"agent": agentID},
		s.getClientIP(r), r.UserAgent())
}

// forwardDriftRPC forwards the RPC and passes the result through (same structure as forwardLogsRPC); returns whether
// it succeeded (record uses this to decide whether to audit - an agent failure produces no audit record)
func (s *Server) forwardDriftRPC(w http.ResponseWriter, r *http.Request, agentID, method string,
	params map[string]interface{}) bool {

	resp, err := s.CallAgent(agentID, method, params)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return false
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "agent returned invalid response")
		return false
	}
	if rpcResp.Status == "error" {
		msg := rpcResp.Error
		if msg == "" {
			msg = "agent rejected the operation"
		}
		s.handleError(w, r, http.StatusBadGateway, msg)
		return false
	}
	data, _ := rpcResp.Data.(map[string]interface{})
	if data == nil {
		data = map[string]interface{}{}
	}
	s.writeJSON(w, http.StatusOK, data)
	return true
}

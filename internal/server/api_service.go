package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// systemd service management API (design in docs/guide/service-design.md).
// Mounted under /api/agents/{id}/services/... (serveAPI's /agents/ branch forwards here).
//
//	GET  /api/agents/{id}/services/status          overview (browsing, not audited)
//	GET  /api/agents/{id}/services                 service list (browsing, not audited)
//	POST /api/agents/{id}/services/daemon-reload   refresh manager config (audits service_action, D12)
//	GET  /api/agents/{id}/services/{unit}/file     unit file effective view (browsing, not audited, D13)
//	PUT  /api/agents/{id}/services/{unit}/file     save unit file (audits service_action, D13)
//	POST /api/agents/{id}/services/{unit}/{action} execute action (audits service_action)
//
// The server purely forwards without persisting (same discipline as cron D9): systemd is the single source of truth. Unit
// names and actions are validated with the same rules on both ends (whitelist + .service suffix); invalid requests get a direct 400
// from the server without spending an agent round-trip; agent-side errors are passed through as-is.

// Server-side unit name validation is the union of both backends' whitelists (D9.4): a systemd
// unit name or a Windows service name — either one passes and is forwarded; the server does not parse agent capability for
// exact matching, backend-specific strict validation is each agent's own last line of defense; the union is still a pure whitelist
// (no / \ NUL byte ..), no injection surface
var (
	serviceUnitNamePattern    = regexp.MustCompile(`^[A-Za-z0-9@._+-]+\.service$`)
	windowsServiceNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.\- ]{1,256}$`)
)

func validateServiceUnitName(unit string) error {
	if serviceUnitNamePattern.MatchString(unit) {
		return nil
	}
	if windowsServiceNamePattern.MatchString(unit) && unit != "." && unit != ".." {
		return nil
	}
	return fmt.Errorf("invalid unit name %q (expect *.service or windows service name)", unit)
}

// validateServiceAction server-side unit name and action validation (the agent side validates with the same rules per backend)
func validateServiceAction(unit, action string) error {
	if err := validateServiceUnitName(unit); err != nil {
		return err
	}
	switch action {
	case "start", "stop", "restart", "reload", "enable", "disable", "mask", "unmask":
		return nil
	}
	return fmt.Errorf("unsupported action %q", action)
}

// handleAgentServiceAPI dispatches /api/agents/{id}/services/{sub}
// rest is the part after "/agents/" (shaped like "{agentID}/services" or "{agentID}/services/nginx.service/restart")
func (s *Server) handleAgentServiceAPI(w http.ResponseWriter, r *http.Request, rest string) {
	const suffix = "/services"
	idx := strings.Index(rest, suffix)
	if idx <= 0 {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	agentID := rest[:idx]
	sub := rest[idx+len(suffix):]
	// sub looks like "", "/status", or "/nginx.service/restart"
	sub = strings.TrimPrefix(sub, "/")
	// idx > 0 guarantees agentID is non-empty, no need to re-check
	if _, ok := s.registry.Get(agentID); !ok {
		s.handleError(w, r, http.StatusServiceUnavailable, "agent offline")
		return
	}

	switch {
	case sub == "status" && r.Method == http.MethodGet:
		s.forwardServiceRPC(w, r, agentID, "service.status", nil, "", "")
	case sub == "" && r.Method == http.MethodGet:
		s.forwardServiceRPC(w, r, agentID, "service.list", nil, "", "")
	case sub == "daemon-reload" && r.Method == http.MethodPost:
		// systemd manager config refresh (D12): a global operation targeting no unit; sub has a single segment,
		// special-cased before the two-segment unit/action parsing (unit action routing is always two segments, no ambiguity)
		s.forwardServiceRPC(w, r, agentID, "service.daemon-reload", nil, "daemon-reload", "daemon-reload")
	case strings.HasSuffix(sub, "/file") && r.Method == http.MethodGet:
		// unit file effective view (D13, browsing not audited); GET does not overlap with the POST of unit actions
		s.handleUnitFile(w, r, agentID, sub, false)
	case strings.HasSuffix(sub, "/file") && r.Method == http.MethodPut:
		// unit file save (D13, audits details.action=unitfile-save)
		s.handleUnitFile(w, r, agentID, sub, true)
	case sub != "" && r.Method == http.MethodPost:
		parts := strings.Split(sub, "/")
		if len(parts) != 2 {
			s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
			return
		}
		unit, action := parts[0], parts[1]
		if err := validateServiceAction(unit, action); err != nil {
			s.handleError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		s.forwardServiceRPC(w, r, agentID, "service.action",
			map[string]interface{}{"name": unit, "action": action}, unit, action)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// unitFileBodyLimit cap on saved content (same value as agent-side unitFileContentLimit, defense on both ends)
const unitFileBodyLimit = 256 << 10

// handleUnitFile dispatches GET/PUT /{unit}/file (D13)
func (s *Server) handleUnitFile(w http.ResponseWriter, r *http.Request, agentID, sub string, saving bool) {
	unit := strings.TrimSuffix(sub, "/file")
	// only exactly two segments ({unit}/file) are allowed; extra segments mean 404
	if unit == "" || strings.Contains(unit, "/") {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	if err := validateServiceUnitName(unit); err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if !saving {
		s.forwardServiceRPC(w, r, agentID, "service.unitfile",
			map[string]interface{}{"name": unit}, "", "")
		return
	}
	var payload struct {
		Content string `json:"content"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, unitFileBodyLimit+1))
	if err != nil {
		s.handleError(w, r, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("unit file content exceeds limit (%d bytes)", unitFileBodyLimit))
		return
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// MaxBytesReader(limit+1) already guarantees Content stays within the cap (overrun errors while reading the body)
	s.forwardServiceRPC(w, r, agentID, "service.unitsave",
		map[string]interface{}{"name": unit, "content": payload.Content}, unit, "unitfile-save")
}

// forwardServiceRPC forwards the RPC and passes the result through; records an audit when action is non-empty
func (s *Server) forwardServiceRPC(w http.ResponseWriter, r *http.Request, agentID, method string,
	params map[string]interface{}, unit, action string) {

	resp, err := s.CallAgent(agentID, method, params)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "agent returned invalid response")
		return
	}
	if rpcResp.Status == "error" {
		// agent errors are passed through as-is (e.g. a systemctl stderr summary)
		msg := rpcResp.Error
		if msg == "" {
			msg = "agent rejected the operation"
		}
		s.handleError(w, r, http.StatusBadGateway, msg)
		return
	}
	data, _ := rpcResp.Data.(map[string]interface{})
	if data == nil {
		data = map[string]interface{}{}
	}

	if action != "" {
		username := "unknown"
		if userInfo, ok := auth.GetUserFromContext(r); ok {
			username = userInfo.Username
		}
		s.audit.LogResource(username, audit.ActionServiceAction, audit.ResourceService, unit,
			map[string]interface{}{"action": action, "agent": agentID},
			s.getClientIP(r), r.UserAgent())
	}
	s.writeJSON(w, http.StatusOK, data)
}

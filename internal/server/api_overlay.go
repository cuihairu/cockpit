package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Overlay networking observation and management API (design: docs/guide/overlay-design.md).
// Mounted under /api/agents/{id}/overlay/... (the /agents/ branch of serveAPI forwards here).
//
//	GET  /api/agents/{id}/overlay/status               networking tool snapshot (M1, browsing, not audited)
//	GET  /api/agents/{id}/overlay/daemon               daemon/service state (M3, browsing, not audited)
//	POST /api/agents/{id}/overlay/networks/{netId}/join  join a network (overlay:admin, audited as overlay_join)
//	POST /api/agents/{id}/overlay/networks/{netId}/leave leave a network (overlay:admin, audited as overlay_leave)
//	POST /api/agents/{id}/overlay/service               service start/stop/autostart (overlay:admin, audited as service_toggle)
//
// The server purely forwards and persists nothing (D9): the CLI is the source of truth. join/leave/service are writes:
// netId and parameters are validated on both ends (D23/D29; the agent side applies the same rules as a second gate);
// on success the response carries the agent-side refreshed status snapshot and identity (D26), and the server updates
// that agent's metadata.identity in the registry in place — the identity is reported via the response payload,
// leaving the WebSocket protocol surface untouched. Agent-side errors pass through verbatim; output is provider-whitelist-built.

// M3 write-operation parameter whitelist (same rules as agent rpc/overlay_write.go)
var (
	// overlayTailnetNameRe Tailscale tailnet name: `-` or a full tailnet DNS
	// suffix (>=2 label levels; fully anchored, see the anti-regression note with the same rule on the agent side) (D24/D29)
	overlayTailnetNameRe = regexp.MustCompile(`^(-|[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+)$`)
	// overlayServiceActionRe service verb whitelist (D27)
	overlayServiceActionRe = regexp.MustCompile(`^(start|stop|enable|disable)$`)
)

// overlayJoinableTools tools that support join/leave (wireguard/frp have no join semantics, D25)
var overlayJoinableTools = map[string]bool{"zerotier": true, "tailscale": true}

// handleAgentOverlayAPI dispatches /api/agents/{id}/overlay/{sub}
// rest is the part after "/agents/" (shaped like "{agentID}/overlay/status")
func (s *Server) handleAgentOverlayAPI(w http.ResponseWriter, r *http.Request, rest string) {
	const suffix = "/overlay/"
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
	case sub == "status" && r.Method == http.MethodGet:
		data, ok := s.overlayForward(w, r, agentID, "overlay.status", nil)
		if !ok {
			return
		}
		s.writeJSON(w, http.StatusOK, data)
	case sub == "daemon" && r.Method == http.MethodGet:
		data, ok := s.overlayForward(w, r, agentID, "overlay.daemon", nil)
		if !ok {
			return
		}
		s.writeJSON(w, http.StatusOK, data)
	case sub == "service" && r.Method == http.MethodPost:
		s.handleOverlayService(w, r, agentID)
	case strings.HasPrefix(sub, "networks/"):
		s.handleOverlayNetworkChange(w, r, agentID, strings.TrimPrefix(sub, "networks/"))
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// overlayForward common path for RPC forwarding: CallAgent -> decode -> status check -> data.
// On failure the response has already been written; returns ok=false.
func (s *Server) overlayForward(w http.ResponseWriter, r *http.Request, agentID, method string, params map[string]interface{}) (map[string]interface{}, bool) {
	resp, err := s.CallAgent(agentID, method, params)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return nil, false
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "agent returned invalid response")
		return nil, false
	}
	if rpcResp.Status == "error" {
		msg := rpcResp.Error
		if msg == "" {
			msg = "agent rejected the operation"
		}
		s.handleError(w, r, http.StatusBadGateway, msg)
		return nil, false
	}
	data, _ := rpcResp.Data.(map[string]interface{})
	if data == nil {
		data = map[string]interface{}{}
	}
	return data, true
}

// handleOverlayNetworkChange /networks/{netId}/join|leave (D29).
// netId is validated against the shape of the tool in the body (the two path segments jointly determine tool and action).
func (s *Server) handleOverlayNetworkChange(w http.ResponseWriter, r *http.Request, agentID, sub string) {
	parts := strings.Split(strings.Trim(sub, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || (parts[1] != "join" && parts[1] != "leave") {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	netID, verb := parts[0], parts[1]

	var body struct {
		Tool string `json:"tool"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "body must be {\"tool\": \"zerotier|tailscale\"}")
		return
	}
	if !overlayJoinableTools[body.Tool] {
		s.handleError(w, r, http.StatusBadRequest, "tool must be zerotier or tailscale (wireguard/frp have no join/leave semantics)")
		return
	}
	if body.Tool == "zerotier" && !ztNetworkIDRe.MatchString(netID) {
		s.handleError(w, r, http.StatusBadRequest, "invalid zerotier network id (expect 16 hex)")
		return
	}
	if body.Tool == "tailscale" && !overlayTailnetNameRe.MatchString(netID) {
		s.handleError(w, r, http.StatusBadRequest, "invalid tailnet name (expect - or tailnet domain)")
		return
	}

	method := "overlay.join"
	if verb == "leave" {
		method = "overlay.leave"
	}
	data, ok := s.overlayForward(w, r, agentID, method, map[string]interface{}{
		"tool":      body.Tool,
		"networkId": netID,
	})
	if !ok {
		return
	}
	// identity reporting (D26): the agent response payload carries the refreshed identity -> update the
	// registry in place so the CMDB cross-check takes effect immediately; if the payload omits identity, leave the old data alone
	if id, ok := data["identity"].(map[string]interface{}); ok && len(id) > 0 {
		if agent, ok := s.registry.Get(agentID); ok {
			agent.UpdateOverlayIdentity(id)
		}
	}
	action := "overlay_join"
	if verb == "leave" {
		action = "overlay_leave"
	}
	s.auditOverlay(r, action, fmt.Sprintf("%s/%s/%s", agentID, body.Tool, netID),
		map[string]interface{}{"tool": body.Tool, "networkId": netID})
	s.writeJSON(w, http.StatusOK, data)
}

// handleOverlayService POST /overlay/service (D27/D29): service start/stop/autostart.
func (s *Server) handleOverlayService(w http.ResponseWriter, r *http.Request, agentID string) {
	var body struct {
		Tool   string `json:"tool"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "body must be {\"tool\": ..., \"action\": \"start|stop|enable|disable\"}")
		return
	}
	if !overlayJoinableTools[body.Tool] {
		s.handleError(w, r, http.StatusBadRequest, "tool must be zerotier or tailscale")
		return
	}
	if !overlayServiceActionRe.MatchString(body.Action) {
		s.handleError(w, r, http.StatusBadRequest, "action must be start, stop, enable or disable")
		return
	}
	data, ok := s.overlayForward(w, r, agentID, "overlay.service", map[string]interface{}{
		"tool":   body.Tool,
		"action": body.Action,
	})
	if !ok {
		return
	}
	// the audit resourceID uses the unit name returned by the agent (the single source of truth of the
	// whitelist mapping lives on the agent side); if oddly absent, fall back to the tool name
	unit, _ := data["unit"].(string)
	if unit == "" {
		unit = body.Tool
	}
	s.auditOverlay(r, "service_toggle", fmt.Sprintf("%s/%s", agentID, unit),
		map[string]interface{}{"tool": body.Tool, "unit": unit, "action": body.Action})
	s.writeJSON(w, http.StatusOK, data)
}

// auditOverlay M3 local-side mutation audit (D29; style aligned with auditOverlayCloud).
func (s *Server) auditOverlay(r *http.Request, action, resourceID string, details interface{}) {
	username := ""
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, action, audit.ResourceOverlayNetwork,
		resourceID, details, s.getClientIP(r), r.UserAgent())
}

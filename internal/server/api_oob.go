package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Out-of-band fallback action surface API (see docs/design/oob-openwrt-bootstrap.md parts A/B).
//
//	POST /api/oob/wol      Wake a LAN target machine (agent side sends the WOL magic packet, audit trail kept)
//	POST /api/oob/probe    On-demand three-source liveness probe (agent-side independent ARP/ICMP/TCP three-state verdicts, audit trail kept)
//	POST /api/oob/discover Multi-provider read-only discovery negotiation (three-state capability arbitration is traceable)
//	GET  /api/oob/liveness Read the latest state of the periodic liveness probe (agent-pushed, in-memory state, with stale marker)
//	POST /api/oob/redirect Deploy fallback forwarding rules (dual confirmation + audit, credentials via vault oob/)
//	POST /api/oob/redirect/remove  Tear down forwarding rules (dual confirmation + audit)
//	POST /api/oob/redirect/sweep  Sweep already-expired cockpit rules (dual confirmation + audit)
//	GET  /api/oob/redirect Read the device's current full set of forwarding rules
//
// Boundary: endpoints only validate/forward/audit; MAC parsing, broadcast address derivation,
// UDP sending and the three-source probing all live on the agent side
// (internal/agent/rpc/oob_provider.go) — the server parses no MACs, derives no subnets, sends no packets; the actual send target returned by the agent is back-filled into the audit record and the response.
const oobAPIPrefix = "/api/oob/"

func (s *Server) registerOobAPI(mux *http.ServeMux) {
	mux.HandleFunc(oobAPIPrefix, func(w http.ResponseWriter, r *http.Request) {
		s.authService().Middleware(s.handleOobAPI)(w, r)
	})
}

func (s *Server) handleOobAPI(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, oobAPIPrefix), "/")
	switch {
	case len(parts) == 1 && parts[0] == "wol" && r.Method == http.MethodPost:
		s.handleOobWake(w, r)
	case len(parts) == 1 && parts[0] == "probe" && r.Method == http.MethodPost:
		s.handleOobProbe(w, r)
	case len(parts) == 1 && parts[0] == "discover" && r.Method == http.MethodPost:
		s.handleOobDiscover(w, r)
	case len(parts) == 1 && parts[0] == "liveness" && r.Method == http.MethodGet:
		s.handleOobLiveness(w, r)
	case len(parts) == 1 && parts[0] == "redirect" && r.Method == http.MethodPost:
		s.handleOobRedirect(w, r)
	case len(parts) == 2 && parts[0] == "redirect" && parts[1] == "remove" && r.Method == http.MethodPost:
		s.handleOobRedirectRemove(w, r)
	case len(parts) == 2 && parts[0] == "redirect" && parts[1] == "sweep" && r.Method == http.MethodPost:
		s.handleOobRedirectSweep(w, r)
	case len(parts) == 1 && parts[0] == "redirect" && r.Method == http.MethodGet:
		s.handleOobRedirectList(w, r)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// oobWakeRequest WOL request: agent_id and mac are required; target/iface/port are optional
// (when absent, the agent derives the broadcast address from its own first broadcastable non-loopback subnet).
type oobWakeRequest struct {
	AgentID string      `json:"agent_id"`
	MAC     string      `json:"mac"`
	Target  string      `json:"target"`
	Iface   string      `json:"iface"`
	Port    interface{} `json:"port"`
}

// handleOobWake forwards WOL to the agent (the agent-side oob provider performs the send).
func (s *Server) handleOobWake(w http.ResponseWriter, r *http.Request) {
	var req oobWakeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.AgentID == "" || req.MAC == "" {
		s.handleError(w, r, http.StatusBadRequest, "agent_id and mac required")
		return
	}
	agent, ok := s.registry.Get(req.AgentID)
	if !ok {
		s.handleError(w, r, http.StatusServiceUnavailable, "agent offline")
		return
	}
	if !agent.HasCapability("oob") {
		s.handleError(w, r, http.StatusNotFound, "oob capability not available")
		return
	}

	params := map[string]interface{}{"mac": req.MAC}
	if req.Target != "" {
		params["target"] = req.Target
	}
	if req.Iface != "" {
		params["iface"] = req.Iface
	}
	if req.Port != nil {
		params["port"] = req.Port
	}
	resp, err := s.CallAgent(req.AgentID, "oob.wol", params)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil || rpcResp.Status == "error" {
		msg := "failed to send wake packet"
		if rpcResp.Error != "" {
			msg = rpcResp.Error
		}
		s.handleError(w, r, http.StatusBadGateway, msg)
		return
	}

	data, _ := rpcResp.Data.(map[string]interface{})
	s.auditOobWake(r, req, data)
	s.writeJSON(w, http.StatusOK, rpcResp.Data)
}

// auditOobWake WOL audit: target MAC and the actual send target/byte count (back-filled by agent).
func (s *Server) auditOobWake(r *http.Request, req oobWakeRequest, data map[string]interface{}) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	details := map[string]interface{}{"mac": req.MAC}
	if target := data["target"]; target != nil {
		details["target"] = target
	}
	if sent := data["sent"]; sent != nil {
		details["sent"] = sent
	}
	s.audit.LogResource(username, audit.ActionOobWol, audit.ResourceOob, req.AgentID,
		details, s.getClientIP(r), r.UserAgent())
}

// oobProbeRequest liveness probe request: agent_id and ip are required; ports/timeout (seconds) are optional.
type oobProbeRequest struct {
	AgentID string        `json:"agent_id"`
	IP      string        `json:"ip"`
	Ports   []interface{} `json:"ports"`
	Timeout interface{}   `json:"timeout"`
}

// handleOobProbe forwards the three-source liveness probe to the agent (the three-state
// verdict is produced on the agent side; the server only validates/forwards/audits).
func (s *Server) handleOobProbe(w http.ResponseWriter, r *http.Request) {
	var req oobProbeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.AgentID == "" || req.IP == "" {
		s.handleError(w, r, http.StatusBadRequest, "agent_id and ip required")
		return
	}
	agent, ok := s.registry.Get(req.AgentID)
	if !ok {
		s.handleError(w, r, http.StatusServiceUnavailable, "agent offline")
		return
	}
	if !agent.HasCapability("oob") {
		s.handleError(w, r, http.StatusNotFound, "oob capability not available")
		return
	}

	params := map[string]interface{}{"ip": req.IP}
	if len(req.Ports) > 0 {
		params["ports"] = req.Ports
	}
	if req.Timeout != nil {
		params["timeout"] = req.Timeout
	}
	resp, err := s.CallAgent(req.AgentID, "oob.probe", params)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil || rpcResp.Status == "error" {
		msg := "failed to probe target"
		if rpcResp.Error != "" {
			msg = rpcResp.Error
		}
		s.handleError(w, r, http.StatusBadGateway, msg)
		return
	}

	s.auditOobProbe(r, req)
	s.writeJSON(w, http.StatusOK, rpcResp.Data)
}

// auditOobProbe liveness probe audit: target IP and port list; the three-state verdict is not
// written to the audit log (it is returned in the response, and the probe action itself is repeatable).
func (s *Server) auditOobProbe(r *http.Request, req oobProbeRequest) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	details := map[string]interface{}{"ip": req.IP}
	if len(req.Ports) > 0 {
		details["ports"] = req.Ports
	}
	s.audit.LogResource(username, audit.ActionOobProbe, audit.ResourceOob, req.AgentID,
		details, s.getClientIP(r), r.UserAgent())
}

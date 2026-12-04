package server

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/oob/redirect"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/vault"
)

// Fallback forwarding orchestration (part C, docs/design/oob-openwrt-bootstrap.md §3).
//
// Discipline:
//   - Dual confirmation: deploy requires confirm_label to equal the rule label; removal requires
//     confirm_name to equal the rule name (same precedent as handleBackupRestore's confirmName).
//   - Credentials: taken only from the vault's oob/<name> entries (same precedent as nas/<name>); the
//     plaintext flows only through in-memory state and the encrypted WS channel, never persisted, never in logs or audit plaintext.
//   - Rule names are generated on the agent side (expiry time goes into the name); the server only relays and keeps records.
//   - RBAC falls under the existing /api/oob prefix rules: reads use inventory:read, writes use inventory:write.

// oobVaultPrefix vault entry name prefix: oob/<name>
const oobVaultPrefix = "oob/"

// oobRedirectSpec forwarding spec (request body fragment).
type oobRedirectSpec struct {
	Label      string `json:"label"`
	Proto      string `json:"proto"`
	SrcZone    string `json:"src_zone"`
	DstZone    string `json:"dst_zone"`
	SrcIP      string `json:"src_ip,omitempty"`
	DstIP      string `json:"dst_ip"`
	SrcPort    int    `json:"src_port,omitempty"`
	DstPort    int    `json:"dst_port"`
	TTLSeconds int    `json:"ttl_seconds"`
}

// toRedirectSpec converts to the pure-logic-layer spec (TTL converted from seconds to a duration).
func (q oobRedirectSpec) toRedirectSpec() redirect.Spec {
	return redirect.Spec{
		Label:   q.Label,
		Proto:   q.Proto,
		SrcZone: q.SrcZone,
		DstZone: q.DstZone,
		SrcIP:   q.SrcIP,
		DstIP:   q.DstIP,
		SrcPort: q.SrcPort,
		DstPort: q.DstPort,
		TTL:     ttlSeconds(q.TTLSeconds),
	}
}

// ttlSeconds converts requested seconds to a duration: <=0 means use the default TTL (the redirect layer reconciles defaults and caps).
func ttlSeconds(secs int) time.Duration {
	if secs <= 0 {
		return 0
	}
	return time.Duration(secs) * time.Second
}

// vaultOobTarget resolves the oob/<name> entry into deploy connection parameters (host/port/username/
// password/insecure_tls). Plaintext stays only in the return value, never reaches logs.
func (s *Server) vaultOobTarget(name string) (map[string]interface{}, error) {
	if s.vaultProvider == nil {
		return nil, errors.New("vault unavailable")
	}
	e, err := s.vaultProvider.Read(oobVaultPrefix + name)
	if err != nil {
		if errors.Is(err, vault.ErrLocked) {
			return nil, errors.New("vault locked")
		}
		if errors.Is(err, vault.ErrNotFound) {
			return nil, errors.New("oob credential not found")
		}
		return nil, err
	}
	if e.Kind != "pair" && e.Kind != "password" {
		return nil, errors.New("oob credential is not a pair entry")
	}
	out := map[string]interface{}{}
	if addr := e.Meta["addr"]; addr != "" {
		host, port, err := net.SplitHostPort(addr)
		if err != nil || host == "" {
			// portless form (hostname/IP only) is used directly as host
			host = strings.TrimSpace(addr)
		}
		out["host"] = host
		if port != "" {
			if p, err := strconv.Atoi(port); err == nil {
				out["port"] = p
			}
		}
	}
	// empty credentials omit the key: on the agent side the default is anonymous ubus, avoiding the empty string being treated as a valid value
	if e.Username != "" {
		out["username"] = e.Username
	}
	if e.Value != "" {
		out["password"] = e.Value
	}
	if e.Meta["insecure_tls"] == "true" {
		out["insecure_tls"] = true
	}
	if out["host"] == nil {
		return nil, errors.New("oob credential has no addr")
	}
	return out, nil
}

// oobRedirectRequest deploy-forwarding-rule request.
type oobRedirectRequest struct {
	AgentID      string          `json:"agent_id"`
	Oob          string          `json:"oob"` // vault oob/<name> entry name
	Spec         oobRedirectSpec `json:"spec"`
	ConfirmLabel string          `json:"confirm_label"`
}

// handleOobRedirect POST /api/oob/redirect: deploys one forwarding rule after dual confirmation.
func (s *Server) handleOobRedirect(w http.ResponseWriter, r *http.Request) {
	var req oobRedirectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.AgentID == "" || req.Oob == "" {
		s.handleError(w, r, http.StatusBadRequest, "agent_id and oob required")
		return
	}
	if err := redirect.Spec(req.Spec.toRedirectSpec()).Validate(); err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	// dual confirmation: the label must match verbatim, so accidental touches cannot trigger it
	if req.ConfirmLabel != req.Spec.Label {
		s.handleError(w, r, http.StatusBadRequest, "confirm_label must match spec.label")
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
	conn, err := s.vaultOobTarget(req.Oob)
	if err != nil {
		s.handleError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	params := map[string]interface{}{
		"label":       req.Spec.Label,
		"proto":       req.Spec.Proto,
		"src_zone":    req.Spec.SrcZone,
		"dst_zone":    req.Spec.DstZone,
		"dst_ip":      req.Spec.DstIP,
		"dst_port":    req.Spec.DstPort,
		"ttl_seconds": req.Spec.TTLSeconds,
	}
	if req.Spec.SrcIP != "" {
		params["src_ip"] = req.Spec.SrcIP
	}
	if req.Spec.SrcPort > 0 {
		params["src_port"] = req.Spec.SrcPort
	}
	for k, v := range conn {
		params[k] = v
	}

	resp, err := s.CallAgent(req.AgentID, "oob.redirect", params)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil || rpcResp.Status == "error" {
		s.auditRedirectRefuse(r, req.AgentID, req.Spec.Label, rpcResp.Error)
		s.handleError(w, r, http.StatusBadGateway, "failed to apply redirect")
		return
	}
	s.auditOobRedirect(r, req, rpcResp.Data)
	s.writeJSON(w, http.StatusOK, rpcResp.Data)
}

// oobRedirectRemoveRequest tear-down-forwarding-rule request.
type oobRedirectRemoveRequest struct {
	AgentID     string `json:"agent_id"`
	Oob         string `json:"oob"`
	Name        string `json:"name"`
	ConfirmName string `json:"confirm_name"`
}

// handleOobRedirectRemove POST /api/oob/redirect/remove: removes the rule after dual confirmation.
func (s *Server) handleOobRedirectRemove(w http.ResponseWriter, r *http.Request) {
	var req oobRedirectRemoveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.AgentID == "" || req.Oob == "" || req.Name == "" {
		s.handleError(w, r, http.StatusBadRequest, "agent_id, oob and name required")
		return
	}
	if req.ConfirmName != req.Name {
		s.handleError(w, r, http.StatusBadRequest, "confirm_name must match name")
		return
	}
	if !redirect.Owned(req.Name) {
		s.handleError(w, r, http.StatusBadRequest, "name must be a cockpit-owned rule")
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
	conn, err := s.vaultOobTarget(req.Oob)
	if err != nil {
		s.handleError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	params := map[string]interface{}{"name": req.Name}
	for k, v := range conn {
		params[k] = v
	}
	resp, err := s.CallAgent(req.AgentID, "oob.redirect.remove", params)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil || rpcResp.Status == "error" {
		s.auditRedirectRefuse(r, req.AgentID, "", rpcResp.Error)
		s.handleError(w, r, http.StatusBadGateway, "failed to remove redirect")
		return
	}
	s.auditOobRedirectRemove(r, req, rpcResp.Data)
	s.writeJSON(w, http.StatusOK, rpcResp.Data)
}

// handleOobRedirectList GET /api/oob/redirect?agent_id=&oob= reads all rules currently on the device.
func (s *Server) handleOobRedirectList(w http.ResponseWriter, r *http.Request) {
	agentID := r.URL.Query().Get("agent_id")
	oob := r.URL.Query().Get("oob")
	if agentID == "" || oob == "" {
		s.handleError(w, r, http.StatusBadRequest, "agent_id and oob query required")
		return
	}
	agent, ok := s.registry.Get(agentID)
	if !ok {
		s.handleError(w, r, http.StatusServiceUnavailable, "agent offline")
		return
	}
	if !agent.HasCapability("oob") {
		s.handleError(w, r, http.StatusNotFound, "oob capability not available")
		return
	}
	conn, err := s.vaultOobTarget(oob)
	if err != nil {
		s.handleError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	resp, err := s.CallAgent(agentID, "oob.redirect.list", conn)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil || rpcResp.Status == "error" {
		s.handleError(w, r, http.StatusBadGateway, "failed to list redirects")
		return
	}
	s.writeJSON(w, http.StatusOK, rpcResp.Data)
}

// oobRedirectSweepRequest sweep request: the confirmation field lands on this package's credential entry name —
// the sweep's blast radius is "all expired rules on this device", so naming the vault entry names the device.
type oobRedirectSweepRequest struct {
	AgentID    string `json:"agent_id"`
	Oob        string `json:"oob"`
	ConfirmOob string `json:"confirm_oob"`
}

// handleOobRedirectSweep POST /api/oob/redirect/sweep: after dual confirmation, sweeps all
// expired cockpit rules on this device (what gets torn down is decided by the agent from the
// expiry time inside the rule name; the server only makes the designation and keeps the record).
func (s *Server) handleOobRedirectSweep(w http.ResponseWriter, r *http.Request) {
	var req oobRedirectSweepRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.AgentID == "" || req.Oob == "" {
		s.handleError(w, r, http.StatusBadRequest, "agent_id and oob required")
		return
	}
	if req.ConfirmOob != req.Oob {
		s.handleError(w, r, http.StatusBadRequest, "confirm_oob must match oob")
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
	conn, err := s.vaultOobTarget(req.Oob)
	if err != nil {
		s.handleError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	resp, err := s.CallAgent(req.AgentID, "oob.redirect.sweep", conn)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil || rpcResp.Status == "error" {
		// refusals are also recorded via ActionOobRedirect (same action as the deploy/remove refusals)
		s.auditRedirectRefuse(r, req.AgentID, "", rpcResp.Error)
		s.handleError(w, r, http.StatusBadGateway, "failed to sweep redirects")
		return
	}
	s.auditOobRedirectSweep(r, req, rpcResp.Data)
	s.writeJSON(w, http.StatusOK, rpcResp.Data)
}

// auditOobRedirectSweep sweep audit: target vault entry + the removal list returned by the agent.
func (s *Server) auditOobRedirectSweep(r *http.Request, req oobRedirectSweepRequest, data interface{}) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	details := map[string]interface{}{"oob": req.Oob}
	if m, ok := data.(map[string]interface{}); ok {
		if names, ok := m["removed"].([]interface{}); ok {
			removed := make([]string, 0, len(names))
			for _, n := range names {
				if v, ok := n.(string); ok {
					removed = append(removed, v)
				}
			}
			details["removed"] = removed
			details["count"] = len(removed)
		}
	}
	s.audit.LogResource(username, audit.ActionOobRedirectSweep, audit.ResourceOob, req.AgentID,
		details, s.getClientIP(r), r.UserAgent())
}

// auditOobRedirect deploy audit: the spec + the agent-generated rule name and expiry time.
func (s *Server) auditOobRedirect(r *http.Request, req oobRedirectRequest, data interface{}) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	details := map[string]interface{}{
		"label": req.Spec.Label,
		"proto": req.Spec.Proto,
		"src":   req.Spec.SrcZone,
		"dest":  req.Spec.DstZone,
		"dst":   req.Spec.DstIP + ":" + strconv.Itoa(req.Spec.DstPort),
		"oob":   req.Oob,
	}
	if req.Spec.SrcIP != "" {
		details["src_ip"] = req.Spec.SrcIP
	}
	if m, ok := data.(map[string]interface{}); ok {
		if name, ok := m["name"].(string); ok {
			details["name"] = name
		}
		if expiry, ok := m["expiry"].(float64); ok {
			details["expiry"] = int64(expiry)
		}
	}
	s.audit.LogResource(username, audit.ActionOobRedirect, audit.ResourceOob, req.AgentID,
		details, s.getClientIP(r), r.UserAgent())
}

// auditOobRedirectRemove removal audit: the rule name and the vault entry it belongs to.
func (s *Server) auditOobRedirectRemove(r *http.Request, req oobRedirectRemoveRequest, data interface{}) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	details := map[string]interface{}{"name": req.Name, "oob": req.Oob}
	s.audit.LogResource(username, audit.ActionOobRedirectRemove, audit.ResourceOob, req.AgentID,
		details, s.getClientIP(r), r.UserAgent())
}

// auditRedirectRefuse records when the agent refuses: failures must still be traceable to who tried the deploy.
// agent error text may contain spec fields but no credentials (agent-side errors are already constructed under this discipline).
func (s *Server) auditRedirectRefuse(r *http.Request, agentID, label, msg string) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	details := map[string]interface{}{"refused": true, "reason": msg}
	if label != "" {
		details["label"] = label
	}
	s.audit.LogResource(username, audit.ActionOobRedirect, audit.ResourceOob, agentID,
		details, s.getClientIP(r), r.UserAgent())
}

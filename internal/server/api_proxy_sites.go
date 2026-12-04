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

// Reverse proxy management API (design: docs/guide/proxy-design.md).
// Mounted under /api/agents/{id}/proxy/... (the /agents/ branch of serveAPI forwards here).
//
//	GET    /api/agents/{id}/proxy/status        overview (nginx version/config dir/reload method)
//	GET    /api/agents/{id}/proxy/sites         list sites owned by cockpit
//	GET    /api/agents/{id}/proxy/sites/{name}  view the site and the full rendered config
//	PUT    /api/agents/{id}/proxy/sites/{name}  apply the site (audited as proxy_apply)
//	DELETE /api/agents/{id}/proxy/sites/{name}  delete the site (audited as proxy_delete)
//
// The server purely forwards and persists nothing (D10): the agent-side fragment files are the
// single source of truth for site state. Parameter validation mirrors the agent's rules (defense
// on both ends); the nginx -t stderr summary passes through verbatim — it is the key information for the user to correct their input.

// validation rules exactly matching the agent-side ProxySite.validate (same rules on both ends)
var (
	proxySiteNameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	proxySiteDomainRe   = regexp.MustCompile(`^[A-Za-z0-9*.\-]{1,253}$`)
	proxySiteUpstreamRe = regexp.MustCompile(`^[A-Za-z0-9.:\-]{1,253}$`)
)

// proxyMaxExtra passthrough cap for extra directives (matches the agent's nginxMaxExtra)
const proxyMaxExtra = 4 * 1024

// proxySitePayload request body for applying a site
type proxySitePayload struct {
	Name        string   `json:"name"`
	ServerNames []string `json:"serverNames"`
	Upstream    string   `json:"upstream"`
	Scheme      string   `json:"scheme"`
	TLSCert     string   `json:"tlsCert"`
	TLSKey      string   `json:"tlsKey"`
	Websocket   bool     `json:"websocket"`
	Extra       string   `json:"extra"`
}

// validateProxySite validates site parameters (same rules as the agent's validate())
func validateProxySite(s *proxySitePayload) error {
	if !proxySiteNameRe.MatchString(s.Name) {
		return fmt.Errorf("invalid site name %q", s.Name)
	}
	if len(s.ServerNames) == 0 || len(s.ServerNames) > 16 {
		return fmt.Errorf("serverNames must contain 1-16 entries")
	}
	for _, d := range s.ServerNames {
		if !proxySiteDomainRe.MatchString(d) {
			return fmt.Errorf("invalid server name %q", d)
		}
	}
	if !proxySiteUpstreamRe.MatchString(s.Upstream) {
		return fmt.Errorf("invalid upstream %q", s.Upstream)
	}
	switch s.Scheme {
	case "http":
	case "https":
		if !strings.HasPrefix(s.TLSCert, "/") || !strings.HasPrefix(s.TLSKey, "/") {
			return fmt.Errorf("https requires absolute tlsCert and tlsKey paths")
		}
	default:
		return fmt.Errorf("scheme must be http or https")
	}
	if len(s.Extra) > proxyMaxExtra {
		return fmt.Errorf("extra directives too large (max %d bytes)", proxyMaxExtra)
	}
	return nil
}

// proxyRPCPrefix picks the RPC method prefix from the agent capability (M2 D16): the same
// REST endpoint set stays transparent to the backend. With both backends on one machine, nginx
// wins (legacy semantics unchanged, traefik is the upgrade path); with neither it falls back to nginx for compatibility.
func (s *Server) proxyRPCPrefix(agentID string) string {
	if a, ok := s.registry.Get(agentID); ok {
		for _, c := range a.Capabilities {
			if c.Type == "nginx-proxy" {
				return "nginx."
			}
			if c.Type == "traefik-proxy" {
				return "traefik."
			}
		}
	}
	return "nginx."
}

// handleAgentProxyAPI dispatches /api/agents/{id}/proxy/{rest}
// rest is the part after "/agents/" (shaped like "{agentID}/proxy/sites")
func (s *Server) handleAgentProxyAPI(w http.ResponseWriter, r *http.Request, rest string) {
	const suffix = "/proxy/"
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
		s.forwardProxyRPC(w, r, agentID, s.proxyRPCPrefix(agentID)+"status", nil, "", nil)
	case sub == "sites" && r.Method == http.MethodGet:
		s.forwardProxyRPC(w, r, agentID, s.proxyRPCPrefix(agentID)+"sites", nil, "", nil)
	case sub == "sites/" || strings.HasPrefix(sub, "sites/"):
		name := strings.TrimPrefix(sub, "sites/")
		s.handleProxySite(w, r, agentID, name)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// handleProxySite handles the three sites/{name} endpoints
func (s *Server) handleProxySite(w http.ResponseWriter, r *http.Request, agentID, name string) {
	if !proxySiteNameRe.MatchString(name) {
		s.handleError(w, r, http.StatusBadRequest, "invalid site name")
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.forwardProxyRPC(w, r, agentID, s.proxyRPCPrefix(agentID)+"site.get",
			map[string]interface{}{"name": name}, name, nil)
	case http.MethodPut:
		var payload proxySitePayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
			return
		}
		// the name in the URL and body must match (guards against the two disagreeing)
		if payload.Name != name {
			s.handleError(w, r, http.StatusBadRequest, "site name in URL and body must match")
			return
		}
		if err := validateProxySite(&payload); err != nil {
			s.handleError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		details := map[string]interface{}{
			"serverNames": payload.ServerNames,
			"upstream":    payload.Upstream,
			"scheme":      payload.Scheme,
		}
		s.forwardProxyRPC(w, r, agentID, s.proxyRPCPrefix(agentID)+"site.apply",
			map[string]interface{}{"site": payload}, name, details)
	case http.MethodDelete:
		s.forwardProxyRPC(w, r, agentID, s.proxyRPCPrefix(agentID)+"site.delete",
			map[string]interface{}{"name": name}, name,
			map[string]interface{}{})
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// forwardProxyRPC forwards the RPC and passes the result through; the method prefix is decided by
// the agent capability (nginx.* / traefik.*), and the server is blind to backend differences (M2 D16)
func (s *Server) forwardProxyRPC(w http.ResponseWriter, r *http.Request, agentID, method string,
	params map[string]interface{}, siteName string, details map[string]interface{}) {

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
		// the agent's error message (e.g. an nginx -t stderr summary) is key to the user correcting their input; pass it through verbatim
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

	// audit of mutation operations: records name/domains/upstream (certificates only as path references, never contents)
	if details != nil {
		username := "unknown"
		if userInfo, ok := auth.GetUserFromContext(r); ok {
			username = userInfo.Username
		}
		details["agent"] = agentID
		action := audit.ActionProxyApply
		if r.Method == http.MethodDelete {
			action = audit.ActionProxyDelete
		}
		s.audit.LogResource(username, action, audit.ResourceProxySite, siteName,
			details, s.getClientIP(r), r.UserAgent())
	}
	s.writeJSON(w, http.StatusOK, data)
}

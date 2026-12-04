package server

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/storage"
	"github.com/google/uuid"
)

// handleProxies fetches the proxy list
func (s *Server) handleProxies(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	agentID := r.URL.Query().Get("agent_id")

	var proxies []*storage.Proxy
	var err error
	if agentID != "" {
		proxies, err = s.db.ListProxies(agentID)
	} else {
		proxies, err = s.db.ListProxies("")
	}

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// gather status info
	result := make([]map[string]interface{}, len(proxies))
	for i, p := range proxies {
		result[i] = map[string]interface{}{
			"id":          p.ID,
			"name":        p.Name,
			"agentId":     p.AgentID,
			"proxyType":   p.ProxyType,
			"remotePort":  p.RemotePort,
			"target":      p.Target,
			"description": p.Description,
			"enabled":     p.Enabled,
			"createdAt":   p.CreatedAt,
			"updatedAt":   p.UpdatedAt,
		}

		// add status info (when the proxy manager is available)
		if s.proxyMgr != nil {
			if status, err := s.proxyMgr.GetProxyStatus(p.ID); err == nil {
				result[i]["status"] = status["status"]
				result[i]["connCount"] = status["connCount"]
			} else {
				result[i]["status"] = "stopped"
				result[i]["connCount"] = 0
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"data": result})
}

// handleProxyCreate creates a proxy (admin only)
func (s *Server) handleProxyCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// used for audit and CreatedBy (RBAC proxy:write is already enforced at the middleware layer)
	userInfo, _ := auth.GetUserFromContext(r)

	var req struct {
		Name        string `json:"name"`
		AgentID     string `json:"agentId"`
		ProxyType   string `json:"proxyType"`
		RemotePort  int    `json:"remotePort"`
		Target      string `json:"target"`
		Description string `json:"description"`
		PublicBind  bool   `json:"publicBind"` // explicitly allow public binding
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// validation
	if req.Name == "" || req.AgentID == "" || req.Target == "" || req.RemotePort <= 0 {
		http.Error(w, "Missing required fields", http.StatusBadRequest)
		return
	}

	// proxyType validation (decision 2026-10-08-2, closing out a documentation-consistency-audit follow-up
	// observation): the data plane only implements TCP dialing (proxy/handler.go DialTimeout hardcodes "tcp");
	// it previously accepted "udp" but forwarding still went over TCP — a silent mis-forward; now it fails honestly. Empty keeps the tcp default.
	if req.ProxyType == "" {
		req.ProxyType = "tcp"
	} else if req.ProxyType != "tcp" {
		http.Error(w, "Unsupported proxyType "+req.ProxyType+": data plane implements TCP only", http.StatusBadRequest)
		return
	}

	// check that the agent exists
	if _, err := s.db.GetAgent(req.AgentID); err != nil {
		http.Error(w, "Agent not found", http.StatusNotFound)
		return
	}

	// check whether the port is already occupied
	if existing, _ := s.db.GetProxyByRemotePort(req.RemotePort); existing != nil {
		http.Error(w, "Port already in use", http.StatusConflict)
		return
	}

	// warning: ports below 1024 require root privileges
	if req.RemotePort < 1024 {
		http.Error(w, "Ports below 1024 require root privileges", http.StatusBadRequest)
		return
	}

	// if public binding was not explicitly allowed, check whether it binds to 0.0.0.0
	if !req.PublicBind {
		// default behavior: refuse a potential public exposure
		// admins can explicitly allow it by setting publicBind=true
		// here we only log a warning; the actual binding is handled in the proxy manager
		http.Error(w, "For security, proxies bind to 127.0.0.1 by default. Set publicBind=true to allow 0.0.0.0 binding.", http.StatusBadRequest)
		return
	}

	// record the audit log
	// UserID is now string, no conversion needed
	s.audit.Log(&audit.LogEntry{
		UserID:   userInfo.UserID,
		Username: userInfo.Username,
		Action:   "create",
		Resource: "proxy",
		Details: map[string]interface{}{
			"name":       req.Name,
			"target":     req.Target,
			"remotePort": req.RemotePort,
			"publicBind": req.PublicBind,
		},
		IP:     s.getClientIP(r),
		Status: audit.StatusSuccess,
	})

	// create the proxy config
	proxy := &storage.Proxy{
		ID:          uuid.New().String(),
		Name:        req.Name,
		AgentID:     req.AgentID,
		ProxyType:   req.ProxyType,
		RemotePort:  req.RemotePort,
		Target:      req.Target,
		Description: req.Description,
		Enabled:     true,
		CreatedBy:   userInfo.Username,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}

	if err := s.db.CreateProxy(proxy); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// if enabled, start the proxy
	if proxy.Enabled && s.proxyMgr != nil {
		if err := s.proxyMgr.StartProxy(proxy); err != nil {
			// log the error but do not return, because the config is already saved
			http.Error(w, "Proxy created but failed to start: "+err.Error(), http.StatusAccepted)
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(proxy)
}

// handleProxyUpdate updates a proxy (admin only)
func (s *Server) handleProxyUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut && r.Method != http.MethodPatch {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// get the proxy ID from the URL
	// assume the URL format is /api/proxies/{id}
	// simplified handling here: read it from the request body

	var req struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		AgentID     string `json:"agentId"`
		ProxyType   string `json:"proxyType"`
		RemotePort  int    `json:"remotePort"`
		Target      string `json:"target"`
		Description string `json:"description"`
		Enabled     *bool  `json:"enabled"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.ID == "" {
		http.Error(w, "Missing proxy id", http.StatusBadRequest)
		return
	}

	// fetch the existing proxy
	proxy, err := s.db.GetProxy(req.ID)
	if err != nil {
		http.Error(w, "Proxy not found", http.StatusNotFound)
		return
	}

	// update fields
	if req.Name != "" {
		proxy.Name = req.Name
	}
	if req.AgentID != "" {
		proxy.AgentID = req.AgentID
	}
	// same proxyType validation as create (decision 2026-10-08-2): explicit updates also accept only tcp
	if req.ProxyType != "" && req.ProxyType != "tcp" {
		http.Error(w, "Unsupported proxyType "+req.ProxyType+": data plane implements TCP only", http.StatusBadRequest)
		return
	}
	if req.ProxyType != "" {
		proxy.ProxyType = req.ProxyType
	}
	if req.RemotePort > 0 {
		// check whether the new port is already occupied
		if existing, _ := s.db.GetProxyByRemotePort(req.RemotePort); existing != nil && existing.ID != req.ID {
			http.Error(w, "Port already in use", http.StatusConflict)
			return
		}
		proxy.RemotePort = req.RemotePort
	}
	if req.Target != "" {
		proxy.Target = req.Target
	}
	if req.Description != "" {
		proxy.Description = req.Description
	}
	if req.Enabled != nil {
		proxy.Enabled = *req.Enabled
	}
	proxy.UpdatedAt = time.Now()

	if err := s.db.UpdateProxy(proxy); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// reload the proxy
	if s.proxyMgr != nil {
		s.proxyMgr.ReloadProxy(proxy)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(proxy)
}

// handleProxyDelete deletes a proxy (admin only)
func (s *Server) handleProxyDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		ID string `json:"id"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		// try to get it from query parameters
		req.ID = r.URL.Query().Get("id")
	}

	if req.ID == "" {
		http.Error(w, "Missing proxy id", http.StatusBadRequest)
		return
	}

	// stop the proxy first
	if s.proxyMgr != nil {
		s.proxyMgr.StopProxy(req.ID)
	}

	// delete the config
	if err := s.db.DeleteProxy(req.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleProxyStatus fetches proxy status
func (s *Server) handleProxyStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if s.proxyMgr == nil {
		http.Error(w, "Proxy manager not available", http.StatusServiceUnavailable)
		return
	}

	proxyID := r.URL.Query().Get("id")
	if proxyID != "" {
		// fetch a single proxy's status
		status, err := s.proxyMgr.GetProxyStatus(proxyID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(status)
	} else {
		// fetch all proxies' status
		status := s.proxyMgr.GetAllStatus()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"data": status})
	}
}

// registerProxyAPI registers the proxy API
func (s *Server) registerProxyAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/proxies", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			s.authService().Middleware(s.handleProxies)(w, r)
		case http.MethodPost:
			s.authService().Middleware(s.handleProxyCreate)(w, r)
		case http.MethodPut, http.MethodPatch:
			s.authService().Middleware(s.handleProxyUpdate)(w, r)
		case http.MethodDelete:
			s.authService().Middleware(s.handleProxyDelete)(w, r)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/proxies/status", func(w http.ResponseWriter, r *http.Request) {
		s.authService().Middleware(s.handleProxyStatus)(w, r)
	})
}

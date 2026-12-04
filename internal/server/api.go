package server

import (
	"encoding/json"
	"net/http"
	"strings"
)

// serveAPI handles API requests
func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	// Set CORS
	setCORSHeaders(w)

	// Handle OPTIONS preflight requests
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	// Parse path (normalize trailing slash, /api/agents/ -> /api/agents)
	path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api"), "/")
	if path == "" {
		path = "/"
	}

	// Route dispatch
	switch {
	case path == "/status":
		s.handleStatus(w, r)
	case path == "/me":
		s.handleCurrentUser(w, r)
	case path == "/me/profile":
		s.handleCurrentUserProfile(w, r)
	case path == "/me/password":
		s.handleCurrentUserPassword(w, r)
	case path == "/settings":
		s.handleSettings(w, r)
	case path == "/agents":
		s.handleAgentsList(w, r)
	case path == "/agents/cleanup":
		s.handleAgentsCleanup(w, r)
	case path == "/drift/config":
		s.handleDriftConfig(w, r)
	case path == "/jobs" || strings.HasPrefix(path, "/jobs/"):
		// Execute Job (see api_jobs.go, jobs-design.md)
		s.handleJobsAPI(w, r, path)
	case path == "/workflows" || strings.HasPrefix(path, "/workflows/") ||
		path == "/workflow-runs" || strings.HasPrefix(path, "/workflow-runs/"):
		// Workflow orchestration (see api_workflow.go, workflow-design.md)
		s.handleWorkflowAPI(w, r, path)
	case path == "/approvals" || strings.HasPrefix(path, "/approvals/"):
		// Approval gate (see api_approvals.go, workflow-design.md M2d)
		s.handleApprovalsAPI(w, r, path)
	case path == "/upgrade" || strings.HasPrefix(path, "/upgrade/"):
		// Agent upgrade and rollback: artifact registration + upgrade intent state (see api_upgrade.go,
		// agent-upgrade-rollback.md)
		s.handleUpgradeAPI(w, r, path)
	case path == "/inventory/consistency":
		// CMDB consistency (see api_inventory.go, drift-design.md M6 D28/D30)
		s.handleInventoryConsistency(w, r)
	case path == "/smart/config":
		s.handleSmartConfig(w, r)
	case path == "/nas/config":
		s.handleNASConfig(w, r)
	case path == "/agent-tags" || strings.HasPrefix(path, "/agent-tags/"):
		s.handleAgentTagsAPI(w, r)
	case path == "/recordings":
		s.handleRecordings(w, r)
	case strings.HasPrefix(path, "/recordings/"):
		s.handleRecordings(w, r)
	case path == "/server-backups" || strings.HasPrefix(path, "/server-backups/"):
		s.handleServerBackups(w, r)
	case path == "/dns" || strings.HasPrefix(path, "/dns/"):
		s.handleDNS(w, r)
	case path == "/domains" || strings.HasPrefix(path, "/domains/"):
		// Service domain binding (see api_domain_bindings.go, domain-binding-design.md)
		s.handleDomainBindings(w, r)
	case path == "/overlay/cloud" || strings.HasPrefix(path, "/overlay/cloud/"):
		// Overlay network cloud management plane (see api_overlay_cloud.go, M2 D11-D19)
		s.handleOverlayCloud(w, r)
	case path == "/ddns" || strings.HasPrefix(path, "/ddns/"):
		s.handleDDNS(w, r)
	case path == "/acme" || strings.HasPrefix(path, "/acme/"):
		s.handleACME(w, r)
	case path == "/logs/search":
		// Cross-machine federated log search (global endpoint, see api_logs_search.go M3/D11)
		s.handleLogsSearch(w, r)
	case strings.HasPrefix(path, "/agents/"):
		agentID := strings.TrimPrefix(path, "/agents/")
		// agent tags GET/PUT /agents/{id}/tags (see api_tags.go)
		if strings.HasSuffix(agentID, "/tags") {
			s.handleAgentTagAssignAPI(w, r, agentID)
			return
		}
		// Upgrade intent POST /agents/{id}/upgrade (see api_upgrade.go,
		// agent-upgrade-rollback.md section 3.2; not bulk, single agent only)
		if strings.HasSuffix(agentID, "/upgrade") {
			s.handleAgentUpgrade(w, r, strings.TrimSuffix(agentID, "/upgrade"))
			return
		}
		// Remote file management /agents/{id}/files/... (see api_files.go)
		if strings.Contains(agentID, "/files/") {
			s.handleAgentFilesAPI(w, r, agentID)
			return
		}
		// Reverse proxy management /agents/{id}/proxy/... (see api_proxy_sites.go)
		if strings.Contains(agentID, "/proxy/") {
			s.handleAgentProxyAPI(w, r, agentID)
			return
		}
		// Scheduled task management /agents/{id}/cron/... (see api_cron.go)
		if strings.Contains(agentID, "/cron/") {
			s.handleAgentCronAPI(w, r, agentID)
			return
		}
		// systemd service management /agents/{id}/services/... (see api_service.go;
		// bare GET /agents/{id}/services is the service list endpoint, HasSuffix fallback --
		// caught in real-machine acceptance: with only Contains "/services/", the bare list falls into handleAgentGet
		// reporting 404 Agent not found, making the whole Web service page list unreachable)
		if strings.HasSuffix(agentID, "/services") || strings.Contains(agentID, "/services/") {
			s.handleAgentServiceAPI(w, r, agentID)
			return
		}
		// Service health probe /agents/{id}/health[/probes/{id}/check] (see api_service_health.go)
		if strings.HasSuffix(agentID, "/health") || strings.Contains(agentID, "/health/") {
			s.handleAgentHealthAPI(w, r, agentID)
			return
		}
		// NAS storage observation /agents/{id}/nas/... (see api_nas.go)
		if strings.Contains(agentID, "/nas/") {
			s.handleAgentNASAPI(w, r, agentID)
			return
		}
		// Remote log query /agents/{id}/logs/... (see api_logs.go)
		if strings.Contains(agentID, "/logs/") {
			s.handleAgentLogsAPI(w, r, agentID)
			return
		}
		// Drift detection /agents/{id}/drift/... (see api_drift.go)
		if strings.Contains(agentID, "/drift/") {
			s.handleAgentDriftAPI(w, r, agentID)
			return
		}
		// agent domain list /agents/{id}/domains[/snippet] (see api_domain_bindings.go, D7)
		if strings.HasSuffix(agentID, "/domains") || strings.Contains(agentID, "/domains/") {
			s.handleAgentDomainsAPI(w, r, agentID)
			return
		}
		// Overlay tool observation /agents/{id}/overlay/... (see api_overlay.go)
		if strings.Contains(agentID, "/overlay/") {
			s.handleAgentOverlayAPI(w, r, agentID)
			return
		}
		// SMART disk health /agents/{id}/smart/... (see api_smart.go)
		if strings.Contains(agentID, "/smart/") {
			s.handleAgentSmartAPI(w, r, agentID)
			return
		}
		// Local virtualization read-only surface /agents/{id}/virt/... (see api_virt.go)
		if strings.Contains(agentID, "/virt/") {
			s.handleAgentVirtAPI(w, r, agentID)
			return
		}
		// Firewall rule set snapshot /agents/{id}/firewall/... (see api_firewall.go)
		if strings.Contains(agentID, "/firewall/") {
			s.handleAgentFirewallAPI(w, r, agentID)
			return
		}
		// Handle /agents/{id}/secret sub-path
		if strings.HasSuffix(agentID, "/secret") {
			s.handleAgentSecret(w, r, strings.TrimSuffix(agentID, "/secret"))
			return
		}
		s.handleAgentGet(w, r, agentID)
	case strings.HasPrefix(path, "/resources/"):
		s.handleResources(w, r, strings.TrimPrefix(path, "/resources/"))
	case path == "/users":
		s.handleUsers(w, r)
	case strings.HasPrefix(path, "/users/"):
		s.handleUserActions(w, r, strings.TrimPrefix(path, "/users/"))
	case path == "/roles":
		// Role CRUD (see api_roles.go, rbac-design.md note 4)
		s.handleRoles(w, r)
	case strings.HasPrefix(path, "/roles/"):
		s.handleRoleActions(w, r, strings.TrimPrefix(path, "/roles/"))
	case path == "/alerts" || path == "/alerts/read-all":
		s.handleAlertsList(w, r)
	case strings.HasPrefix(path, "/alerts/"):
		s.handleAlertActions(w, r, strings.TrimPrefix(path, "/alerts/"))
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// writeJSON writes a JSON response
func (s *Server) writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

// handleError handles errors
func (s *Server) handleError(w http.ResponseWriter, r *http.Request, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error": message,
	})
}

// writeList outputs a standard paginated list response (page=1, single page).
// Used for resource list endpoints that return all data at once, avoiding boilerplate repeated in 6 places (DRY).
func (s *Server) writeList(w http.ResponseWriter, items interface{}, count int) {
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"data":       items,
		"total":      count,
		"page":       1,
		"pageSize":   count,
		"totalPages": 1,
	})
}

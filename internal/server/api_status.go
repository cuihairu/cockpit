package server

import (
	"net/http"
	"time"
)

// handleStatus gets the system status
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	stats := s.db.GetStats()

	status := map[string]interface{}{
		"services": map[string]interface{}{
			"running": stats.ServicesUp,
			"down":    stats.ServicesDown,
			"unknown": 0,
		},
		"domains": map[string]interface{}{
			"valid":    stats.DomainsActive,
			"expiring": 0,
		},
		"certificates": map[string]interface{}{
			"valid":    stats.CertificatesValid,
			"expiring": stats.CertificatesExpiring,
		},
		"infrastructure": map[string]interface{}{
			"total":  stats.AgentsTotal,
			"online": stats.AgentsOnline,
		},
		// Agent expiry threshold (minutes, 0=auto-expiry disabled): the web list hides
		// expired rows based on this and shows the convention next to the cleanup button (D-2026-10-08-3)
		"agentExpireMinutes": int(s.agentExpireThreshold() / time.Minute),
	}

	s.writeJSON(w, http.StatusOK, status)
}

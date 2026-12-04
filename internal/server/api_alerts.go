package server

import (
	"net/http"
	"strings"

	"github.com/cuihairu/cockpit/internal/auth"
)

// ============ alert/notification handling ============

// handleAlertsList gets the alert list or marks all as read
func (s *Server) handleAlertsList(w http.ResponseWriter, r *http.Request) {
	// Get the current user
	_, ok := auth.GetUserFromContext(r)
	if !ok {
		s.handleError(w, r, http.StatusUnauthorized, "Unauthorized")
		return
	}

	// Handle the request to mark all as read
	if r.Method == http.MethodPut && r.URL.Path == "/api/alerts/read-all" {
		if err := s.db.MarkAllAlertsAsRead(); err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "Failed to mark all alerts as read")
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"message": "All alerts marked as read"})
		return
	}

	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	alerts, err := s.db.ListAlerts(50) // most recent 50
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to list alerts")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"data":  alerts,
		"total": len(alerts),
	})
}

// handleAlertActions handles alert actions
func (s *Server) handleAlertActions(w http.ResponseWriter, r *http.Request, path string) {
	// Get the current user
	_, ok := auth.GetUserFromContext(r)
	if !ok {
		s.handleError(w, r, http.StatusUnauthorized, "Unauthorized")
		return
	}

	parts := strings.Split(path, "/") // strings.Split always returns at least one element

	alertID := parts[0]
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	switch {
	case action == "read" && r.Method == http.MethodPut:
		s.handleMarkAlertAsRead(w, r, alertID)
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleMarkAlertAsRead marks an alert as read
func (s *Server) handleMarkAlertAsRead(w http.ResponseWriter, r *http.Request, id string) {
	if err := s.db.MarkAlertAsRead(id); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to mark alert as read")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{"message": "Alert marked as read"})
}

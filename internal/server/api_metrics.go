package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

// registerMetricsAPI registers the system metrics API
func (s *Server) registerMetricsAPI(mux *http.ServeMux) {
	// get system info snapshots (all Agents)
	mux.HandleFunc("/api/metrics/snapshots", func(w http.ResponseWriter, r *http.Request) {
		s.authService().Middleware(s.handleSnapshots)(w, r)
	})

	// get a single Agent's system info
	mux.HandleFunc("/api/metrics/snapshot", func(w http.ResponseWriter, r *http.Request) {
		s.authService().Middleware(s.handleSnapshot)(w, r)
	})

	// get historical metrics
	mux.HandleFunc("/api/metrics/history", func(w http.ResponseWriter, r *http.Request) {
		s.authService().Middleware(s.handleMetricsHistory)(w, r)
	})
}

// handleSnapshots gets all system info snapshots
func (s *Server) handleSnapshots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	snapshots, err := s.db.ListSystemInfoSnapshots()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"data": snapshots})
}

// handleSnapshot gets a single Agent's system info
func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	agentID := r.URL.Query().Get("agent_id")
	if agentID == "" {
		http.Error(w, "Missing agent_id parameter", http.StatusBadRequest)
		return
	}

	snapshot, err := s.db.GetSystemInfoSnapshot(agentID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(snapshot)
}

// handleMetricsHistory gets historical metrics
func (s *Server) handleMetricsHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	agentID := r.URL.Query().Get("agent_id")
	if agentID == "" {
		http.Error(w, "Missing agent_id parameter", http.StatusBadRequest)
		return
	}

	// parse the time range
	var start, end time.Time
	if startStr := r.URL.Query().Get("start"); startStr != "" {
		if ts, err := strconv.ParseInt(startStr, 10, 64); err == nil {
			start = time.Unix(ts, 0)
		}
	} else {
		// default to the last 24 hours
		start = time.Now().Add(-24 * time.Hour)
	}

	if endStr := r.URL.Query().Get("end"); endStr != "" {
		if ts, err := strconv.ParseInt(endStr, 10, 64); err == nil {
			end = time.Unix(ts, 0)
		}
	} else {
		end = time.Now()
	}

	// parse the limit
	limit := 1000
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 {
			limit = l
		}
	}

	metrics, err := s.db.GetSystemMetricsByTimeRange(agentID, start, end)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// cap the number of results returned
	if len(metrics) > limit {
		metrics = metrics[:limit]
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"data":  metrics,
		"start": start.Unix(),
		"end":   end.Unix(),
		"count": len(metrics),
	})
}

package server

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/cuihairu/cockpit/internal/alert"
	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/probe"
)

// Probe and notification API (probe enhancement, design: docs/guide/probe-enhance-design.md).
//
//	GET  /api/probe/config          probe interval + failure threshold + alert thresholds (M2 expansion)
//	PUT  /api/probe/config          full save (per-field validation persisted + immediate effect + audited)
//	GET  /api/probe/history         probe history (latest N entries per target, heartbeat tile data source)
//	GET  /api/notification/status   notification service status (channel summaries + event toggles, no credentials)
//	POST /api/notification/test     send a test notification to all channels (audited)
const (
	probeAPIPrefix        = "/api/probe/"
	notificationAPIPrefix = "/api/notification/"
)

// probeHistoryMaxLimit per-query history cap; probeHistoryTypes target types that can be queried
const (
	probeHistoryDefaultLimit = 50
	probeHistoryMaxLimit     = 200
)

var probeHistoryTypes = map[string]bool{"service": true, "domain": true, "certificate": true}

func (s *Server) registerProbeAPI(mux *http.ServeMux) {
	mux.HandleFunc(probeAPIPrefix, func(w http.ResponseWriter, r *http.Request) {
		s.authService().Middleware(s.handleProbeAPI)(w, r)
	})
	mux.HandleFunc(notificationAPIPrefix, func(w http.ResponseWriter, r *http.Request) {
		s.authService().Middleware(s.handleNotificationAPI)(w, r)
	})
}

func (s *Server) handleProbeAPI(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/probe/config":
		switch r.Method {
		case http.MethodGet:
			s.handleProbeConfigGet(w, r)
		case http.MethodPut:
			s.handleProbeConfigPut(w, r)
		default:
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "/api/probe/history":
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleProbeHistory(w, r)
	case "/api/probe/targets":
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleProbeTargets(w, r)
	case "/api/probe/windows":
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleProbeWindows(w, r)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// probeConfigResponse probe and alert threshold config view (M2/D14: the interval field keeps its semantics;
// the remaining fields are new in M2)
type probeConfigResponse struct {
	IntervalSeconds   int64 `json:"interval_seconds"`
	FailThreshold     int   `json:"fail_threshold"`
	DiskPercent       int   `json:"disk_percent"`
	MemoryPercent     int   `json:"memory_percent"`
	CertWarnDays      int   `json:"cert_warn_days"`
	CertInfoDays      int   `json:"cert_info_days"`
	MinIntervalSecond int64 `json:"min_interval_seconds"`
	MaxIntervalSecond int64 `json:"max_interval_seconds"`
	MinFailThreshold  int   `json:"min_fail_threshold"`
	MaxFailThreshold  int   `json:"max_fail_threshold"`
	MinPercent        int   `json:"min_percent"`
	MaxPercent        int   `json:"max_percent"`
}

// alertThresholds reads alert thresholds from the Setting table (falls back to defaults when absent);
// alert.Generator refreshes itself every round, so the server side can just read the DB directly without depending on its instance
func (s *Server) alertThresholds() (disk, mem, warnDays, infoDays int) {
	disk, mem = alert.DefaultDiskThreshold, alert.DefaultMemoryThreshold
	warnDays, infoDays = alert.DefaultCertWarnDays, alert.DefaultCertInfoDays
	readInt := func(key string, dst *int) {
		if v, err := s.db.GetSetting(key); err == nil && v != "" {
			if n, convErr := strconv.Atoi(v); convErr == nil {
				*dst = n
			}
		}
	}
	readInt(alert.DiskThresholdSettingKey, &disk)
	readInt(alert.MemoryThresholdSettingKey, &mem)
	readInt(alert.CertWarnDaysSettingKey, &warnDays)
	readInt(alert.CertInfoDaysSettingKey, &infoDays)
	return
}

func (s *Server) handleProbeConfigGet(w http.ResponseWriter, r *http.Request) {
	if s.probeRunner == nil {
		s.handleError(w, r, http.StatusServiceUnavailable, "probe runner not started")
		return
	}
	disk, mem, warnDays, infoDays := s.alertThresholds()
	s.writeJSON(w, http.StatusOK, probeConfigResponse{
		IntervalSeconds:   int64(s.probeRunner.Interval() / time.Second),
		FailThreshold:     s.probeRunner.FailThreshold(),
		DiskPercent:       disk,
		MemoryPercent:     mem,
		CertWarnDays:      warnDays,
		CertInfoDays:      infoDays,
		MinIntervalSecond: probe.MinIntervalSeconds,
		MaxIntervalSecond: probe.MaxIntervalSeconds,
		MinFailThreshold:  probe.MinFailThreshold,
		MaxFailThreshold:  probe.MaxFailThreshold,
		MinPercent:        alert.MinPercentThreshold,
		MaxPercent:        alert.MaxPercentThreshold,
	})
}

func (s *Server) handleProbeConfigPut(w http.ResponseWriter, r *http.Request) {
	if s.probeRunner == nil {
		s.handleError(w, r, http.StatusServiceUnavailable, "probe runner not started")
		return
	}

	var req probeConfigResponse
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	switch {
	case req.IntervalSeconds < probe.MinIntervalSeconds || req.IntervalSeconds > probe.MaxIntervalSeconds:
		s.handleError(w, r, http.StatusBadRequest, "interval_seconds out of range [30, 3600]")
	case req.FailThreshold < probe.MinFailThreshold || req.FailThreshold > probe.MaxFailThreshold:
		s.handleError(w, r, http.StatusBadRequest, "fail_threshold out of range [1, 10]")
	case req.DiskPercent < alert.MinPercentThreshold || req.DiskPercent > alert.MaxPercentThreshold:
		s.handleError(w, r, http.StatusBadRequest, "disk_percent out of range [50, 99]")
	case req.MemoryPercent < alert.MinPercentThreshold || req.MemoryPercent > alert.MaxPercentThreshold:
		s.handleError(w, r, http.StatusBadRequest, "memory_percent out of range [50, 99]")
	case req.CertWarnDays < alert.MinCertWarnDays || req.CertWarnDays > alert.MaxCertWarnDays:
		s.handleError(w, r, http.StatusBadRequest, "cert_warn_days out of range [1, 90]")
	case req.CertInfoDays < alert.MinCertInfoDays || req.CertInfoDays > alert.MaxCertInfoDays:
		s.handleError(w, r, http.StatusBadRequest, "cert_info_days out of range [1, 365]")
	case req.CertInfoDays < req.CertWarnDays:
		// an info tier below the warn tier would turn the warn tier into a dead zone
		s.handleError(w, r, http.StatusBadRequest, "cert_info_days must be >= cert_warn_days")
	default:
		s.saveProbeConfig(w, r, &req)
	}
}

// saveProbeConfig persistence and activation after validation passes (D14: a single audit entry)
func (s *Server) saveProbeConfig(w http.ResponseWriter, r *http.Request, req *probeConfigResponse) {
	interval := time.Duration(req.IntervalSeconds) * time.Second
	s.probeRunner.SetInterval(interval)
	s.probeRunner.SetFailThreshold(req.FailThreshold)

	settings := map[string]string{
		probe.IntervalSettingKey:        strconv.FormatInt(req.IntervalSeconds, 10),
		probe.FailThresholdSettingKey:   strconv.Itoa(req.FailThreshold),
		alert.DiskThresholdSettingKey:   strconv.Itoa(req.DiskPercent),
		alert.MemoryThresholdSettingKey: strconv.Itoa(req.MemoryPercent),
		alert.CertWarnDaysSettingKey:    strconv.Itoa(req.CertWarnDays),
		alert.CertInfoDaysSettingKey:    strconv.Itoa(req.CertInfoDays),
	}
	for key, value := range settings {
		if err := s.db.SetSetting(key, value); err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "Failed to save probe config")
			return
		}
	}

	s.auditProbeConfig(r, req)
	log.Printf("[probe] config updated by API (interval %s, fail_threshold %d, disk %d%%, mem %d%%, cert %d/%dd)",
		interval, req.FailThreshold, req.DiskPercent, req.MemoryPercent, req.CertWarnDays, req.CertInfoDays)
	s.writeJSON(w, http.StatusOK, req)
}

func (s *Server) auditProbeConfig(r *http.Request, req *probeConfigResponse) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, audit.ActionUpdate, audit.ResourceProbe, probe.IntervalSettingKey,
		map[string]interface{}{
			"interval_seconds": req.IntervalSeconds,
			"fail_threshold":   req.FailThreshold,
			"disk_percent":     req.DiskPercent,
			"memory_percent":   req.MemoryPercent,
			"cert_warn_days":   req.CertWarnDays,
			"cert_info_days":   req.CertInfoDays,
		},
		s.getClientIP(r), r.UserAgent())
}

// handleProbeHistory probe history query (D11): resource_type + resource_id are required,
// limit defaults to 50 and caps at 200, ordered by checked_at descending
func (s *Server) handleProbeHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	resourceType := q.Get("resource_type")
	resourceID := q.Get("resource_id")
	if !probeHistoryTypes[resourceType] || resourceID == "" {
		s.handleError(w, r, http.StatusBadRequest, "resource_type (service|domain|certificate) and resource_id are required")
		return
	}

	limit := probeHistoryDefaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > probeHistoryMaxLimit {
			s.handleError(w, r, http.StatusBadRequest, "limit must be in [1, 200]")
			return
		}
		limit = n
	}

	results, err := s.db.ListProbeResults(resourceType, resourceID, limit)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to load probe history")
		return
	}
	// gorm Find always returns a non-nil empty slice on empty tables, no fallback needed
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"results": results})
}

// handleProbeTargets probe target snapshot lookup (service-detection agent B5): the latest
// observation of every agent's targets (unknown/healthy/faulty + last probe time/error).
func (s *Server) handleProbeTargets(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.ListProbeTargets()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to load probe targets")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"targets": rows})
}

// handleProbeWindows fault window lookup (service-detection agent B5): optional agent_id/target
// filters, ordered by started_at descending, limit defaults to 50 and caps at 200.
func (s *Server) handleProbeWindows(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	agentID := q.Get("agent_id")
	target := q.Get("target")
	limit := probeHistoryDefaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > probeHistoryMaxLimit {
			s.handleError(w, r, http.StatusBadRequest, "limit must be in [1, 200]")
			return
		}
		limit = n
	}
	rows, err := s.db.ListProbeWindows(agentID, target, limit)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to load probe windows")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"windows": rows})
}

func (s *Server) handleNotificationAPI(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/notification/status":
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleNotificationStatus(w, r)
	case "/api/notification/test":
		if r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleNotificationTest(w, r)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// notificationStatusResponse notification service status view (channels expose summaries only, no credentials)
type notificationStatusResponse struct {
	Enabled  bool                   `json:"enabled"`
	Channels []notificationSummary  `json:"channels"`
	Events   []notificationEventRow `json:"events"`
}

type notificationSummary struct {
	Channel string `json:"channel"`
	Target  string `json:"target"`
}

type notificationEventRow struct {
	Type    string `json:"type"`
	Enabled bool   `json:"enabled"`
}

func (s *Server) handleNotificationStatus(w http.ResponseWriter, r *http.Request) {
	resp := notificationStatusResponse{Channels: []notificationSummary{}, Events: []notificationEventRow{}}
	if s.notifier != nil {
		resp.Enabled = s.notifier.Enabled()
		for _, c := range s.notifier.ChannelSummaries() {
			resp.Channels = append(resp.Channels, notificationSummary{Channel: c.Channel, Target: c.Target})
		}
	}
	if s.cfg != nil && s.cfg.Notification != nil {
		for _, ec := range s.cfg.Notification.Events {
			if ec == nil {
				continue
			}
			resp.Events = append(resp.Events, notificationEventRow{Type: ec.Type, Enabled: ec.Enabled})
		}
	}
	s.writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleNotificationTest(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil || !s.notifier.Enabled() {
		s.handleError(w, r, http.StatusServiceUnavailable, "notification not enabled (check config.yaml notification section)")
		return
	}

	results := s.notifier.TestAll(r.Context())

	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	sent, failed := 0, 0
	details := make([]map[string]interface{}, 0, len(results))
	for _, res := range results {
		if res.OK {
			sent++
		} else {
			failed++
		}
		details = append(details, map[string]interface{}{
			"channel": res.Channel, "target": res.Target, "ok": res.OK, "error": res.Error,
		})
	}
	s.audit.LogResource(username, "test", audit.ResourceNotification, "channels",
		map[string]interface{}{"sent": sent, "failed": failed, "results": details},
		s.getClientIP(r), r.UserAgent())

	s.writeJSON(w, http.StatusOK, map[string]interface{}{"results": results})
}

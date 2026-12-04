package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Service health probe and self-heal API (design in docs/guide/service-health-design.md).
// Mounted under /api/agents/{id}/health (serveAPI's /agents/ branch forwards here).
//
//	GET  /api/agents/{id}/health                        overview: config + runtime state (live pull when online, falls back to cached gray state when offline)
//	PUT  /api/agents/{id}/health                        save probes/whitelist (audits service_health_config; pushes when online, re-pushed on registration when offline)
//	POST /api/agents/{id}/health/probes/{probeId}/check run a probe immediately (forwards service.health.now, read semantics, not audited)
//
// The server is the single source of truth for config (D3, Setting KV); the agent only holds a runtime copy. Validation
// rules share their origin with the agent-side service_health.go (D12 same rules on both ends), plus the D6 whitelist
// gate: a heal target not in the whitelist gets a direct 400, with the message pointing to heal=false for alert-only.

const (
	// ServiceHealthConfigPrefix Setting key prefix for probe config (+agentID)
	ServiceHealthConfigPrefix = "service_health.config."
	// ServiceHealthStatePrefix Setting key prefix for runtime state cache (+agentID, gray state when offline)
	ServiceHealthStatePrefix = "service_health.state."
	// healthConfigBodyLimit cap on the PUT request body (same order of magnitude as the config size cap plus headroom)
	healthConfigBodyLimit = 16 << 10
	// healthMaxConfigBytes cap on the serialized config size (Setting.Value is 4096 bytes,
	// leave headroom; 32 probes with full fields run about 10KB, exceeding the cap is a config anomaly)
	healthMaxConfigBytes = 3500
)

// healthProbeCfg single probe definition (mirrors the JSON shape of agent-side rpc.HealthProbe;
// the server does not import the agent package — both ends share only the protocol, same discipline as smartScanDevice)
type healthProbeCfg struct {
	ID                  string `json:"id"`
	Type                string `json:"type"`
	Target              string `json:"target"`
	ExpectStatus        int    `json:"expectStatus"`
	IntervalSec         int    `json:"intervalSec"`
	TimeoutSec          int    `json:"timeoutSec"`
	FailThreshold       int    `json:"failThreshold"`
	Heal                bool   `json:"heal"`
	Unit                string `json:"unit"`
	BackoffWindowSec    int    `json:"backoffWindowSec"`
	MaxRestartsInWindow int    `json:"maxRestartsInWindow"`
}

// healthConfigRecord probe config storage record (including audit metadata)
type healthConfigRecord struct {
	Probes    []healthProbeCfg `json:"probes"`
	Whitelist []string         `json:"whitelist"`
	UpdatedAt int64            `json:"updatedAt"`
	UpdatedBy string           `json:"updatedBy"`
}

// healthHealRecView latest self-heal decision (mirrors agent-side healthHealRec)
type healthHealRecView struct {
	Time       int64  `json:"time"`
	Unit       string `json:"unit"`
	Result     string `json:"result"`
	Detail     string `json:"detail"`
	DurationMs int64  `json:"durationMs"`
}

// healthWindowView fault window (mirrors agent-side core/healthprobe.Window,
// P6 three semantics): zero EndedAt means still in fault; [StartedAt, EndedAt] is
// the look-back answer to "what time span was the service unavailable"; Semantics records the decision semantics.
type healthWindowView struct {
	Target    string    `json:"target"`
	Semantics string    `json:"semantics"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt"`
	LastError string    `json:"lastError"`
}

// healthStateEntry per-probe runtime state (mirrors agent-side healthProbeState, P6:
// decision semantics and fault window travel up with the state — openWindow non-nil ⟺ Faulty in the decided period)
type healthStateEntry struct {
	Status           string             `json:"status"`
	Semantics        string             `json:"semantics"`
	LastCheck        int64              `json:"lastCheck"`
	ConsecutiveFails int                `json:"consecutiveFails"`
	LastError        string             `json:"lastError"`
	LastHeal         *healthHealRecView `json:"lastHeal"`
	OpenWindow       *healthWindowView  `json:"openWindow"`
	RecentWindows    []healthWindowView `json:"recentWindows"`
}

// healthStateCache runtime state cache (gray state when offline + GET fallback)
type healthStateCache struct {
	States    map[string]healthStateEntry `json:"states"`
	UpdatedAt int64                       `json:"updatedAt"`
}

// healthProbeIDRe probe id whitelist (same rules as agent-side healthProbeIDRe)
var healthProbeIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// validateHealthProbes server-side config validation (D12 + D6): fill in defaults + shape/
// range whitelist + the heal target must be inside the whitelist. Same rules as the agent-side
// validateHealthConfig — the rules are simple (a dozen-odd range checks), maintained separately on both ends without extracting a shared package.
func validateHealthProbes(probes []healthProbeCfg, whitelist map[string]bool) error {
	if len(probes) == 0 {
		return fmt.Errorf("probes must not be empty")
	}
	if len(probes) > 32 {
		return fmt.Errorf("too many probes (%d > 32)", len(probes))
	}
	seen := map[string]bool{}
	for i := range probes {
		p := &probes[i]
		if !healthProbeIDRe.MatchString(p.ID) {
			return fmt.Errorf("probe[%d]: invalid id %q (expect lowercase alnum/hyphen, <=64)", i, p.ID)
		}
		if seen[p.ID] {
			return fmt.Errorf("probe[%d]: duplicate id %q", i, p.ID)
		}
		seen[p.ID] = true
		switch p.Type {
		case "http":
			// detailed shape validation lives in the agent-side executor (url.Parse identical on both ends); here only
			// obvious scheme misspellings are blocked
			if !strings.HasPrefix(p.Target, "http://") && !strings.HasPrefix(p.Target, "https://") {
				return fmt.Errorf("probe %q: http target must start with http:// or https://", p.ID)
			}
			if p.ExpectStatus == 0 {
				p.ExpectStatus = 200
			}
			if p.ExpectStatus < 100 || p.ExpectStatus > 599 {
				return fmt.Errorf("probe %q: expectStatus %d out of range [100,599]", p.ID, p.ExpectStatus)
			}
		case "tcp":
			// the host:port shape is validated in detail by the agent-side executor; the server only blocks empty targets
			if p.Target == "" {
				return fmt.Errorf("probe %q: tcp target is required (host:port)", p.ID)
			}
		case "systemd":
			if !serviceUnitNamePattern.MatchString(p.Target) {
				return fmt.Errorf("probe %q: systemd target %q must be a *.service unit", p.ID, p.Target)
			}
		default:
			return fmt.Errorf("probe %q: unsupported type %q (allowed: http tcp systemd)", p.ID, p.Type)
		}
		if p.IntervalSec == 0 {
			p.IntervalSec = 30
		}
		if p.IntervalSec < 5 || p.IntervalSec > 3600 {
			return fmt.Errorf("probe %q: intervalSec %d out of range [5,3600]", p.ID, p.IntervalSec)
		}
		if p.TimeoutSec == 0 {
			p.TimeoutSec = 5
		}
		if p.TimeoutSec < 1 || p.TimeoutSec > 30 {
			return fmt.Errorf("probe %q: timeoutSec %d out of range [1,30]", p.ID, p.TimeoutSec)
		}
		if p.FailThreshold == 0 {
			p.FailThreshold = 3
		}
		if p.FailThreshold > 60 {
			return fmt.Errorf("probe %q: failThreshold %d out of range [1,60]", p.ID, p.FailThreshold)
		}
		if p.Unit == "" && p.Type == "systemd" {
			p.Unit = p.Target
		}
		if !p.Heal {
			p.BackoffWindowSec, p.MaxRestartsInWindow = 0, 0
			continue
		}
		if p.Unit == "" {
			return fmt.Errorf("probe %q: heal unit is required for %s probes", p.ID, p.Type)
		}
		if !serviceUnitNamePattern.MatchString(p.Unit) {
			return fmt.Errorf("probe %q: heal unit %q must be a *.service unit", p.ID, p.Unit)
		}
		// D6 whitelist gate: self-heal targets must be named explicitly; if you only want alerts, turn heal off
		if !whitelist[p.Unit] {
			return fmt.Errorf("probe %q: heal unit %q is not in the self-heal whitelist; add it to whitelist, or set heal=false for alert-only", p.ID, p.Unit)
		}
		if p.BackoffWindowSec == 0 {
			p.BackoffWindowSec = 600
		}
		if p.BackoffWindowSec < 60 || p.BackoffWindowSec > 86400 {
			return fmt.Errorf("probe %q: backoffWindowSec %d out of range [60,86400]", p.ID, p.BackoffWindowSec)
		}
		if p.MaxRestartsInWindow == 0 {
			p.MaxRestartsInWindow = 3
		}
		if p.MaxRestartsInWindow > 10 {
			return fmt.Errorf("probe %q: maxRestartsInWindow %d out of range [1,10]", p.ID, p.MaxRestartsInWindow)
		}
	}
	for u := range whitelist {
		if !serviceUnitNamePattern.MatchString(u) {
			return fmt.Errorf("whitelist entry %q must be a *.service unit", u)
		}
	}
	return nil
}

// loadHealthConfig reads the config record; unconfigured/read failure returns nil (no config is the normal state,
// same convention as the acme_scan-style GetSetting read paths); only corrupted JSON is thrown up as an error
func (s *Server) loadHealthConfig(agentID string) (*healthConfigRecord, error) {
	raw, err := s.db.GetSetting(ServiceHealthConfigPrefix + agentID)
	if err != nil || raw == "" {
		return nil, nil
	}
	var rec healthConfigRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// handleAgentHealthAPI dispatches /api/agents/{id}/health{,/probes/{id}/check}
// rest is the part after "/agents/" (shaped like "a1/health" or "a1/health/probes/p/check")
func (s *Server) handleAgentHealthAPI(w http.ResponseWriter, r *http.Request, rest string) {
	const suffix = "/health"
	idx := strings.Index(rest, suffix)
	if idx <= 0 {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	agentID := rest[:idx]
	sub := strings.TrimPrefix(rest[idx+len(suffix):], "/")

	switch {
	case sub == "" && r.Method == http.MethodGet:
		s.handleHealthOverview(w, r, agentID)
	case sub == "" && r.Method == http.MethodPut:
		s.handleHealthConfigSave(w, r, agentID)
	case strings.HasPrefix(sub, "probes/") && strings.HasSuffix(sub, "/check") && r.Method == http.MethodPost:
		probeID := strings.TrimSuffix(strings.TrimPrefix(sub, "probes/"), "/check")
		if probeID == "" || strings.Contains(probeID, "/") {
			s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
			return
		}
		s.handleHealthProbeCheck(w, r, agentID, probeID)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// handleHealthOverview GET: config + runtime state. Live pull when online (drain=false,
// events left for the aggregation loop) also refreshes the cache; failure/offline falls back to the cached gray state (D8).
func (s *Server) handleHealthOverview(w http.ResponseWriter, r *http.Request, agentID string) {
	config, err := s.loadHealthConfig(agentID)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to load health config: "+err.Error())
		return
	}
	online := false
	var states map[string]healthStateEntry
	if agent, ok := s.registry.Get(agentID); ok && agent.IsOnline(s.registry.timeouts.Heartbeat) {
		online = true
		if st, err := s.fetchHealthStates(agentID, false); err == nil {
			states = st
			s.cacheHealthState(agentID, st)
		}
	}
	if states == nil {
		if cached := s.loadHealthStateCache(agentID); cached != nil {
			states = cached.States
		}
	}
	if states == nil {
		states = map[string]healthStateEntry{}
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"config": config,
		"states": states,
		"online": online,
	})
}

// fetchHealthStates calls agent service.health.status; drain=true is only for the aggregation
// loop (events cleared once taken); the dashboard read path is always drain=false to keep browsing from swallowing events
func (s *Server) fetchHealthStates(agentID string, drain bool) (map[string]healthStateEntry, error) {
	resp, err := s.CallAgent(agentID, "service.health.status", map[string]interface{}{"drain": drain})
	if err != nil {
		return nil, err
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		return nil, err
	}
	if rpcResp.Status == "error" {
		return nil, fmt.Errorf("%s", rpcResp.Error)
	}
	raw, err := healthJSONMarshal(rpcResp.Data)
	if err != nil {
		return nil, err
	}
	var payload struct {
		States map[string]healthStateEntry `json:"states"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload.States, nil
}

// handleHealthConfigSave PUT: validate (D12/D6) → persist to Setting KV → push when online →
// audit service_health_config. Offline the save still succeeds (pushed=false, re-pushed when registration brings it online).
func (s *Server) handleHealthConfigSave(w http.ResponseWriter, r *http.Request, agentID string) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, healthConfigBodyLimit))
	if err != nil {
		s.handleError(w, r, http.StatusRequestEntityTooLarge, "config body too large")
		return
	}
	var payload struct {
		Probes    []healthProbeCfg `json:"probes"`
		Whitelist []string         `json:"whitelist"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid JSON body")
		return
	}
	wl := map[string]bool{}
	for _, u := range payload.Whitelist {
		wl[u] = true
	}
	if err := validateHealthProbes(payload.Probes, wl); err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	rec := healthConfigRecord{Probes: payload.Probes, Whitelist: payload.Whitelist}
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		rec.UpdatedBy = userInfo.Username
	}
	rec.UpdatedAt = timeNowUnix()
	// metadata lands in the struct before serialization: the size cap counts the final bytes stored
	raw, err := healthJSONMarshal(rec)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "marshal config: "+err.Error())
		return
	}
	if len(raw) > healthMaxConfigBytes {
		s.handleError(w, r, http.StatusBadRequest,
			fmt.Sprintf("config too large (%d bytes > %d)", len(raw), healthMaxConfigBytes))
		return
	}
	if err := s.db.SetSetting(ServiceHealthConfigPrefix+agentID, string(raw)); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to save config: "+err.Error())
		return
	}

	pushed := s.pushServiceHealthConfig(agentID)

	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	healCount := 0
	for i := range rec.Probes {
		if rec.Probes[i].Heal {
			healCount++
		}
	}
	s.audit.LogResource(username, audit.ActionServiceHealthConfig, audit.ResourceService, agentID,
		map[string]interface{}{"probes": len(rec.Probes), "healProbes": healCount,
			"whitelist": len(rec.Whitelist), "pushed": pushed},
		s.getClientIP(r), r.UserAgent())
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"applied": len(rec.Probes), "pushed": pushed,
	})
}

// handleHealthProbeCheck POST: run a probe immediately (a diagnostic action, read semantics, not audited, D9)
func (s *Server) handleHealthProbeCheck(w http.ResponseWriter, r *http.Request, agentID, probeID string) {
	resp, err := s.CallAgent(agentID, "service.health.now", map[string]interface{}{"id": probeID})
	if err != nil {
		s.handleError(w, r, http.StatusServiceUnavailable, "agent offline: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "agent returned invalid response")
		return
	}
	if rpcResp.Status == "error" {
		msg := rpcResp.Error
		if msg == "" {
			msg = "agent rejected the operation"
		}
		s.handleError(w, r, http.StatusBadGateway, msg)
		return
	}
	s.writeJSON(w, http.StatusOK, rpcResp.Data)
}

// loadHealthStateCache reads the offline gray-state cache; returns nil when there is no cache
func (s *Server) loadHealthStateCache(agentID string) *healthStateCache {
	raw, err := s.db.GetSetting(ServiceHealthStatePrefix + agentID)
	if err != nil || raw == "" {
		return nil
	}
	var cached healthStateCache
	if err := json.Unmarshal([]byte(raw), &cached); err != nil {
		return nil
	}
	return &cached
}

// cacheHealthState writes the runtime state cache (failures only log; the gray state is best-effort)
func (s *Server) cacheHealthState(agentID string, states map[string]healthStateEntry) {
	raw, err := healthJSONMarshal(healthStateCache{States: states, UpdatedAt: timeNowUnix()})
	if err != nil {
		return
	}
	_ = s.db.SetSetting(ServiceHealthStatePrefix+agentID, string(raw))
}

// pushServiceHealthConfig pushes the stored config to the agent (shared by the on-registration
// re-push and the post-save push); agent offline/push failure returns false (config already persisted, does not block the save).
// params carries typed values directly: CallAgent uniformly JSON-serializes on the wire, equivalent to a manual
// map conversion and it avoids the unreachable second marshal/unmarshal error branch
func (s *Server) pushServiceHealthConfig(agentID string) bool {
	rec, err := s.loadHealthConfig(agentID)
	if err != nil || rec == nil {
		return false
	}
	params := map[string]interface{}{"probes": rec.Probes, "whitelist": rec.Whitelist}
	if _, err := s.CallAgent(agentID, "service.health.config", params); err != nil {
		return false
	}
	return true
}

// timeNowUnix current unix seconds (a var only so tests can inject it)
var timeNowUnix = func() int64 { return time.Now().Unix() }

// healthJSONMarshal json.Marshal injection point (behavior-neutral, following the stdinPipeFn precedent):
// the objects at the four call sites (config persistence, state cache, re-encoding of fetch/drain Data) are all
// decoded pure JSON data; the real error path is unreachable — it exists only so tests can cover the defensive branch
var healthJSONMarshal = json.Marshal

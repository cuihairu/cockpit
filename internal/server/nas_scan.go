package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/cuihairu/cockpit/internal/alert"
	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Scheduled NAS storage inspection (design in docs/guide/nas-design.md D5), same shape as smart_scan.go:
// wake every minute and compare the interval (Setting key dynamically changeable, 0 = off) → all online agents with
// the nas capability → nas.status → pool anomalies and over-threshold capacity become alerts (true dedup).
// Not persisted: the NAS host itself is the single source of truth; the inspection only produces alerts.

const (
	NASIntervalSettingKey  = "nas.scan_interval_seconds"
	NASUsageWarnSettingKey = "nas.usage_warn_percent"
	nasMinIntervalSeconds  = 300
	nasMaxIntervalSeconds  = 86400
	nasDefaultInterval     = 1800
	nasMinUsageWarnPercent = 50
	nasMaxUsageWarnPercent = 99
	nasDefaultUsageWarn    = 80
)

var (
	nasScanTick      = time.Minute      // cadence for waking up to compare the interval
	nasScanStartWait = 90 * time.Second // wait for agents to come online after startup before the first scan
)

var (
	errNASIntervalRange = fmt.Errorf("scan_interval_seconds out of range [%d, %d]",
		nasMinIntervalSeconds, nasMaxIntervalSeconds)
	errNASUsageRange = fmt.Errorf("usage_warn_percent out of range [%d, %d]",
		nasMinUsageWarnPercent, nasMaxUsageWarnPercent)
)

// GetNASScanInterval reads the scan interval; unconfigured/invalid values fall back to the default (0 is valid = off)
func (s *Server) GetNASScanInterval() int {
	v, err := s.db.GetSetting(NASIntervalSettingKey)
	if err != nil || v == "" {
		return nasDefaultInterval
	}
	n, convErr := strconv.Atoi(v)
	if convErr != nil || (n != 0 && (n < nasMinIntervalSeconds || n > nasMaxIntervalSeconds)) {
		return nasDefaultInterval
	}
	return n
}

// SetNASScanInterval validates and writes the scan interval (0 = off, valid)
func (s *Server) SetNASScanInterval(seconds int) error {
	if seconds != 0 && (seconds < nasMinIntervalSeconds || seconds > nasMaxIntervalSeconds) {
		return errNASIntervalRange
	}
	return s.db.SetSetting(NASIntervalSettingKey, strconv.Itoa(seconds))
}

// GetNASUsageWarnPercent reads the capacity alert threshold; unconfigured/invalid values fall back to the default
func (s *Server) GetNASUsageWarnPercent() int {
	v, err := s.db.GetSetting(NASUsageWarnSettingKey)
	if err != nil || v == "" {
		return nasDefaultUsageWarn
	}
	n, convErr := strconv.Atoi(v)
	if convErr != nil || n < nasMinUsageWarnPercent || n > nasMaxUsageWarnPercent {
		return nasDefaultUsageWarn
	}
	return n
}

// SetNASUsageWarnPercent validates and writes the capacity alert threshold
func (s *Server) SetNASUsageWarnPercent(p int) error {
	if p < nasMinUsageWarnPercent || p > nasMaxUsageWarnPercent {
		return errNASUsageRange
	}
	return s.db.SetSetting(NASUsageWarnSettingKey, strconv.Itoa(p))
}

// nasScanLoop scheduled inspection loop (wakes every minute to compare the interval; the interval can be changed dynamically)
func (s *Server) nasScanLoop() {
	// startup wait moved into locals + ctx-interruptible select (same as driftScanLoop): shutdown leaves
	// no zombie goroutine stuck in the startup grace period, and the leak loop no longer reads package-level cadence vars across test boundaries
	startWait, tick := nasScanStartWait, nasScanTick
	select {
	case <-time.After(startWait):
	case <-s.ctx.Done():
		return
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	var lastScan time.Time
	for {
		select {
		case <-ticker.C:
			interval := s.GetNASScanInterval()
			if interval <= 0 {
				continue // inspection disabled
			}
			if !lastScan.IsZero() && time.Since(lastScan) < time.Duration(interval)*time.Second {
				continue
			}
			lastScan = time.Now()
			s.scanNASOnce()
		case <-s.ctx.Done():
			return
		}
	}
}

// nasScanSnapshot snapshot consumed by the inspection (subset of what nas.status returns)
type nasScanSnapshot struct {
	Pools []nasScanPool  `json:"pools"`
	Usage []nasScanMount `json:"mounts"`
}

type nasScanPool struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	State  string `json:"state"`
	Detail string `json:"detail"`
	Host   string `json:"host"` // source device: non-empty for network NAS (M2); alert title shows the device name
}

type nasScanMount struct {
	Device    string  `json:"device"`
	MountPath string  `json:"mountPath"`
	TotalGB   float64 `json:"totalGB"`
	UsedGB    float64 `json:"usedGB"`
	Host      string  `json:"host"`
}

// scanNASOnce scans one round: online agents with the nas capability (including agents that received vault
// NAS target bootstrap at registration, vault-design.md V6 pure-vault deployment)
func (s *Server) scanNASOnce() {
	agents := s.nasScanAgents()
	if len(agents) == 0 {
		return
	}
	var notifCfg *config.NotificationConfig
	if s.cfg != nil {
		notifCfg = s.cfg.Notification
	}
	generator := alert.NewGenerator(s.db, s.notifier, notifCfg)
	warnPct := s.GetNASUsageWarnPercent()

	scanned, flagged := 0, 0
	for _, agent := range agents {
		if !agent.IsOnline(s.registry.timeouts.Heartbeat) {
			continue
		}
		snap, err := s.fetchNASSnapshot(agent.ID)
		if err != nil {
			log.Printf("NAS scan skip agent %s: %v", agent.ID, err)
			continue
		}
		scanned++
		hostname := agent.Hostname
		if hostname == "" {
			hostname = agent.ID
		}
		hasFlag := false
		for _, pool := range snap.Pools {
			// Network NAS (M2) alerts identify the source by device name (title contains the device name, so dedup is naturally isolated)
			poolHost := hostname
			if pool.Host != "" {
				poolHost = pool.Host
			}
			switch pool.State {
			case "failed":
				generator.CheckNasPool(agent.ID, poolHost, pool.Name, pool.State, pool.Detail)
				hasFlag = true
			case "degraded", "resync":
				// unknown does not alert (missing observation ≠ failure); degraded/resync are real anomalies
				generator.CheckNasPool(agent.ID, poolHost, pool.Name, pool.State, pool.Detail)
				hasFlag = true
			}
		}
		for _, m := range snap.Usage {
			if m.TotalGB <= 0 {
				continue
			}
			usedPct := int(m.UsedGB / m.TotalGB * 100)
			if usedPct >= warnPct {
				mountHost := hostname
				if m.Host != "" {
					mountHost = m.Host
				}
				generator.CheckNasUsage(agent.ID, mountHost, m.MountPath, usedPct)
				hasFlag = true
			}
		}
		if hasFlag {
			flagged++
		}
	}
	if scanned > 0 {
		log.Printf("NAS scan completed: %d agents scanned, %d flagged", scanned, flagged)
	}
}

// fetchNASSnapshot calls the agent's nas.status and decodes the fields the inspection consumes
func (s *Server) fetchNASSnapshot(agentID string) (*nasScanSnapshot, error) {
	resp, err := s.CallAgent(agentID, "nas.status", nil)
	if err != nil {
		return nil, err
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		return nil, err
	}
	if rpcResp.Status == "error" {
		return nil, errors.New(rpcResp.Error)
	}
	// DecodePayload already Marshaled the whole payload once, so re-Marshaling always succeeds
	raw, _ := json.Marshal(rpcResp.Data)
	var payload struct {
		Available bool           `json:"available"`
		Pools     []nasScanPool  `json:"pools"`
		Mounts    []nasScanMount `json:"mounts"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if !payload.Available {
		return nil, errors.New("nas observation unavailable")
	}
	return &nasScanSnapshot{Pools: payload.Pools, Usage: payload.Mounts}, nil
}

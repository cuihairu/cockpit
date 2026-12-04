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

// Drift scheduled scan (see docs/guide/drift-design.md M2/D13-D17):
// the server side periodically runs drift.check against online agents that carry the drift capability,
// and produces a summary alert on drifted/missing findings (real deduplication + non-blocking notification). Results are not persisted.

// DriftIntervalSettingKey scan interval Setting key; 0 = disabled, default 30 minutes
const DriftIntervalSettingKey = "drift.scan_interval_seconds"

const (
	driftMinIntervalSeconds = 0
	driftMaxIntervalSeconds = 86400
	driftDefaultInterval    = 1800
)

// Scan loop cadence. Package-level variables only for test injection; the default values are the production values.
var (
	driftScanTick      = time.Minute      // the wake-up cadence for comparing against the interval
	driftScanStartWait = 90 * time.Second // after startup, wait for agents to come online before the first scan
)

var errDriftIntervalRange = fmt.Errorf("scan_interval_seconds out of range [%d, %d]",
	driftMinIntervalSeconds, driftMaxIntervalSeconds)

// GetDriftScanInterval reads the scan interval; unset/invalid uses the default (0 is valid = disabled)
func (s *Server) GetDriftScanInterval() int {
	v, err := s.db.GetSetting(DriftIntervalSettingKey)
	if err != nil || v == "" {
		return driftDefaultInterval
	}
	n, convErr := strconv.Atoi(v)
	if convErr != nil || n < driftMinIntervalSeconds || n > driftMaxIntervalSeconds {
		return driftDefaultInterval
	}
	return n
}

// SetDriftScanInterval validates and writes the scan interval
func (s *Server) SetDriftScanInterval(seconds int) error {
	if seconds < driftMinIntervalSeconds || seconds > driftMaxIntervalSeconds {
		return errDriftIntervalRange
	}
	return s.db.SetSetting(DriftIntervalSettingKey, strconv.Itoa(seconds))
}

// driftScanItem a single drift.check result item (the minimal fields the scan consumes)
type driftScanItem struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// driftScanLoop the scheduled scan loop (wakes every minute to compare against the interval; the interval is dynamically changeable)
func (s *Server) driftScanLoop() {
	// The cadence is captured into locals first: this goroutine no longer reads the package-level variables — during the long startup
	// wait (default 90s), by the time it wakes another test may already be inside its restore window for the injected variables, and a raw read is a data race
	// (proven by CI -race: a leaked scan loop woke up, read driftScanTick, and collided with another test's
	// t.Cleanup restore write); alertCheckLoop follows the same discipline. The initial wait is also a ctx-interruptible
	// select, so server shutdown no longer leaves a 90s zombie goroutine
	startWait, tick := driftScanStartWait, driftScanTick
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
			interval := s.GetDriftScanInterval()
			if interval <= 0 {
				continue // scanning disabled
			}
			if !lastScan.IsZero() && time.Since(lastScan) < time.Duration(interval)*time.Second {
				continue
			}
			lastScan = time.Now()
			s.scanDriftOnce()
		case <-s.ctx.Done():
			return
		}
	}
}

// scanDriftOnce scans one round: all online agents carrying the drift capability
func (s *Server) scanDriftOnce() {
	agents := s.registry.ListByCapability("drift")
	if len(agents) == 0 {
		return
	}
	var notifCfg *config.NotificationConfig
	if s.cfg != nil {
		notifCfg = s.cfg.Notification
	}
	generator := alert.NewGenerator(s.db, s.notifier, notifCfg)
	scanned, driftedAgents := 0, 0
	for _, agent := range agents {
		items, err := s.fetchDriftItems(agent.ID)
		if err != nil {
			log.Printf("Drift scan skip agent %s: %v", agent.ID, err)
			continue
		}
		scanned++
		var drifted []string
		for _, it := range items {
			switch it.Status {
			case "drifted", "missing":
				drifted = append(drifted, it.Kind+"/"+it.Name+"（"+it.Status+"）")
			case "error":
				// A read failure may be a permission problem; only log, no alert (D15)
				log.Printf("Drift scan agent %s: item %s/%s unreadable", agent.ID, it.Kind, it.Name)
			}
		}
		if len(drifted) == 0 {
			continue
		}
		driftedAgents++
		hostname := agent.Hostname
		if hostname == "" {
			hostname = agent.ID
		}
		generator.CheckDriftScan(agent.ID, hostname, drifted)
	}
	if scanned > 0 {
		log.Printf("Drift scan completed: %d agents scanned, %d with drift", scanned, driftedAgents)
	}
}

// fetchDriftItems calls the agent's drift.check and decodes the items (error responses are normalized to error)
func (s *Server) fetchDriftItems(agentID string) ([]driftScanItem, error) {
	resp, err := s.CallAgent(agentID, "drift.check", nil)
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
	// DecodePayload has already Marshaled the same payload as a whole, so re-marshaling always succeeds
	raw, _ := json.Marshal(rpcResp.Data)
	var payload struct {
		Items []driftScanItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload.Items, nil
}

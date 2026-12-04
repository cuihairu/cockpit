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

// SMART disk health scheduled scan (design in docs/guide/disk-health-design.md D8/D9),
// same shape as drift_scan.go: wake every minute and compare the interval (dynamically changeable via the Setting key,
// 0 = disabled) -> all online agents carrying hardware-monitor with metadata.smart
// -> smart.status -> unhealthy disks go into alerts (true dedup).

const SmartIntervalSettingKey = "smart.scan_interval_seconds"

const (
	smartMinIntervalSeconds = 300
	smartMaxIntervalSeconds = 86400
	smartDefaultInterval    = 3600
)

var (
	smartScanTick      = time.Minute      // cadence for waking up to compare the interval
	smartScanStartWait = 90 * time.Second // wait for agents to come online after startup before the first scan
)

var errSmartIntervalRange = fmt.Errorf("scan_interval_seconds out of range [%d, %d]",
	smartMinIntervalSeconds, smartMaxIntervalSeconds)

// GetSmartScanInterval reads the scan interval; unconfigured/invalid values use the default (0 is legal = disabled)
func (s *Server) GetSmartScanInterval() int {
	v, err := s.db.GetSetting(SmartIntervalSettingKey)
	if err != nil || v == "" {
		return smartDefaultInterval
	}
	n, convErr := strconv.Atoi(v)
	if convErr != nil || (n != 0 && (n < smartMinIntervalSeconds || n > smartMaxIntervalSeconds)) {
		return smartDefaultInterval
	}
	return n
}

// SetSmartScanInterval validates and writes the scan interval (0 = disabled, legal)
func (s *Server) SetSmartScanInterval(seconds int) error {
	if seconds != 0 && (seconds < smartMinIntervalSeconds || seconds > smartMaxIntervalSeconds) {
		return errSmartIntervalRange
	}
	return s.db.SetSetting(SmartIntervalSettingKey, strconv.Itoa(seconds))
}

// smartScanDevice disk readings consumed by the scan (subset of smart.status devices[])
type smartScanDevice struct {
	Name               string  `json:"name"`
	Health             string  `json:"health"`
	ReallocatedSectors *uint64 `json:"reallocatedSectors,omitempty"`
	PendingSectors     *uint64 `json:"pendingSectors,omitempty"`
	MediaErrors        *uint64 `json:"mediaErrors,omitempty"`
}

// agentHasSmart whether this agent's hardware-monitor capability carries the smart flag (D1)
func agentHasSmart(a *Agent) bool {
	for _, c := range a.GetCapabilities() {
		if c.Type == "hardware-monitor" {
			v, ok := c.Metadata["smart"].(bool)
			return ok && v
		}
	}
	return false
}

// smartScanLoop scheduled scan loop (wakes every minute to compare the interval; the interval can be changed dynamically)
func (s *Server) smartScanLoop() {
	// Startup wait copied into locals + ctx-interruptible select (same as driftScanLoop): shutdown leaves no
	// zombie goroutine from the startup grace period, and the leaked loop no longer reads the package-level cadence variables across test boundaries
	startWait, tick := smartScanStartWait, smartScanTick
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
			interval := s.GetSmartScanInterval()
			if interval <= 0 {
				continue // scanning disabled
			}
			if !lastScan.IsZero() && time.Since(lastScan) < time.Duration(interval)*time.Second {
				continue
			}
			lastScan = time.Now()
			s.scanSmartOnce()
		case <-s.ctx.Done():
			return
		}
	}
}

// scanSmartOnce runs one scan round: online agents carrying hardware-monitor ∩ metadata.smart
func (s *Server) scanSmartOnce() {
	agents := s.registry.ListByCapability("hardware-monitor")
	if len(agents) == 0 {
		return
	}
	var notifCfg *config.NotificationConfig
	if s.cfg != nil {
		notifCfg = s.cfg.Notification
	}
	generator := alert.NewGenerator(s.db, s.notifier, notifCfg)
	scanned, flagged := 0, 0
	for _, agent := range agents {
		if !agent.IsOnline(s.registry.timeouts.Heartbeat) || !agentHasSmart(agent) {
			continue
		}
		devices, err := s.fetchSmartDevices(agent.ID)
		if err != nil {
			log.Printf("Smart scan skip agent %s: %v", agent.ID, err)
			continue
		}
		scanned++
		var issues []string
		hasFailed := false
		for _, d := range devices {
			switch d.Health {
			case "failed":
				hasFailed = true
				issues = append(issues, d.Name+"：SMART 判定 FAILED，建议立即备份并更换")
			case "passed":
				if d.ReallocatedSectors != nil && *d.ReallocatedSectors > 0 {
					issues = append(issues, fmt.Sprintf("%s：重映射扇区 %d", d.Name, *d.ReallocatedSectors))
				}
				if d.PendingSectors != nil && *d.PendingSectors > 0 {
					issues = append(issues, fmt.Sprintf("%s：待定扇区 %d", d.Name, *d.PendingSectors))
				}
				if d.MediaErrors != nil && *d.MediaErrors > 0 {
					issues = append(issues, fmt.Sprintf("%s：介质错误 %d", d.Name, *d.MediaErrors))
				}
			default:
				// unknown (insufficient permission/disk does not support SMART) only logs, no alert (D5/D9)
				log.Printf("Smart scan agent %s: disk %s health unknown", agent.ID, d.Name)
			}
		}
		if len(issues) == 0 {
			continue
		}
		flagged++
		hostname := agent.Hostname
		if hostname == "" {
			hostname = agent.ID
		}
		generator.CheckDiskHealth(agent.ID, hostname, hasFailed, issues)
	}
	if scanned > 0 {
		log.Printf("Smart scan completed: %d agents scanned, %d flagged", scanned, flagged)
	}
}

// fetchSmartDevices calls the agent's smart.status and decodes devices
func (s *Server) fetchSmartDevices(agentID string) ([]smartScanDevice, error) {
	resp, err := s.CallAgent(agentID, "hardware-monitor.status", nil)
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
	// DecodePayload already marshaled this same payload as a whole, so re-marshaling always succeeds
	raw, _ := json.Marshal(rpcResp.Data)
	var payload struct {
		Available bool              `json:"available"`
		Devices   []smartScanDevice `json:"devices"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if !payload.Available {
		return nil, errors.New("smartctl unavailable")
	}
	return payload.Devices, nil
}

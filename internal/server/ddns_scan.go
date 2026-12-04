package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/alert"
	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/dns"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// DDNS scheduled scan (design see docs/guide/ddns-design.md D6/D7/D8):
// The pattern is isomorphic to drift/smart (wake every minute and compare against the interval; the Setting is dynamically changeable,
// 0 = disabled). Each round goes through every enabled config: the bound agent probes the public IP ->
// compare with the Cloudflare record, create if missing, update if changed -> write the state back; failures alert
// (with real deduplication). Successful updates do not alert (silent self-healing).

const DDNSIntervalSettingKey = "ddns.scan_interval_seconds"

const (
	ddnsMinIntervalSeconds = 60
	ddnsMaxIntervalSeconds = 86400
	ddnsDefaultInterval    = 300
)

var (
	ddnsScanTick      = time.Minute      // the wake-up cadence for comparing against the interval
	ddnsScanStartWait = 30 * time.Second // after startup, wait for agents to come online before the first scan
)

var errDDNSIntervalRange = fmt.Errorf("scan_interval_seconds out of range [%d, %d]",
	ddnsMinIntervalSeconds, ddnsMaxIntervalSeconds)

// GetDDNSScanInterval reads the scan interval; unset/invalid uses the default (0 is valid = disabled)
func (s *Server) GetDDNSScanInterval() int {
	v, err := s.db.GetSetting(DDNSIntervalSettingKey)
	if err != nil || v == "" {
		return ddnsDefaultInterval
	}
	n, convErr := strconv.Atoi(v)
	if convErr != nil || (n != 0 && (n < ddnsMinIntervalSeconds || n > ddnsMaxIntervalSeconds)) {
		return ddnsDefaultInterval
	}
	return n
}

// SetDDNSScanInterval validates and writes the scan interval (0 = disabled, valid)
func (s *Server) SetDDNSScanInterval(seconds int) error {
	if seconds != 0 && (seconds < ddnsMinIntervalSeconds || seconds > ddnsMaxIntervalSeconds) {
		return errDDNSIntervalRange
	}
	return s.db.SetSetting(DDNSIntervalSettingKey, strconv.Itoa(seconds))
}

// ddnsScanLoop the scheduled scan loop (wakes every minute to compare against the interval; the interval is dynamically changeable)
func (s *Server) ddnsScanLoop() {
	// Startup wait captured into locals + ctx-interruptible select (same as driftScanLoop): shutdown does not
	// leave zombie goroutines in the startup grace period, and a leaked loop no longer reads package-level cadence variables across test boundaries
	startWait, tick := ddnsScanStartWait, ddnsScanTick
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
			interval := s.GetDDNSScanInterval()
			if interval <= 0 {
				continue // scanning disabled
			}
			if !lastScan.IsZero() && time.Since(lastScan) < time.Duration(interval)*time.Second {
				continue
			}
			lastScan = time.Now()
			s.scanDDNSOnce()
		case <-s.ctx.Done():
			return
		}
	}
}

// scanDDNSOnce scans one round: all enabled configs; record queries with the same zone+type
// share one paginated ListRecords pull (D7 quota protection)
func (s *Server) scanDDNSOnce() {
	cfgs, err := s.db.ListDDNSConfigs()
	if err != nil || len(cfgs) == 0 {
		return
	}
	var notifCfg *config.NotificationConfig
	if s.cfg != nil {
		notifCfg = s.cfg.Notification
	}
	generator := alert.NewGenerator(s.db, s.notifier, notifCfg)
	recordCache := map[string][]dns.Record{}
	checked, updated := 0, 0
	for _, cfg := range cfgs {
		if !cfg.Enabled {
			continue
		}
		_, changed := s.runDDNSCheck(cfg, s.dns, recordCache, generator)
		checked++
		if changed {
			updated++
		}
	}
	if checked > 0 {
		log.Printf("DDNS scan completed: %d configs checked, %d updated", checked, updated)
	}
}

// runDDNSCheck full flow for a single check: performs the comparison, writes the state back, and feeds failures into alerting.
// The provider and record cache are injected by the caller (the scan shares the cache; the REST check pulls on its own).
// Returns (the synced IP, whether a DNS write happened).
func (s *Server) runDDNSCheck(cfg *storage.DDNSConfig, provider dns.Provider,
	recordCache map[string][]dns.Record, generator *alert.Generator) (string, bool) {

	ip, changed, err := s.checkDDNSConfig(cfg, provider, recordCache)
	cfg.CheckedAt = time.Now().Unix()
	if err != nil {
		cfg.LastStatus = "failed"
		cfg.LastError = err.Error()
		_ = s.db.UpdateDDNSConfig(cfg)
		generator.CheckDDNS(cfg.RecordName, err.Error())
		return "", changed
	}
	cfg.LastIP = ip
	cfg.LastStatus = "ok"
	cfg.LastError = ""
	_ = s.db.UpdateDDNSConfig(cfg)
	return ip, changed
}

// checkDDNSConfig comparison core: agent reports the IP -> create the Cloudflare record if missing,
// update it if changed (D6). Returns (the current public IP, whether DNS was written, error).
func (s *Server) checkDDNSConfig(cfg *storage.DDNSConfig, provider dns.Provider,
	recordCache map[string][]dns.Record) (string, bool, error) {

	if provider == nil {
		return "", false, errors.New("DNS provider not configured")
	}
	if _, ok := s.registry.Get(cfg.AgentID); !ok {
		return "", false, errors.New("agent offline")
	}

	ip, err := s.fetchAgentIP(cfg.AgentID, cfg.Type)
	if err != nil {
		return "", false, err
	}
	if ip == "" {
		return "", false, fmt.Errorf("agent 未返回 %s 公网地址（主机可能没有该地址族）", cfg.Type)
	}

	rec, err := s.findDDNSRecord(provider, cfg, recordCache)
	if err != nil {
		return ip, false, fmt.Errorf("查询 DNS 记录失败: %w", err)
	}

	if rec == nil {
		// Record missing -> create (TTL auto, no proxy: DDNS needs real resolution)
		input := dns.RecordInput{Type: cfg.Type, Name: cfg.RecordName, Content: ip}
		if _, err := provider.CreateRecord(context.Background(), cfg.ZoneID, input); err != nil {
			return ip, false, fmt.Errorf("创建 DNS 记录失败: %w", err)
		}
		return ip, true, nil
	}
	if rec.Content == ip {
		return ip, false, nil // no change, a quiet round (D7: no API write)
	}
	// The update keeps the original record's TTL/Proxied (do not break user manual settings)
	input := dns.RecordInput{Type: cfg.Type, Name: cfg.RecordName, Content: ip, TTL: rec.TTL, Proxied: rec.Proxied}
	if _, err := provider.UpdateRecord(context.Background(), cfg.ZoneID, rec.ID, input); err != nil {
		return ip, false, fmt.Errorf("更新 DNS 记录失败: %w", err)
	}
	return ip, true, nil
}

// fetchAgentIP calls the agent's ddns.ip and extracts the IP of the address family matching cfg.Type
func (s *Server) fetchAgentIP(agentID, recordType string) (string, error) {
	resp, err := s.CallAgent(agentID, "ddns.ip", nil)
	if err != nil {
		return "", err
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		return "", err
	}
	if rpcResp.Status == "error" {
		return "", errors.New(rpcResp.Error)
	}
	// DecodePayload has already Marshaled the same payload as a whole, so re-marshaling values
	// decoded from valid JSON always succeeds
	raw, _ := json.Marshal(rpcResp.Data)
	var payload struct {
		IPv4 string `json:"ipv4"`
		IPv6 string `json:"ipv6"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", err
	}
	if recordType == "AAAA" {
		return payload.IPv6, nil
	}
	return payload.IPv4, nil
}

// findDDNSRecord finds the name/type matching record under a zone (paginated full pull; same
// zone+type shares the cache, D7). Returning nil means the record is missing.
func (s *Server) findDDNSRecord(provider dns.Provider, cfg *storage.DDNSConfig,
	recordCache map[string][]dns.Record) (*dns.Record, error) {

	key := cfg.ZoneID + "|" + cfg.Type
	records, ok := recordCache[key]
	if !ok {
		for page := 1; ; page++ {
			rp, err := provider.ListRecords(context.Background(), cfg.ZoneID, cfg.Type, page)
			if err != nil {
				return nil, err
			}
			records = append(records, rp.Records...)
			if page >= rp.TotalPage {
				break
			}
		}
		recordCache[key] = records
	}
	for i := range records {
		if strings.EqualFold(records[i].Name, cfg.RecordName) {
			return &records[i], nil
		}
	}
	return nil, nil
}

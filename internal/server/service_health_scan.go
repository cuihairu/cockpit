package server

import (
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/cuihairu/cockpit/internal/alert"
	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/notification"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Service health probe collection loop (service-health-design.md D8/D9): every 30s scan the online agents
// that carry probe configs with service.health.status (drain=true, events are cleared
// as soon as they are taken) -> states go into the cache (offline shows gray) -> events are routed: the three self-heal kinds land in audit
// (username=cockpit-agent -- the attribution convention for unattended actions), while down/recovered/
// backoff/blocked go into alerts and notifications. Config push does not happen here: it is triggered
// separately on save and on registration/online (D3); collection only reads config, never writes it.

var (
	serviceHealthScanTick      = 30 * time.Second // collection cadence (fixed, not configurable, D8)
	serviceHealthScanStartWait = 45 * time.Second // wait for agents to come online after startup before the first round
)

// serviceHealthEventView agent event (mirrors the agent-side healthEvent)
type serviceHealthEventView struct {
	Time    int64  `json:"time"`
	ProbeID string `json:"probeId"`
	Kind    string `json:"kind"`
	Unit    string `json:"unit"`
	Detail  string `json:"detail"`
}

// serviceHealthScanLoop collection loop (same shape as smart_scan: wake every tick and scan,
// cadence is fixed so no dynamic interval is needed)
func (s *Server) serviceHealthScanLoop() {
	// Startup wait copied into locals + ctx-interruptible select (same as driftScanLoop): shutdown leaves no
	// zombie goroutine from the startup grace period, and the leaked loop no longer reads the package-level cadence
	// variables across test boundaries, which formed a data race (proven by CI -race 2026-10-07)
	startWait, tick := serviceHealthScanStartWait, serviceHealthScanTick
	select {
	case <-time.After(startWait):
	case <-s.ctx.Done():
		return
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.scanServiceHealthOnce()
		case <-s.ctx.Done():
			return
		}
	}
}

// listServiceHealthAgents inventory of agents with probe configs (Setting key prefix scan)
func (s *Server) listServiceHealthAgents() []string {
	keys, err := s.db.ListSettingKeys(ServiceHealthConfigPrefix)
	if err != nil {
		log.Printf("Service health scan: list configs: %v", err)
		return nil
	}
	ids := make([]string, 0, len(keys))
	for _, k := range keys {
		ids = append(ids, k[len(ServiceHealthConfigPrefix):])
	}
	sort.Strings(ids)
	return ids
}

// scanServiceHealthOnce runs one scan round: online agents only (offline probes keep running and buffer events;
// the next round after reconnect collects them, D2/D8)
func (s *Server) scanServiceHealthOnce() {
	agentIDs := s.listServiceHealthAgents()
	if len(agentIDs) == 0 {
		return
	}
	var notifCfg *config.NotificationConfig
	if s.cfg != nil {
		notifCfg = s.cfg.Notification
	}
	generator := alert.NewGenerator(s.db, s.notifier, notifCfg)
	scanned := 0
	for _, agentID := range agentIDs {
		agent, ok := s.registry.Get(agentID)
		if !ok || !agent.IsOnline(s.registry.timeouts.Heartbeat) {
			continue
		}
		states, events, err := s.drainServiceHealth(agentID)
		if err != nil {
			log.Printf("Service health scan skip agent %s: %v", agentID, err)
			continue
		}
		scanned++
		if states != nil {
			s.cacheHealthState(agentID, states)
		}
		s.processServiceHealthEvents(generator, agentID, agent.Hostname, events)
	}
	if scanned > 0 {
		log.Printf("Service health scan completed: %d agents scanned", scanned)
	}
}

// drainServiceHealth fetches runtime states and takes the events (drain=true semantics used only by the collection loop;
// the dashboard read path fetchHealthStates always uses drain=false, so browsing cannot swallow events)
func (s *Server) drainServiceHealth(agentID string) (map[string]healthStateEntry, []serviceHealthEventView, error) {
	resp, err := s.CallAgent(agentID, "service.health.status", map[string]interface{}{"drain": true})
	if err != nil {
		return nil, nil, err
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		return nil, nil, err
	}
	raw, err := healthJSONMarshal(rpcResp.Data)
	if err != nil {
		return nil, nil, err
	}
	var payload struct {
		States map[string]healthStateEntry `json:"states"`
		Events []serviceHealthEventView    `json:"events"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, nil, err
	}
	return payload.States, payload.Events, nil
}

// processServiceHealthEvents routes events (D9): every one of the three self-heal kinds lands in audit;
// down/blocked/backoff go into alerts (title contains probeId -> true dedup against unread alerts of the same probe);
// all six kinds are sent as notifications (the event allowlist is filtered inside notification.Service).
func (s *Server) processServiceHealthEvents(generator *alert.Generator, agentID, hostname string, events []serviceHealthEventView) {
	if len(events) == 0 {
		return
	}
	if hostname == "" {
		hostname = agentID
	}
	var issues []alert.ServiceHealthIssue
	for _, ev := range events {
		unit := ev.Unit
		if unit == "" {
			unit = ev.ProbeID
		}
		resourceID := agentID + "/" + unit
		label := fmt.Sprintf("%s@%s", ev.ProbeID, hostname)
		switch ev.Kind {
		case "heal_restarted":
			s.audit.LogResource("cockpit-agent", audit.ActionServiceHealthHeal, "service", resourceID,
				map[string]interface{}{"probeId": ev.ProbeID, "unit": unit,
					"detail": ev.Detail, "eventTime": ev.Time},
				"", "cockpit-agent")
			s.notifyServiceHealth(notification.ServiceHealthHealed, "info",
				"服务自愈成功："+label, ev.Detail, resourceID)
		case "heal_failed":
			s.audit.LogResource("cockpit-agent", audit.ActionServiceHealthHealFailed, "service", resourceID,
				map[string]interface{}{"probeId": ev.ProbeID, "unit": unit,
					"detail": ev.Detail, "eventTime": ev.Time},
				"", "cockpit-agent")
			s.notifyServiceHealth(notification.ServiceHealthHealFailed, "error",
				"服务自愈失败："+label, ev.Detail, resourceID)
		case "heal_blocked":
			s.audit.LogResource("cockpit-agent", audit.ActionServiceHealthHealBlocked, "service", resourceID,
				map[string]interface{}{"probeId": ev.ProbeID, "unit": unit,
					"detail": ev.Detail, "eventTime": ev.Time},
				"", "cockpit-agent")
			issues = append(issues, alert.ServiceHealthIssue{
				ProbeID:   ev.ProbeID,
				Title:     fmt.Sprintf("服务健康探针：%s 自愈被白名单拦截（%s）", ev.ProbeID, hostname),
				Message:   "自愈目标 " + unit + " 不在该机的自愈白名单，面板只告警不动作。\n" + ev.Detail,
				AlertType: "warning",
			})
			s.notifyServiceHealth(notification.ServiceHealthHealBlocked, "warning",
				"服务自愈被拦截："+label, ev.Detail, resourceID)
		case "probe_down":
			issues = append(issues, alert.ServiceHealthIssue{
				ProbeID:   ev.ProbeID,
				Title:     fmt.Sprintf("服务健康探针：%s 连续失败（%s）", ev.ProbeID, hostname),
				Message:   "探针 " + ev.ProbeID + " 连续失败达阈值，目标 " + unit + " 可能不可用。\n" + ev.Detail,
				AlertType: "error",
			})
			s.notifyServiceHealth(notification.ServiceHealthDown, "error",
				"服务健康探针失败："+label, ev.Detail, resourceID)
		case "probe_recovered":
			s.notifyServiceHealth(notification.ServiceHealthUp, "info",
				"服务健康探针恢复："+label, ev.Detail, resourceID)
		case "heal_backoff":
			issues = append(issues, alert.ServiceHealthIssue{
				ProbeID:   ev.ProbeID,
				Title:     fmt.Sprintf("服务健康探针：%s 自愈退避额度耗尽（%s）", ev.ProbeID, hostname),
				Message:   "重启窗口额度已用尽，为防重启风暴暂停自愈，仅持续告警。\n" + ev.Detail,
				AlertType: "warning",
			})
			s.notifyServiceHealth(notification.ServiceHealthBackoff, "warning",
				"服务自愈退避："+label, ev.Detail, resourceID)
		default:
			log.Printf("Service health scan: unknown event kind %q from %s", ev.Kind, agentID)
		}
	}
	if len(issues) > 0 {
		generator.CheckServiceHealth(agentID, issues)
	}
}

// notifyServiceHealth notification fan-out (non-blocking; the per-event switch is filtered inside
// notification.Service; explicit allowlist enablement is in events.go)
func (s *Server) notifyServiceHealth(eventType, level, title, message, resourceID string) {
	s.notifier.SendNonBlocking(&notification.Notification{
		EventType:    eventType,
		Title:        title,
		Message:      message,
		Level:        level,
		ResourceType: "service",
		ResourceID:   resourceID,
		Time:         time.Now(),
	})
}

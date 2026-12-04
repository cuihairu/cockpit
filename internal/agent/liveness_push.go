package agent

import (
	"time"

	"github.com/cuihairu/cockpit/internal/oob/liveness"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Out-of-band liveness scheduling (OpenWrt bootstrap node part B, docs/design/oob-openwrt-bootstrap.md):
// the agent side periodically runs three-source probes over the target list and pushes the results upstream as liveness_report.
// The scheduler itself lives in internal/oob/liveness (pure component, no agent dependency).

// newLivenessScheduler assembles the liveness schedule: returns nil when no target list is configured (not wired up, no
// goroutine started). The global port list backfills targets that carry no ports of their own (targets with their own ports win).
func newLivenessScheduler(cfg Config, send func(*protocol.Message) error) *liveness.Scheduler {
	if len(cfg.LivenessTargets) == 0 {
		return nil
	}
	s := &liveness.Scheduler{
		Targets: cfg.LivenessTargets,
		OnCycle: func(reports []liveness.Report) {
			_ = send(buildLivenessReport(reports))
		},
	}
	if cfg.LivenessIntervalSeconds > 0 {
		s.Interval = time.Duration(cfg.LivenessIntervalSeconds) * time.Second
	}
	ports := make([]int, len(cfg.LivenessPorts))
	copy(ports, cfg.LivenessPorts)
	for i := range s.Targets {
		if len(s.Targets[i].Ports) == 0 {
			s.Targets[i].Ports = ports
		}
	}
	return s
}

// buildLivenessReport builds the report message: one entry per target, with per-source verdict
// and evidence description for the three sources (empty descriptions omitted).
func buildLivenessReport(reports []liveness.Report) *protocol.Message {
	items := make([]map[string]interface{}, 0, len(reports))
	for _, r := range reports {
		items = append(items, map[string]interface{}{
			"ip":   r.IP,
			"arp":  sourcePayload(r.ARP),
			"icmp": sourcePayload(r.ICMP),
			"tcp":  sourcePayload(r.TCP),
			"at":   r.At,
		})
	}
	return protocol.NewMessage(protocol.MessageTypeLivenessReport, map[string]interface{}{
		"reports": items,
	})
}

// sourcePayload is a single-source upstream item (the key is omitted when Detail is empty, avoiding empty-string noise).
func sourcePayload(s liveness.Source) map[string]interface{} {
	out := map[string]interface{}{"verdict": string(s.Verdict)}
	if s.Detail != "" {
		out["detail"] = s.Detail
	}
	return out
}

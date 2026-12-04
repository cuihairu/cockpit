package probeagent

import (
	"encoding/json"
	"os"
	"time"

	"github.com/cuihairu/cockpit/core/healthprobe"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Alerter is the alert sink (herald reserved, service-detect-agent.md §4.4); it fires synchronously on each
// state transition; push-channel wiring is a separate batch. It is called synchronously on the probe
// goroutine from the Guard lock callback chain (core/healthprobe/state.go contract) and must not
// synchronously read back Agent/Guard state — that self-deadlocks; pass snapshots via a channel.
type Alerter interface {
	Alert(tr healthprobe.Transition)
}

// AlerterFunc adapter for composing multiple sinks on the cmd side, same idiom as http.HandlerFunc.
type AlerterFunc func(tr healthprobe.Transition)

// Alert implements Alerter.
func (f AlerterFunc) Alert(tr healthprobe.Transition) { f(tr) }

// NopAlerter the default no-op sink.
type NopAlerter struct{}

// Alert no-op implementation.
func (NopAlerter) Alert(healthprobe.Transition) {}

// upstreamRecentWindows caps the number of closed windows carried per target in probe_report:
// the load is bounded; older lookups defer to the server DB (the local ring still keeps 64).
const upstreamRecentWindows = 8

// unixOrZero maps the zero time → 0 (upstream timestamps are uniformly Unix seconds, 0 means "none", matching
// the heartbeat startedAt convention; a direct Unix() would yield a huge negative for year-1).
func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// UpstreamMessage assembles the probe_report message (service-detect-agent.md §4.2): the full target snapshot +
// each target's open window and recently closed windows. Both the fire-on-transition and the periodic fallback send the full
// payload——the server-side upsert is idempotent, so repeated reports are safe.
func (a *Agent) UpstreamMessage() *protocol.Message {
	targets := make([]map[string]interface{}, 0, len(a.guards))
	windows := make([]map[string]interface{}, 0)
	for _, s := range a.Snapshots() {
		targets = append(targets, map[string]interface{}{
			"name":         s.Target,
			"state":        string(s.State),
			"since":        unixOrZero(s.Since),
			"last_checked": unixOrZero(s.LastChecked),
			"last_error":   s.LastError,
		})
		if s.Open != nil {
			windows = append(windows, windowPayload(s.Open.Target,
				s.Open.StartedAt, s.Open.EndedAt, s.Open.LastError))
		}
		recent := s.Recent
		if len(recent) > upstreamRecentWindows {
			recent = recent[len(recent)-upstreamRecentWindows:]
		}
		for i := range recent {
			windows = append(windows, windowPayload(recent[i].Target,
				recent[i].StartedAt, recent[i].EndedAt, recent[i].LastError))
		}
	}
	return protocol.NewMessage(protocol.MessageTypeProbeReport, map[string]interface{}{
		"targets": targets,
		"windows": windows,
	})
}

// windowPayload one upstream window item.
func windowPayload(target string, startedAt, endedAt time.Time, lastError string) map[string]interface{} {
	return map[string]interface{}{
		"target":     target,
		"started_at": unixOrZero(startedAt),
		"ended_at":   unixOrZero(endedAt),
		"last_error": lastError,
	}
}

// WriteStatusFile dumps the observation snapshot to JSON (-status-file, service-detect-agent.md §4.1): tmp+rename
// atomic replace, so the reader always sees a complete file.
func WriteStatusFile(path string, snaps []healthprobe.Snapshot) error {
	b, err := json.MarshalIndent(snaps, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

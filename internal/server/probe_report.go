package server

import (
	"encoding/json"
	"log"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// probeTargetReport probe_report payload item (one-to-one with the probeagent upstream struct).
type probeTargetReport struct {
	Name        string `json:"name"`
	State       string `json:"state"`
	Since       int64  `json:"since"`
	LastChecked int64  `json:"last_checked"`
	LastError   string `json:"last_error"`
}

// probeWindowReport probe_report window payload item (ended_at 0 = failure still ongoing).
type probeWindowReport struct {
	Target    string `json:"target"`
	StartedAt int64  `json:"started_at"`
	EndedAt   int64  `json:"ended_at"`
	LastError string `json:"last_error"`
}

// probeReportPayload probe_report payload (profile §4.2).
type probeReportPayload struct {
	Targets []probeTargetReport `json:"targets"`
	Windows []probeWindowReport `json:"windows"`
}

// handleProbeReport handles the probe agent's probe_report: target snapshot upsert +
// failure window upsert (both idempotent, duplicate reports are safe; agent full resends produce no duplicate rows).
func (s *Server) handleProbeReport(agent *Agent, msg *protocol.Message) {
	if s.db == nil {
		return
	}
	p, err := decodeProbeReport(msg)
	if err != nil {
		log.Printf("probe_report decode failed from agent %s: %v", agent.ID, err)
		return
	}

	targets := make([]storage.ProbeTargetSnapshot, 0, len(p.Targets))
	for _, t := range p.Targets {
		targets = append(targets, storage.ProbeTargetSnapshot{
			Target:      t.Name,
			State:       t.State,
			Since:       probeUnixToTime(t.Since),
			LastChecked: probeUnixToTime(t.LastChecked),
			LastError:   t.LastError,
		})
	}
	if err := s.db.UpsertProbeTargets(agent.ID, targets); err != nil {
		// One table failing must not block the other: windows and snapshots do not depend on each other
		log.Printf("probe targets upsert failed for agent %s: %v", agent.ID, err)
	}

	windows := make([]storage.ProbeWindow, 0, len(p.Windows))
	for _, w := range p.Windows {
		var ended *time.Time
		if w.EndedAt > 0 {
			t := probeUnixToTime(w.EndedAt)
			ended = &t
		}
		windows = append(windows, storage.ProbeWindow{
			Target:    w.Target,
			StartedAt: probeUnixToTime(w.StartedAt),
			EndedAt:   ended,
			LastError: w.LastError,
		})
	}
	if err := s.db.UpsertProbeWindows(agent.ID, windows); err != nil {
		log.Printf("probe windows upsert failed for agent %s: %v", agent.ID, err)
	}
}

// decodeProbeReport decodes the probe_report payload (missing payload = empty report, which is valid).
func decodeProbeReport(msg *protocol.Message) (probeReportPayload, error) {
	var p probeReportPayload
	if msg.Payload == nil {
		return p, nil
	}
	raw, err := json.Marshal(msg.Payload)
	if err != nil {
		// the payload comes from JSON decoding (values are always string/number/bool/nil/map/slice),
		// so marshal cannot fail — defensive registration in tool/known_uncoverable.txt
		return p, err
	}
	err = json.Unmarshal(raw, &p)
	return p, err
}

// probeUnixToTime upstream Unix seconds → time.Time (0 = zero time, matching the agent side's
// "none"; calling time.Unix(0,0) directly would yield 1970-01-01).
func probeUnixToTime(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

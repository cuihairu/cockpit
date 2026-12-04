package server

import (
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
)

// Out-of-band liveness latest state (OpenWrt bootstrap node slice B, docs/design/oob-openwrt-bootstrap.md):
// agents push liveness_report, and the server side keeps only the in-memory latest state for queries. Not persisted —
// observations are seconds-fresh, and after a process restart the next cycle refills them (same discipline as the
// in-memory RemoteSessionManager); capacity is naturally bounded by the target count, and only the latest copy per agent per target is kept.
//
// Boundary: this answers "network-layer reachability"; service-plane reachability belongs to /api/probe (probe_report),
// and the two reporting planes are not mixed.

// defaultLivenessMaxAge freshness threshold: entries older than it are marked stale (unreachable ≠ nonexistent,
// expired reports are still returned; callers decide based on stale).
var defaultLivenessMaxAge = 5 * time.Minute

// livenessSourcePayload single-source upstream item (one-to-one with the agent-side packaging).
type livenessSourcePayload struct {
	Verdict string `json:"verdict"`
	Detail  string `json:"detail,omitempty"`
}

// livenessTargetPayload single-target upstream item.
type livenessTargetPayload struct {
	IP   string                `json:"ip"`
	ARP  livenessSourcePayload `json:"arp"`
	ICMP livenessSourcePayload `json:"icmp"`
	TCP  livenessSourcePayload `json:"tcp"`
	At   int64                 `json:"at"` // verdict time on the agent side (unix seconds)
}

// livenessReportPayload liveness_report payload.
type livenessReportPayload struct {
	Reports []livenessTargetPayload `json:"reports"`
}

// livenessEntry query return item: latest verdict + arrival time and freshness flag.
type livenessEntry struct {
	Report     livenessTargetPayload `json:"report"`
	SeenAt     int64                 `json:"seen_at"`
	AgeSeconds int                   `json:"age_seconds"`
	Stale      bool                  `json:"stale"`
}

// livenessStore in-memory latest state (agentID → ip → entry).
type livenessStore struct {
	mu     sync.RWMutex
	latest map[string]map[string]livenessEntry
	now    func() time.Time
	maxAge time.Duration
}

func newLivenessStore() *livenessStore {
	return &livenessStore{
		latest: map[string]map[string]livenessEntry{},
		now:    time.Now,
		maxAge: defaultLivenessMaxAge,
	}
}

// Record idempotently upserts one agent's current round of reports (duplicate reports only refresh the time).
func (s *livenessStore) Record(agentID string, reports []livenessTargetPayload) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	targets, ok := s.latest[agentID]
	if !ok {
		targets = map[string]livenessEntry{}
		s.latest[agentID] = targets
	}
	for _, r := range reports {
		if r.IP == "" {
			continue
		}
		targets[r.IP] = livenessEntry{Report: r, SeenAt: now.Unix()}
	}
}

// Query returns the latest state filtered by agent/ip (unconfigured filters match everything).
func (s *livenessStore) Query(agentID, ip string) []livenessEntry {
	now := s.now()
	s.mu.RLock()
	out := []livenessEntry{}
	for id, targets := range s.latest {
		if agentID != "" && id != agentID {
			continue
		}
		for targetIP, entry := range targets {
			if ip != "" && targetIP != ip {
				continue
			}
			cp := entry
			age := now.Sub(time.Unix(entry.SeenAt, 0))
			cp.AgeSeconds = int(age.Seconds())
			if cp.AgeSeconds < 0 {
				cp.AgeSeconds = 0
			}
			cp.Stale = age > s.maxAge
			out = append(out, cp)
		}
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].SeenAt != out[j].SeenAt {
			return out[i].SeenAt < out[j].SeenAt
		}
		return out[i].Report.IP < out[j].Report.IP
	})
	return out
}

// decodeLivenessReport decodes the liveness_report payload (missing payload = empty report).
func decodeLivenessReport(msg *protocol.Message) (livenessReportPayload, error) {
	var p livenessReportPayload
	if msg.Payload == nil {
		return p, nil
	}
	raw, err := json.Marshal(msg.Payload)
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(raw, &p)
}

// handleLivenessReport handles out-of-band liveness reports: upserts the in-memory latest state.
func (s *Server) handleLivenessReport(agent *Agent, msg *protocol.Message) {
	if s.livenessStore == nil {
		return
	}
	p, err := decodeLivenessReport(msg)
	if err != nil {
		log.Printf("liveness_report decode failed from agent %s: %v", agent.ID, err)
		return
	}
	s.livenessStore.Record(agent.ID, p.Reports)
}

// handleOobLiveness GET /api/oob/liveness?agent_id=&ip= queries the in-memory latest state.
// It does not verify agent online status: after a disconnect the latest round of verdicts is still valuable, and freshness is given by stale.
func (s *Server) handleOobLiveness(w http.ResponseWriter, r *http.Request) {
	if s.livenessStore == nil {
		s.handleError(w, r, http.StatusServiceUnavailable, "liveness store unavailable")
		return
	}
	entries := s.livenessStore.Query(r.URL.Query().Get("agent_id"), r.URL.Query().Get("ip"))
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"entries": entries,
	})
}

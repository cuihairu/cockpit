package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/cuihairu/cockpit/internal/protocol"
)

// Cross-machine federated log search API (design see docs/guide/logs-design.md M3, D11-D16).
// A global endpoint (not owned by a single agent): fan out the **existing** logs.query in parallel to every online agent
// with the logs capability, returning results grouped per host -- zero agent changes, zero agent storage,
// the server only forwards and does not persist (keeping the D1/D8 philosophy).
//
//	POST /api/logs/search
//	     {type, source, tail≤500, since_minutes, grep, agents?[]}
//	 ←  {results: [{agentId, hostname, ok, truncated?, lines?, error?}],
//	     skipped: [{agentId, reason}]}
//
// Query-type browsing is not audited (same discipline as D9); a single agent failure/timeout does not fail the whole request (D13);
// fan-out is an amplifier, so concurrency and in-flight get a double gate (D12).

// logsSearchMaxTail fan-out narrowing: per-host tail cap (single-host query allows 2000, D11)
const logsSearchMaxTail = 500

// logsSearchMaxConcurrency fan-out concurrency cap (D12)
const logsSearchMaxConcurrency = 4

// logsSearchMaxInFlight endpoint-global in-flight request cap, beyond it 429 (D12)
const logsSearchMaxInFlight = 2

// logsSearchInFlight in-flight counter (package-level, same precedent as logsFollowers)
var logsSearchInFlight atomic.Int32

// logsSearchPayload cross-machine search request body (validation reuses the M1 logsQueryPayload rules)
type logsSearchPayload struct {
	Type         string   `json:"type"`
	Source       string   `json:"source"`
	Tail         int      `json:"tail"`
	SinceMinutes int      `json:"since_minutes"`
	Grep         string   `json:"grep"`
	Agents       []string `json:"agents"`
}

// logsSearchResult per-host result (D14: grouped by agent, no cross-machine time merging)
type logsSearchResult struct {
	AgentID   string `json:"agentId"`
	Hostname  string `json:"hostname"`
	OK        bool   `json:"ok"`
	Truncated bool   `json:"truncated,omitempty"`
	Lines     string `json:"lines,omitempty"`
	Error     string `json:"error,omitempty"`
}

// handleLogsSearch POST /api/logs/search
func (s *Server) handleLogsSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// in-flight gate: counted on entry, always decremented before returning (D12)
	if logsSearchInFlight.Add(1) > logsSearchMaxInFlight {
		logsSearchInFlight.Add(-1)
		s.handleError(w, r, http.StatusTooManyRequests, "too many concurrent searches")
		return
	}
	defer logsSearchInFlight.Add(-1)

	var p logsSearchPayload
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}
	// Reuse the M1 validation (type enum/source allowlist/default tail/grep rules), then add the fan-out narrowing on top (D15/D11)
	q := logsQueryPayload{Type: p.Type, Source: p.Source, Tail: p.Tail,
		SinceMinutes: p.SinceMinutes, Grep: p.Grep}
	if err := validateLogsQuery(&q); err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if q.Tail > logsSearchMaxTail {
		s.handleError(w, r, http.StatusBadRequest,
			fmt.Sprintf("tail out of range [1, %d] for cross-agent search", logsSearchMaxTail))
		return
	}
	for _, id := range p.Agents {
		if id == "" {
			s.handleError(w, r, http.StatusBadRequest, "agents must not contain empty ids")
			return
		}
	}

	// Target filtering (D12): online and carrying the logs capability; when agents is given, take the intersection.
	// A disconnecting agent is deregistered from the registry, absence means offline (no not-found distinction)
	all := s.registry.List()
	inScope := func(a *Agent) bool {
		if !a.HasCapability("logs") {
			return false
		}
		return len(p.Agents) == 0 || containsAgentID(p.Agents, a.ID)
	}
	var targets []*Agent
	for _, a := range all {
		if inScope(a) {
			targets = append(targets, a)
		}
	}
	// Stable output: sort by agentId (registry.List iterates a	map, order is not deterministic)
	sort.Slice(targets, func(i, j int) bool { return targets[i].ID < targets[j].ID })

	// skipped attribution (D12): unavailable targets (offline / no logs capability)
	var skipped []map[string]interface{}
	noteSkipped := func(agentID, reason string) {
		skipped = append(skipped, map[string]interface{}{"agentId": agentID, "reason": reason})
	}
	if len(p.Agents) > 0 {
		for _, id := range p.Agents {
			if a, ok := s.registry.Get(id); ok {
				if !a.HasCapability("logs") {
					noteSkipped(id, "no-logs")
				}
			} else {
				noteSkipped(id, "offline")
			}
		}
	} else {
		for _, a := range all {
			if !a.HasCapability("logs") {
				noteSkipped(a.ID, "no-logs")
			}
		}
	}

	// Fan-out (D12/D13): concurrency ≤4; a single host failure/timeout degrades to ok=false, never a whole-request failure;
	// no target available → 200 with empty results + a skipped explanation
	queryParams := map[string]interface{}{
		"query": map[string]interface{}{
			"type": q.Type, "source": q.Source, "tail": q.Tail,
			"since_minutes": q.SinceMinutes, "grep": q.Grep,
		},
	}
	results := make([]logsSearchResult, len(targets))
	sem := make(chan struct{}, logsSearchMaxConcurrency)
	var wg sync.WaitGroup
	for i, a := range targets {
		wg.Add(1)
		go func(i int, a *Agent) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = s.searchOneAgent(a, queryParams)
		}(i, a)
	}
	wg.Wait()

	if skipped == nil {
		skipped = []map[string]interface{}{}
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"results": results,
		"skipped": skipped,
	})
}

// searchOneAgent single-host search: forwards logs.query, failures degrade to ok=false + error
func (s *Server) searchOneAgent(a *Agent, queryParams map[string]interface{}) logsSearchResult {
	res := logsSearchResult{AgentID: a.ID, Hostname: a.Hostname}
	msg, err := s.CallAgent(a.ID, "logs.query", queryParams)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	rpcResp, err := protocol.DecodeRPCResponse(msg)
	if err != nil {
		res.Error = "agent returned invalid response"
		return res
	}
	if rpcResp.Status == "error" {
		res.Error = rpcResp.Error
		if res.Error == "" {
			res.Error = "agent rejected the operation"
		}
		return res
	}
	data, _ := rpcResp.Data.(map[string]interface{})
	res.OK = true
	res.Lines, _ = data["lines"].(string)
	res.Truncated, _ = data["truncated"].(bool)
	return res
}

// containsAgentID simple containment check (the agents subset is small, not worth building a map)
func containsAgentID(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

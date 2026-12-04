package server

import (
	"log"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// execLogSource is the audit username/userAgent marker: entries come from
// agent-side exec-trace aggregation, not human operations (same cockpit-agent convention as service_health self-healing aggregation).
const execLogSource = "cockpit-agent"

// handleExecLogReport handles agent exec-trace reporting (agent-core P5): each
// entry lands in the server audit table. audit_logs is append-only with no
// foreign-key dedup — upstream semantics are best-effort one-shot delivery
// (agents do not resend on send failure, see the core/execlog batch); duplicate deliveries leave duplicate rows, reconciled by details.execId.
func (s *Server) handleExecLogReport(agent *Agent, msg *protocol.Message) {
	if s.audit == nil || s.db == nil {
		return
	}
	p, err := protocol.DecodeExecLog(msg)
	if err != nil {
		log.Printf("exec_log decode failed from agent %s: %v", agent.ID, err)
		return
	}
	for i := range p.Entries {
		e := p.Entries[i]
		// Record unknown statuses as failure (auditing prefers a false failure report over recording bad debt as success)
		status := audit.StatusFailure
		if e.Status == audit.StatusSuccess {
			status = audit.StatusSuccess
		}
		details := map[string]interface{}{
			"agent":      agent.ID,
			"execId":     e.ID,
			"eventTime":  e.Time,
			"provider":   e.Provider,
			"target":     e.Target,
			"durationMs": e.DurationMs,
		}
		if e.Error != "" {
			details["error"] = e.Error
		}
		if len(e.Params) > 0 {
			details["params"] = e.Params
		}
		resourceID := e.Target
		if resourceID == "" {
			resourceID = e.ID
		}
		if err := s.audit.Log(&audit.LogEntry{
			Username:   execLogSource,
			Action:     audit.ActionExec,
			Resource:   e.Provider,
			ResourceID: resourceID,
			Details:    details,
			UserAgent:  execLogSource,
			Status:     status,
		}); err != nil {
			// Consecutive writes to the same table most likely fail for the same cause, so stop at the first error (the error already identifies the agent)
			log.Printf("exec_log audit write failed for agent %s: %v", agent.ID, err)
			return
		}
	}
}

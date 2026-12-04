package server

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Approval gate API (workflow-design M2d): high-risk Job submissions are first recorded for approval, dispatched only after approval.
//
//	GET  /api/approvals              approval ledger (?status= filter; lazy expiry sweep)
//	GET  /api/approvals/{id}         single detail (including input parameters)
//	POST /api/approvals/{id}/approve approve and dispatch (the original payload from the submission body)
//	POST /api/approvals/{id}/reject  reject (terminal state)
//
// Waiting state is persisted, not held in a goroutine: a server restart does not lose pending approvals (this resolves the M2b project blocking point).
// The submission entry is POST /api/jobs (approval="required"), with the same permission as jobs:write --
// the gate and execution right share the same surface; the value of approval is "explicit second confirmation + separate audit accounting", so permissions are not split.

// approvalTTL is the pending validity period: after expiry, approval no longer hits (DecideApproval condition closes),
// only resubmission is possible. var makes it easy to shorten in tests (same convention as workflowRetryInterval).
var approvalTTL = 10 * time.Minute

// approvalSummaryMax is the command summary truncation (discernible in the list view without opening).
const approvalSummaryMax = 160

// approvalView is the API view: Payload is parsed into parameters for the response (the approver must see what will be executed).
type approvalView struct {
	ID         string                 `json:"id"`
	Kind       string                 `json:"kind"`
	Target     string                 `json:"target"`
	Actor      string                 `json:"actor"`
	Status     string                 `json:"status"`
	Summary    string                 `json:"summary,omitempty"`
	Parameters map[string]interface{} `json:"parameters,omitempty"`
	ExpiresAt  *time.Time             `json:"expiresAt,omitempty"`
	DecidedBy  string                 `json:"decidedBy,omitempty"`
	DecidedAt  *time.Time             `json:"decidedAt,omitempty"`
	JobID      string                 `json:"jobId,omitempty"`
	CreatedAt  time.Time              `json:"createdAt"`
}

func toApprovalView(a *storage.Approval) approvalView {
	v := approvalView{
		ID:        a.ID,
		Kind:      a.Kind,
		Target:    a.Target,
		Actor:     a.Actor,
		Status:    a.Status,
		Summary:   a.Summary,
		ExpiresAt: a.ExpiresAt,
		DecidedBy: a.DecidedBy,
		DecidedAt: a.DecidedAt,
		JobID:     a.JobID,
		CreatedAt: a.CreatedAt,
	}
	if a.Payload != "" {
		var p jobCreatePayload
		if json.Unmarshal([]byte(a.Payload), &p) == nil {
			v.Parameters = p.Parameters
		}
	}
	return v
}

// approvalSummary is the command summary (for agent.exec, take parameters.command and truncate).
func approvalSummary(p *jobCreatePayload) string {
	if p.Type != "agent.exec" {
		return p.Type
	}
	cmd, _ := p.Parameters["command"].(string)
	if len(cmd) > approvalSummaryMax {
		return cmd[:approvalSummaryMax] + "…"
	}
	return cmd
}

// createApproval records a high-risk submission for approval (payload that has not passed validation does not enter approval -- after approval
// it is dispatched as-is, so validation must come first).
func (s *Server) createApproval(p *jobCreatePayload, actor string) (*storage.Approval, error) {
	payloadJSON, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	expires := time.Now().Add(approvalTTL)
	appr := &storage.Approval{
		ID:        protocol.GenerateID(),
		Kind:      "job",
		Payload:   string(payloadJSON),
		Summary:   approvalSummary(p),
		Target:    p.Target,
		Actor:     actor,
		Status:    storage.ApprovalStatusPending,
		ExpiresAt: &expires,
		CreatedAt: time.Now(),
	}
	if err := s.db.CreateApproval(appr); err != nil {
		return nil, err
	}
	return appr, nil
}

// handleApprovalsAPI dispatches /api/approvals[/{id}[/approve|/reject]]
func (s *Server) handleApprovalsAPI(w http.ResponseWriter, r *http.Request, path string) {
	switch {
	case path == "/approvals" && r.Method == http.MethodGet:
		s.handleApprovalsList(w, r)
	case strings.HasPrefix(path, "/approvals/"):
		rest := strings.TrimPrefix(path, "/approvals/")
		if rest == "" {
			s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
			return
		}
		if id, ok := strings.CutSuffix(rest, "/approve"); ok && id != "" {
			if r.Method != http.MethodPost {
				s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			s.handleApprovalApprove(w, r, id)
			return
		}
		if id, ok := strings.CutSuffix(rest, "/reject"); ok && id != "" {
			if r.Method != http.MethodPost {
				s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			s.handleApprovalReject(w, r, id)
			return
		}
		if r.Method == http.MethodGet {
			s.handleApprovalGet(w, r, rest)
			return
		}
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// handleApprovalsList is the approval ledger: first lazily sweep expired entries (pending → expired), then return
// filtered. The sweep and the DecideApproval condition are mutually exclusive (on the status side), so either order is safe.
func (s *Server) handleApprovalsList(w http.ResponseWriter, r *http.Request) {
	if _, err := s.db.ExpireApprovals(time.Now()); err != nil {
		// Sweep failure only degrades: the list is still returned, and single approval still has the expiry condition as a backstop
		log.Printf("approvals: expire sweep: %v", err)
	}
	list, err := s.db.ListApprovals(r.URL.Query().Get("status"), 50)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to list approvals")
		return
	}
	out := make([]approvalView, 0, len(list))
	for i := range list {
		out = append(out, toApprovalView(&list[i]))
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"approvals": out})
}

// handleApprovalGet single detail (does not trigger a sweep; expiry determination closes within the approval condition).
func (s *Server) handleApprovalGet(w http.ResponseWriter, r *http.Request, id string) {
	appr, err := s.db.GetApproval(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "approval not found")
		return
	}
	s.writeJSON(w, http.StatusOK, toApprovalView(appr))
}

// handleApprovalApprove approves and dispatches: the conditional terminal-state write first closes the concurrency (duplicate approvals only
// one hits, the rest get 409), then dispatch by the original payload (actor=submitter). Approval is a terminal state
// and cannot be rolled back; if the agent is offline at this moment, return 503 truthfully (do not falsely claim it was dispatched); retry means resubmit.
func (s *Server) handleApprovalApprove(w http.ResponseWriter, r *http.Request, id string) {
	appr, err := s.db.GetApproval(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "approval not found")
		return
	}
	approver := actorName(r)
	now := time.Now()
	hit, err := s.db.DecideApproval(id, storage.ApprovalStatusApproved, approver, now)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to decide approval")
		return
	}
	if hit == 0 {
		s.handleError(w, r, http.StatusConflict, "approval already decided or expired")
		return
	}

	var p jobCreatePayload
	if err := json.Unmarshal([]byte(appr.Payload), &p); err != nil {
		// Approval is already recorded and dispatch is not feasible: record the ledger truthfully and return 500 (do not falsely claim it was dispatched)
		s.audit.LogResource(approver, audit.ActionApprovalApprove, audit.ResourceApproval, id,
			map[string]interface{}{"actor": appr.Actor, "target": appr.Target, "dispatch": "payload corrupt"},
			s.getClientIP(r), r.UserAgent())
		s.handleError(w, r, http.StatusInternalServerError, "approval payload corrupt")
		return
	}
	s.audit.LogResource(approver, audit.ActionApprovalApprove, audit.ResourceApproval, id,
		map[string]interface{}{"actor": appr.Actor, "target": appr.Target, "summary": appr.Summary},
		s.getClientIP(r), r.UserAgent())

	view, fail := s.submitJob(&p, appr.Actor)
	if fail != nil {
		s.handleError(w, r, fail.code, fail.msg)
		return
	}
	// Best-effort reconciliation write-back: the approval terminal state is already recorded; a missing JobID only affects ledger cross-links
	if err := s.db.SetApprovalJobID(id, view.ID); err != nil {
		log.Printf("approvals: link job for %s: %v", id, err)
	}
	appr.Status = storage.ApprovalStatusApproved
	appr.DecidedBy = approver
	appr.DecidedAt = &now
	appr.JobID = view.ID
	s.writeJSON(w, http.StatusOK, toApprovalView(appr))
}

// handleApprovalReject rejects: terminal state, no Job created, no dispatch.
func (s *Server) handleApprovalReject(w http.ResponseWriter, r *http.Request, id string) {
	appr, err := s.db.GetApproval(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "approval not found")
		return
	}
	approver := actorName(r)
	now := time.Now()
	hit, err := s.db.DecideApproval(id, storage.ApprovalStatusRejected, approver, now)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to decide approval")
		return
	}
	if hit == 0 {
		s.handleError(w, r, http.StatusConflict, "approval already decided or expired")
		return
	}
	s.audit.LogResource(approver, audit.ActionApprovalReject, audit.ResourceApproval, id,
		map[string]interface{}{"actor": appr.Actor, "target": appr.Target},
		s.getClientIP(r), r.UserAgent())
	appr.Status = storage.ApprovalStatusRejected
	appr.DecidedBy = approver
	appr.DecidedAt = &now
	s.writeJSON(w, http.StatusOK, toApprovalView(appr))
}

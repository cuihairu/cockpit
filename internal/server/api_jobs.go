package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Job execution API (design see docs/guide/jobs-design.md; async flow see workflow-design.md W1).
//
//	POST /api/jobs             create a Job, runs in the background, returns 201 immediately with the pending view
//	GET  /api/jobs             recent jobs list (reverse order, limit 50; supports filtering)
//	GET  /api/jobs/{id}        single job detail (includes output)
//	POST /api/jobs/{id}/cancel cancel a pending/running Job (W3 + M2c C6)
//
// Execution flow: validate → create Job (pending) → background goroutine CallAgent(job.exec) →
// final-state success/failed write-back + job_run audit. If the target agent is offline, always 503 (check the
// registry first, same standard as cron).
type jobCreatePayload struct {
	Type       string                 `json:"type"`
	Target     string                 `json:"target"`
	Targets    []string               `json:"targets,omitempty"`    // multi-target fan-out (M2b F1): only legal in workflow steps
	DependsOn  []string               `json:"depends_on,omitempty"` // dependency gating (M2e G1): only legal in workflow steps
	Parameters map[string]interface{} `json:"parameters"`
}

// jobTypes allowed Job types → agent RPC methods (minimal loop only agent.exec;
// register new types here and update the docs/frontend type mapping)
var jobTypes = map[string]string{
	"agent.exec": "job.exec",
}

// jobCancelMethod the cancel-signal RPC method (M2c C1): params {id} locates the agent-side in-flight
// execution by the Job ID carried in at dispatchJob time
const jobCancelMethod = "job.cancel"

// jobSubmitRequest standalone Job submission body: payload + approval-gate switch (M2d).
// Approval is consumed only on the server side; it does not enter agent params or workflow steps (step-level
// approval would create an unrevivable waiting point in advanceWorkflow -- explicitly unsupported).
type jobSubmitRequest struct {
	jobCreatePayload
	Approval string `json:"approval,omitempty"` // "required" = land in the approval gate first, dispatch after approval
}

// approvalRequired the only legal value of the approval switch.
const approvalRequired = "required"

// submitFail the writable-response submission failure surface (shared by submitJob for direct creation and post-approval dispatch).
type submitFail struct {
	code int
	msg  string
}

// submitJob validate → create row (pending) → background dispatch (the shared convergence
// of handleJobCreate and post-approval dispatch, M2d): the target must be online (offline → 503, no ghost rows created).
func (s *Server) submitJob(p *jobCreatePayload, actor string) (*jobView, *submitFail) {
	if err := validateJobPayload(p); err != nil {
		return nil, &submitFail{http.StatusBadRequest, err.Error()}
	}
	// targets fan-out is only legal in workflow steps (M2b F1): standalone Job has single-target semantics
	if len(p.Targets) > 0 {
		return nil, &submitFail{http.StatusBadRequest, "targets is only valid in workflow steps"}
	}
	// depends_on dependency gating is only legal in workflow steps (M2e G1): standalone has no orchestration semantics
	if len(p.DependsOn) > 0 {
		return nil, &submitFail{http.StatusBadRequest, "depends_on is only valid in workflow steps"}
	}
	if _, ok := s.registry.Get(p.Target); !ok {
		return nil, &submitFail{http.StatusServiceUnavailable, "agent offline"}
	}

	// reliability guards (task-recovery-design §6.1/§6.3): execution-window gating + in-flight same-key
	// dedup (repeated submission of the same type+target+params lands only one row)
	if fail := s.submitJobGuard(p); fail != nil {
		return nil, fail
	}

	paramsJSON, _ := json.Marshal(p.Parameters)
	job := &storage.Job{
		ID:         protocol.GenerateID(),
		Type:       p.Type,
		Target:     p.Target,
		Actor:      actor,
		Parameters: string(paramsJSON),
		Status:     storage.JobStatusPending,
		CreatedAt:  time.Now(),
		DedupKey:   jobDedupKey(p.Type, p.Target, p.Parameters),
	}
	if err := s.db.CreateJob(job); err != nil {
		return nil, &submitFail{http.StatusInternalServerError, "failed to create job"}
	}

	// the view is fixed before dispatch: the goroutine mutates the job state in place (pending→running→final),
	// snapshot first so the 201 response body is always pending (the W1 contract) and never races the background write
	view := toJobView(job)

	// background dispatch: final-state write-back + audit are done inside the goroutine (the HTTP request returns immediately)
	s.goBg(func() { s.dispatchJobAsync(job, *p, actor) })
	return &view, nil
}

// handleJobsAPI dispatches /api/jobs[/{id}[/cancel]]
func (s *Server) handleJobsAPI(w http.ResponseWriter, r *http.Request, path string) {
	switch {
	case path == "/jobs" && r.Method == http.MethodGet:
		s.handleJobsList(w, r)
	case path == "/jobs" && r.Method == http.MethodPost:
		s.handleJobCreate(w, r)
	case strings.HasPrefix(path, "/jobs/"):
		rest := strings.TrimPrefix(path, "/jobs/")
		if rest == "" {
			s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
			return
		}
		// POST /api/jobs/{id}/cancel: pending is revocable (W3) / running is revocable (M2c C6)
		if id, ok := strings.CutSuffix(rest, "/cancel"); ok && id != "" {
			if r.Method != http.MethodPost {
				s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			s.handleJobCancel(w, r, id)
			return
		}
		// POST /api/jobs/{id}/retry: manual retry (task-recovery-design §6.2)
		if id, ok := strings.CutSuffix(rest, "/retry"); ok && id != "" {
			if r.Method != http.MethodPost {
				s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			s.handleJobRetry(w, r, id)
			return
		}
		if r.Method == http.MethodGet {
			s.handleJobGet(w, r, rest)
			return
		}
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// validateJobPayload validates the input (type/target/parameters structure and length)
func validateJobPayload(p *jobCreatePayload) error {
	if p.Type == "" {
		return fmt.Errorf("type is required")
	}
	if _, ok := jobTypes[p.Type]; !ok {
		return fmt.Errorf("unsupported job type %q (allowed: agent.exec)", p.Type)
	}
	p.Target = strings.TrimSpace(p.Target)
	if p.Target == "" && len(p.Targets) == 0 {
		return fmt.Errorf("target (agent id) is required")
	}
	if p.Type == "agent.exec" {
		cmd, _ := p.Parameters["command"].(string)
		if strings.TrimSpace(cmd) == "" {
			return fmt.Errorf("parameters.command is required")
		}
		if len(cmd) > 16*1024 {
			return fmt.Errorf("command too large (max 16KB)")
		}
		if t, ok := p.Parameters["timeout_s"].(float64); ok && (t <= 0 || t > 300) {
			return fmt.Errorf("timeout_s out of range (1-300)")
		}
	}
	return nil
}

// handleJobsList recent jobs list (reverse order; filter by status/target/type/workflow_run_id)
func (s *Server) handleJobsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	jobs, err := s.db.ListJobsFiltered(
		q.Get("status"), q.Get("target"), q.Get("type"), q.Get("workflow_run_id"), 50)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to list jobs")
		return
	}
	out := make([]jobView, 0, len(jobs))
	for i := range jobs {
		out = append(out, toJobView(&jobs[i]))
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"jobs": out})
}

// jobView API view: Parameters returned parsed as an object (stored in DB as a JSON string)
type jobView struct {
	ID         string                 `json:"id"`
	Type       string                 `json:"type"`
	Target     string                 `json:"target"`
	Actor      string                 `json:"actor"`
	Status     string                 `json:"status"`
	Parameters map[string]interface{} `json:"parameters,omitempty"`
	Output     string                 `json:"output,omitempty"`
	ExitCode   int                    `json:"exitCode,omitempty"`
	Error      string                 `json:"error,omitempty"`
	CreatedAt  time.Time              `json:"createdAt"`
	StartedAt  *time.Time             `json:"startedAt,omitempty"`
	FinishedAt *time.Time             `json:"finishedAt,omitempty"`
	// RetriedFrom the original Job id (manual-retry provenance chain; empty = original creation, task-recovery-design §6.2)
	RetriedFrom string `json:"retriedFrom,omitempty"`
}

func toJobView(j *storage.Job) jobView {
	v := jobView{
		ID:          j.ID,
		Type:        j.Type,
		Target:      j.Target,
		Actor:       j.Actor,
		Status:      j.Status,
		Output:      j.Output,
		ExitCode:    j.ExitCode,
		Error:       j.Error,
		CreatedAt:   j.CreatedAt,
		StartedAt:   j.StartedAt,
		FinishedAt:  j.FinishedAt,
		RetriedFrom: j.RetriedFrom,
	}
	if j.Parameters != "" {
		var m map[string]interface{}
		if json.Unmarshal([]byte(j.Parameters), &m) == nil {
			v.Parameters = m
		}
	}
	return v
}

// handleJobGet single job detail
func (s *Server) handleJobGet(w http.ResponseWriter, r *http.Request, id string) {
	job, err := s.db.GetJob(id)
	if err != nil {
		// unique primary-key lookup: not found means 404 (no other failure surface)
		s.handleError(w, r, http.StatusNotFound, "job not found")
		return
	}
	s.writeJSON(w, http.StatusOK, toJobView(job))
}

// handleJobCreate creates a Job and runs it in the background (workflow-design W1: creation returns pending immediately,
// dispatch moves to a goroutine; consumers poll the ledger/detail for the final state). With approval="required"
// no Job is created; an approval record is landed instead (M2d), and 202 returns the approval view.
func (s *Server) handleJobCreate(w http.ResponseWriter, r *http.Request) {
	var req jobSubmitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.Approval != "" && req.Approval != approvalRequired {
		s.handleError(w, r, http.StatusBadRequest, "unsupported approval value (allowed: required)")
		return
	}

	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}

	// approval gate: validate first (after approval it is dispatched verbatim, a bad payload must not enter the approval), return once the record lands
	if req.Approval == approvalRequired {
		if err := validateJobPayload(&req.jobCreatePayload); err != nil {
			s.handleError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		if len(req.jobCreatePayload.Targets) > 0 {
			s.handleError(w, r, http.StatusBadRequest, "targets is only valid in workflow steps")
			return
		}
		appr, err := s.createApproval(&req.jobCreatePayload, username)
		if err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "failed to create approval")
			return
		}
		s.audit.LogResource(username, audit.ActionApprovalSubmit, audit.ResourceApproval, appr.ID,
			map[string]interface{}{"target": appr.Target, "summary": appr.Summary},
			s.getClientIP(r), r.UserAgent())
		s.writeJSON(w, http.StatusAccepted, toApprovalView(appr))
		return
	}

	view, fail := s.submitJob(&req.jobCreatePayload, username)
	if fail != nil {
		s.handleError(w, r, fail.code, fail.msg)
		return
	}
	s.writeJSON(w, http.StatusCreated, view)
}

// dispatchJobAsync dispatches a single Job in the background: pending → running → final-state write-back + audit
func (s *Server) dispatchJobAsync(job *storage.Job, payload jobCreatePayload, actor string) {
	now := time.Now()
	job.Status = storage.JobStatusRunning
	job.StartedAt = &now
	if err := s.db.UpdateJob(job); err != nil {
		// a failed running-state write-back does not block execution (the next UpdateJob overwrites it)
		log.Printf("jobs: update running state failed: %v", err)
	}

	success, jobErr := s.dispatchJob(job, payload)

	finished := time.Now()
	job.FinishedAt = &finished
	job.Output, job.Error, job.ExitCode = jobErr.Output, jobErr.Message, jobErr.ExitCode

	// C7 cancel guard: re-read before write-back; if the cancellation write already landed cancelled (exec killed
	// by job.cancel), keep cancelled -- the race between cancellation and execution write-back is converged by the in-DB state, the final state
	// is not overwritten (output/exit_code/error are backfilled into the ledger for inspection)
	if fresh, err := s.db.GetJob(job.ID); err == nil && fresh.Status == storage.JobStatusCancelled {
		job.Status = storage.JobStatusCancelled
		if err := s.db.MarkJobCancelledOutput(job.ID, job.Output, job.Error, job.ExitCode); err != nil {
			log.Printf("jobs: write cancelled output failed: %v", err)
		}
	} else {
		if success {
			job.Status = storage.JobStatusSuccess
		} else {
			job.Status = storage.JobStatusFailed
		}
		if err := s.db.UpdateJob(job); err != nil {
			log.Printf("jobs: update final state failed: %v", err)
		}
	}

	// audit: command inputs go into details (same standard as cron_apply), no credentials involved
	details := map[string]interface{}{
		"type":   job.Type,
		"target": job.Target,
		"status": job.Status,
		"params": payload.Parameters,
	}
	s.audit.LogResource(actor, audit.ActionJobRun, audit.ResourceJob, job.ID,
		details, "", "")
}

// handleJobCancel cancels a Job (W3: pending is revocable; M2c C6: running is revocable: the RPC
// job.cancel kills the in-flight process group; if the agent is unreachable it is honestly refused -- never falsely claims stopped).
// Final states always get 409; the pending→running flip race is converged by the conditional UPDATE inside cancelJob.
func (s *Server) handleJobCancel(w http.ResponseWriter, r *http.Request, id string) {
	job, err := s.db.GetJob(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "job not found")
		return
	}
	if err := s.cancelJob(job); err != nil {
		s.handleError(w, r, http.StatusConflict, err.Error())
		return
	}

	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, audit.ActionJobCancel, audit.ResourceJob, id,
		map[string]interface{}{"type": job.Type, "target": job.Target},
		s.getClientIP(r), r.UserAgent())

	updated, err := s.db.GetJob(id)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to load job")
		return
	}
	s.writeJSON(w, http.StatusOK, toJobView(updated))
}

// cancelJob lands the cancellation according to the Job state (C6): pending → conditional UPDATE (DB-only, nothing dispatched,
// no process to kill); running → RPC job.cancel kill + conditional UPDATE; final state → refuse.
// A pending conditional update hitting 0 rows = the state already flipped (dispatch started) -- re-read the fresh in-DB state and go
// once more (state only moves forward, the recursion is at most one level, no infinite loop). A non-nil return is the 409 message.
func (s *Server) cancelJob(job *storage.Job) error {
	switch job.Status {
	case storage.JobStatusPending:
		hit, err := s.db.CancelJob(job.ID, storage.JobStatusPending, time.Now())
		if err != nil {
			return errors.New("failed to cancel job")
		}
		if hit > 0 {
			return nil
		}
		fresh, err := s.db.GetJob(job.ID)
		if err != nil {
			return errors.New("job not found")
		}
		return s.cancelJob(fresh)
	case storage.JobStatusRunning:
		if _, err := s.CallAgent(job.Target, jobCancelMethod,
			map[string]interface{}{"id": job.ID}); err != nil {
			return fmt.Errorf("cannot cancel running job: %v", err)
		}
		hit, err := s.db.CancelJob(job.ID, storage.JobStatusRunning, time.Now())
		if err != nil {
			return errors.New("failed to cancel job")
		}
		if hit == 0 {
			// race between kill and write-back: exec landed the final state first (success/failed) --
			// its true final state wins, honestly refuse this cancellation
			return errors.New("job already finished")
		}
		return nil
	default:
		return errors.New("job is not cancellable (already finished)")
	}
}

// jobExecError RPC execution result (success + output/exit code/error message)
type jobExecError struct {
	Output   string
	Message  string
	ExitCode int
}

// dispatchJob sends the job.<type> action via CallAgent and summarizes the execution result
func (s *Server) dispatchJob(job *storage.Job, payload jobCreatePayload) (bool, jobExecError) {
	method := jobTypes[job.Type]
	fail := func(msg string) (bool, jobExecError) {
		return false, jobExecError{Message: msg, ExitCode: -1}
	}

	// M2c C1: the Job ID is sent along with the params -- the agent side registers the cancel handle on it (job.cancel locates
	// by id). The other fields of the original params are passed through verbatim
	params := payload.Parameters
	if params == nil {
		params = map[string]interface{}{}
	}
	params["id"] = job.ID

	resp, err := s.CallAgent(job.Target, method, params)
	if err != nil {
		return fail("failed to reach agent: " + err.Error())
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		return fail("agent returned invalid response")
	}
	if rpcResp.Status == "error" {
		msg := rpcResp.Error
		if msg == "" {
			msg = "agent rejected the operation"
		}
		return fail(msg)
	}
	data, _ := rpcResp.Data.(map[string]interface{})
	if data == nil {
		data = map[string]interface{}{}
	}
	je := jobExecError{
		Output:   stringField(data, "output"),
		Message:  stringField(data, "error"),
		ExitCode: intField(data, "exit_code"),
	}
	// non-zero exit code / error message → failed (the output is still returned for display)
	if je.ExitCode != 0 || je.Message != "" {
		return false, je
	}
	return true, je
}

func stringField(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func intField(m map[string]interface{}, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

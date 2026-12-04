// Workflow orchestration engine (split out from api_workflow.go by responsibility): run creation, background
// state-machine advancement, single-step/fanout execution, variable substitution ({{steps.NAME.output}}) and step snapshot write-back.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// handleWorkflowRun creates a run and advances it in the background (W8: re-entry on the same definition gets 409)
func (s *Server) handleWorkflowRun(w http.ResponseWriter, r *http.Request, id string) {
	wf, err := s.db.GetWorkflow(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "workflow not found")
		return
	}
	if active, err := s.db.ActiveWorkflowRun(id); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to check active run")
		return
	} else if active != nil {
		s.handleError(w, r, http.StatusConflict, "workflow is already running")
		return
	}
	// The run is created only when all target agents of the steps are online (same semantics as a single Job: no ghosts; fanout steps
	// validated per host, M2b F8)
	stepPayloads := parseWorkflowSteps(wf)
	for i := range stepPayloads {
		step := &stepPayloads[i]
		for _, tgt := range fanoutTargetsOf(step) {
			if _, ok := s.registry.Get(tgt); !ok {
				s.handleError(w, r, http.StatusServiceUnavailable,
					fmt.Sprintf("agent offline for steps[%d]: %s", i, tgt))
				return
			}
		}
	}

	username := actorName(r)
	var steps []workflowStepRun
	for _, step := range stepPayloads {
		opts, name := stepOptionsFromParams(&step)
		sr := workflowStepRun{
			Name:            name,
			Type:            step.Type,
			Target:          step.Target,
			Status:          storage.JobStatusPending,
			ContinueOnError: opts.ContinueOnError,
		}
		if len(step.Targets) > 0 {
			// Fanout step: step-level Target left empty (aggregated in Targets), one pending row per host
			sr.Targets = make([]workflowStepTargetRun, 0, len(step.Targets))
			for _, tgt := range step.Targets {
				sr.Targets = append(sr.Targets, workflowStepTargetRun{AgentID: tgt, Status: storage.JobStatusPending})
			}
		}
		steps = append(steps, sr)
	}
	stepsJSON, _ := json.Marshal(steps)
	run := &storage.WorkflowRun{
		ID:           protocol.GenerateID(),
		WorkflowID:   wf.ID,
		WorkflowName: wf.Name,
		Status:       storage.WorkflowRunStatusRunning,
		Actor:        username,
		Steps:        string(stepsJSON),
		CreatedAt:    time.Now(),
	}
	if err := s.db.CreateWorkflowRun(run); err != nil {
		// The check-then-act race of concurrent POST /run is covered by the storage layer's atomic conditional insert
		// (S4): the conflict branch returns 409, no more double runs.
		if errors.Is(err, storage.ErrWorkflowRunConflict) {
			s.handleError(w, r, http.StatusConflict, "workflow is already running")
			return
		}
		s.handleError(w, r, http.StatusInternalServerError, "failed to create run")
		return
	}

	s.goBg(func() { s.advanceWorkflow(wf, run, username) })

	s.writeJSON(w, http.StatusCreated, toWorkflowRunView(run))
}

// parseWorkflowSteps parses the definition's steps array (returns empty on parse failure -- validation already passed before row creation)
func parseWorkflowSteps(wf *storage.Workflow) []jobCreatePayload {
	var steps []jobCreatePayload
	if wf.Steps != "" {
		_ = json.Unmarshal([]byte(wf.Steps), &steps)
	}
	return steps
}

// workflowRetryInterval step retry interval; a var so tests can shorten the wait (same
// convention as backupTrackInterval)
var workflowRetryInterval = 5 * time.Second

// stepOutputOf takes the output of the step's final attempt (M2a V4); when the Job row was not created
// (storage error) it is treated as empty output, same semantics as a failed step
func stepOutputOf(job *storage.Job) string {
	if job == nil {
		return ""
	}
	return job.Output
}

// advanceWorkflow the orchestrator: per step create Job -> dispatch -> advance with retry/continue semantics (W4/W5).
// Every attempt is a real Job (queryable in the ledger); retries use a fixed 5s interval.
func (s *Server) advanceWorkflow(wf *storage.Workflow, run *storage.WorkflowRun, actor string) {
	steps := parseWorkflowSteps(wf)
	outputs := make(map[string]string, len(steps))  // step name -> final attempt output (M2a V3/V4)
	outcomes := make(map[string]string, len(steps)) // step name -> success/failed/skipped (M2e G4 dependency gating)
	for i := range steps {
		step := &steps[i]
		opts, name := stepOptionsFromParams(step)

		// Cancellation check: cancelWorkflowRun already stopped run.Steps at step i
		current, err := s.db.GetWorkflowRun(run.ID)
		if err != nil {
			log.Printf("workflow: load run %s failed: %v", run.ID, err)
			return
		}
		if current.Status != storage.WorkflowRunStatusRunning {
			return // already cancelled, stop advancing
		}

		// Dependency gating (M2e G4/G5): if any dependency's terminal state is not success, skip this step (no
		// Job row created); skipped dependencies propagate the same way. Cancellation takes precedence over skipping (checked above).
		if dep, state, gated := unmetDependency(step, outcomes); gated {
			reason := fmt.Sprintf("skipped: dependency %s %s", dep, state)
			s.recordStepSkipped(run, i, step, reason)
			outcomes[name] = workflowStepStatusSkipped
			outputs[name] = "" // M2a V4: {{steps.NAME.output}} resolves to an empty string
			continue
		}
		var job *storage.Job
		var attempts int
		var finalStatus, reason string
		if len(step.Targets) > 0 {
			// Fanout step (M2b F2-F5): run per host, snapshot the whole step back; no step output provided
			// (F7, {{steps.NAME.output}} resolves to an empty string)
			var results []workflowStepTargetRun
			finalStatus, reason, results = s.runWorkflowStepFanout(step, opts, run.ID, actor, outputs)
			s.recordStepTargets(run, i, results, finalStatus, reason)
			outputs[name] = ""
			if finalStatus == storage.JobStatusCancelled {
				return // run already cancelled, terminal state is set by the cancel flow
			}
		} else {
			job, finalStatus, attempts, reason = s.runWorkflowStep(step, opts, run.ID, actor, outputs)
			outputs[name] = stepOutputOf(job)
			s.recordStepResult(run, i, job, finalStatus, attempts, reason)
			if finalStatus == storage.JobStatusCancelled {
				// C9: the step Job was cancelled (linked kill from run cancel, or single Job cancel).
				// The fanout branch returns the same way; when the run is still running (single Job cancel case),
				// set the cancelled terminal state -- a run must not hang as a zombie
				current, err := s.db.GetWorkflowRun(run.ID)
				if err != nil {
					log.Printf("workflow: load run %s for cancelled step failed: %v", run.ID, err)
					return
				}
				if current.Status == storage.WorkflowRunStatusRunning {
					if reason == "" {
						reason = fmt.Sprintf("step %d (%s) cancelled", i, step.Type)
					}
					s.finishWorkflowRun(run, storage.WorkflowRunStatusCancelled, i, reason, actor)
				}
				return
			}
		}
		outcomes[name] = finalStatus // M2e G4: dependency gating reads the status from here

		if finalStatus != storage.JobStatusSuccess && !opts.ContinueOnError {
			if reason == "" {
				reason = fmt.Sprintf("step %d (%s) failed", i, step.Type)
			}
			s.finishWorkflowRun(run, storage.WorkflowRunStatusFailed, i, reason, actor)
			return
		}
	}
	s.finishWorkflowRun(run, storage.WorkflowRunStatusSuccess, len(steps)-1, "", actor)
}

// fanoutTargetsOf the step's target list (M2b): the targets fanout form is returned as-is, the single-target
// form is wrapped into one element -- after definition validation exactly one of the two applies
func fanoutTargetsOf(step *jobCreatePayload) []string {
	if len(step.Targets) > 0 {
		return step.Targets
	}
	return []string{step.Target}
}

// unmetDependency dependency gating decision (M2e G4): returns the first dependency whose terminal state is not success
// and its status. G2 validation guarantees dependencies all have a terminal state in outcomes (prior steps must have run or been skipped);
// a missing entry is treated as unmet (defensive: should not happen).
func unmetDependency(step *jobCreatePayload, outcomes map[string]string) (string, string, bool) {
	for _, dep := range step.DependsOn {
		if state := outcomes[dep]; state != storage.JobStatusSuccess {
			return dep, state, true
		}
	}
	return "", "", false
}

// runWorkflowStep executes a single step (with retry); returns the terminal Job, the summarized status, the actual attempts run,
// and the failure reason ("" = no extra note, default "failed" applies). Each attempt creates its own Job row
// (attempt history goes into the ledger). Variable resolution and revalidation happen before entering the retry loop (M2a V3/V5):
// injection can push the command over the limit; failing revalidation means no dispatch and the step fails directly.
func (s *Server) runWorkflowStep(step *jobCreatePayload, opts stepOptions, runID, actor string, outputs map[string]string) (*storage.Job, string, int, string) {
	params := resolveStepParams(sanitizeStepParams(step.Parameters), outputs)
	if err := validateJobPayload(&jobCreatePayload{Type: step.Type, Target: step.Target, Parameters: params}); err != nil {
		return nil, storage.JobStatusFailed, 0, fmt.Sprintf("step rejected after variable resolution: %v", err)
	}
	maxAttempts := opts.Retry + 1
	var job *storage.Job
	status := storage.JobStatusFailed
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(workflowRetryInterval)
		}
		paramsJSON, _ := json.Marshal(params)
		now := time.Now()
		job = &storage.Job{
			ID:            protocol.GenerateID(),
			Type:          step.Type,
			Target:        step.Target,
			Actor:         "workflow",
			Parameters:    string(paramsJSON),
			Status:        storage.JobStatusPending,
			WorkflowRunID: runID,
			CreatedAt:     now,
		}
		if err := s.db.CreateJob(job); err != nil {
			log.Printf("workflow: create step job failed: %v", err)
			continue
		}
		job.Status = storage.JobStatusRunning
		started := time.Now()
		job.StartedAt = &started
		_ = s.db.UpdateJob(job)

		// Dispatch the resolved parameters (consistent with what is persisted). M1 passed the definition's raw parameters: meta keys leaked to
		// the agent and templates were not resolved -- under M2a variable passing the agent would execute the literal {{...}} text,
		// a legacy defect that had to be fixed
		resolved := *step
		resolved.Parameters = params
		success, jobErr := s.dispatchJob(job, resolved)

		finished := time.Now()
		job.FinishedAt = &finished
		job.Output, job.Error, job.ExitCode = jobErr.Output, jobErr.Message, jobErr.ExitCode

		// C7 cancel guard: re-read before write-back -- a cancel write (linked kill from run cancel / single Job
		// cancel) may have already set cancelled; exec's killed result must not overwrite the terminal state
		finalStatus := storage.JobStatusFailed
		if success {
			finalStatus = storage.JobStatusSuccess
		}
		if fresh, err := s.db.GetJob(job.ID); err == nil && fresh.Status == storage.JobStatusCancelled {
			finalStatus = storage.JobStatusCancelled
			job.Status = storage.JobStatusCancelled
			if err := s.db.MarkJobCancelledOutput(job.ID, job.Output, job.Error, job.ExitCode); err != nil {
				log.Printf("workflow: write cancelled step output failed: %v", err)
			}
		} else {
			job.Status = finalStatus
			_ = s.db.UpdateJob(job)
		}

		s.audit.LogResource(actor, audit.ActionJobRun, audit.ResourceJob, job.ID,
			map[string]interface{}{
				"type": job.Type, "target": job.Target, "status": job.Status,
				"params": params, "workflow_run_id": runID,
			}, "", "")

		if finalStatus == storage.JobStatusCancelled {
			// C9: if the Job was cancelled, retrying is pointless and the run will end up cancelled -- return immediately,
			// no next attempt
			return job, finalStatus, attempt + 1, "run cancelled"
		}
		if success {
			return job, storage.JobStatusSuccess, attempt + 1, ""
		}
		status = storage.JobStatusFailed
	}
	return job, status, maxAttempts, ""
}

// resolveStepParams recursively replaces step output references in string values of the parameter tree (M2a V1/V4):
// {{steps.NAME.output}} -> outputs[NAME]. A missing name yields the empty string -- definition validation (V2) already blocks
// unknown/forward references, and the only reachable source of a missing name at runtime is the referenced step's Job row not being created (storage
// error), where empty output has the same semantics as a failed step. Other {{...}} forms are kept verbatim (V6).
func resolveStepParams(params map[string]interface{}, outputs map[string]string) map[string]interface{} {
	out := make(map[string]interface{}, len(params))
	for k, v := range params {
		out[k] = resolveStepValue(v, outputs)
	}
	return out
}

func resolveStepValue(v interface{}, outputs map[string]string) interface{} {
	switch t := v.(type) {
	case string:
		return stepOutputRefRe.ReplaceAllStringFunc(t, func(tok string) string {
			return outputs[stepOutputRefRe.FindStringSubmatch(tok)[1]]
		})
	case map[string]interface{}:
		m := make(map[string]interface{}, len(t))
		for k, vv := range t {
			m[k] = resolveStepValue(vv, outputs)
		}
		return m
	case []interface{}:
		s := make([]interface{}, len(t))
		for i, vv := range t {
			s[i] = resolveStepValue(vv, outputs)
		}
		return s
	default:
		return v
	}
}

// recordStepResult writes back the step snapshot (status/attempts/jobId/stopReason)
func (s *Server) recordStepResult(run *storage.WorkflowRun, idx int, job *storage.Job, status string, attempts int, stopReason string) {
	run, err := s.db.GetWorkflowRun(run.ID)
	if err != nil {
		log.Printf("workflow: load run for step result failed: %v", err)
		return
	}
	var steps []workflowStepRun
	if json.Unmarshal([]byte(run.Steps), &steps) == nil && idx < len(steps) {
		steps[idx].Status = status
		steps[idx].Attempts = attempts
		if job != nil {
			steps[idx].JobID = job.ID
		}
		if status != storage.JobStatusSuccess {
			if stopReason == "" {
				stopReason = "failed"
			}
			steps[idx].StopReason = stopReason
		}
		if b, err := json.Marshal(steps); err == nil {
			run.Steps = string(b)
			_ = s.db.UpdateWorkflowRun(run)
		}
	}
}

// recordStepSkipped writes back the skipped-step snapshot (M2e G4): no Job row, attempts 0,
// status=skipped + stop reason. On db failure it degrades silently the same way as recordStepResult
// (orchestration is not interrupted by a ledger write-back failure).
func (s *Server) recordStepSkipped(run *storage.WorkflowRun, idx int, step *jobCreatePayload, stopReason string) {
	current, err := s.db.GetWorkflowRun(run.ID)
	if err != nil {
		log.Printf("workflow: load run for step skip failed: %v", err)
		return
	}
	var steps []workflowStepRun
	if json.Unmarshal([]byte(current.Steps), &steps) == nil && idx < len(steps) {
		steps[idx].Status = workflowStepStatusSkipped
		steps[idx].StopReason = stopReason
		if b, err := json.Marshal(steps); err == nil {
			current.Steps = string(b)
			_ = s.db.UpdateWorkflowRun(current)
		}
	}
}

// runWorkflowStepFanout sequential fanout (M2b F2-F5): a full retry cycle per host (each host reuses
// runWorkflowStep with only Target overwritten -- zero agent changes); checks cancellation at target boundaries (F5);
// failure policy same as W5: without continue_on_error the first failure stops, with it all targets run. Returns the aggregated
// status (success only if all succeed, failed if any fails, cancelled if cancelled), the failure reason and per-host
// results (not-run targets are recorded as cancelled/pending).
func (s *Server) runWorkflowStepFanout(step *jobCreatePayload, opts stepOptions, runID, actor string, outputs map[string]string) (string, string, []workflowStepTargetRun) {
	status := storage.JobStatusSuccess
	reason := ""
	results := make([]workflowStepTargetRun, 0, len(step.Targets))
	for t := range step.Targets {
		// Target-boundary cancellation check (F5, same mechanism as the step boundary)
		current, err := s.db.GetWorkflowRun(runID)
		if err != nil {
			log.Printf("workflow: load run %s failed: %v", runID, err)
			break // same semantics as advanceWorkflow on load failure: stop advancing
		}
		if current.Status != storage.WorkflowRunStatusRunning {
			for ; t < len(step.Targets); t++ {
				results = append(results, workflowStepTargetRun{
					AgentID:    step.Targets[t],
					Status:     storage.JobStatusCancelled,
					StopReason: "run cancelled",
				})
			}
			return storage.JobStatusCancelled, "", results
		}
		single := *step
		single.Target = step.Targets[t]
		job, finalStatus, attempts, r := s.runWorkflowStep(&single, opts, runID, actor, outputs)
		if finalStatus != storage.JobStatusSuccess && r == "" {
			r = "failed" // same default as recordStepResult, keeps a single-host failure readable
		}
		results = append(results, workflowStepTargetRun{AgentID: step.Targets[t], Status: finalStatus, JobID: jobIDOf(job), Attempts: attempts, StopReason: r})
		if finalStatus != storage.JobStatusSuccess {
			// Same as M2c C9: when a target is cancelled (linked kill of the in-flight step from run cancel) the whole step aggregates
			// cancelled, not misreported as failed
			if finalStatus == storage.JobStatusCancelled {
				status = storage.JobStatusCancelled
			} else {
				status = storage.JobStatusFailed
			}
			if reason == "" {
				reason = r
			}
			if !opts.ContinueOnError {
				break // F3: remaining targets do not run (snapshot keeps pending rows)
			}
		}
	}
	return status, reason, results
}

// jobIDOf takes the terminal Job's ID (returns empty when the Job row was not created)
func jobIDOf(job *storage.Job) string {
	if job == nil {
		return ""
	}
	return job.ID
}

// recordStepTargets writes the fanout step snapshot back for the whole step (M2b F6): merges per-host results by index
// (not-run targets keep the pending rows from init), step-level Status=aggregated + StopReason
func (s *Server) recordStepTargets(run *storage.WorkflowRun, idx int, results []workflowStepTargetRun, status, stopReason string) {
	run, err := s.db.GetWorkflowRun(run.ID)
	if err != nil {
		log.Printf("workflow: load run for step targets failed: %v", err)
		return
	}
	var steps []workflowStepRun
	if json.Unmarshal([]byte(run.Steps), &steps) == nil && idx < len(steps) {
		steps[idx].Status = status
		for t := range results {
			if t < len(steps[idx].Targets) {
				steps[idx].Targets[t] = results[t]
			}
		}
		if status == storage.JobStatusFailed {
			// cancelled does not set the step-level StopReason (the not-run reason lives in the per-host entries); failed's
			// reason is guaranteed non-empty by the fanout runner's aggregation (a single-host failure defaults to "failed")
			steps[idx].StopReason = stopReason
		}
		if b, err := json.Marshal(steps); err == nil {
			run.Steps = string(b)
			_ = s.db.UpdateWorkflowRun(run)
		}
	}
}

// finishWorkflowRun puts the run into its terminal state + audit (checkpoint records the steps summary)
func (s *Server) finishWorkflowRun(run *storage.WorkflowRun, status string, failedIdx int, reason, actor string) {
	run, err := s.db.GetWorkflowRun(run.ID)
	if err != nil {
		log.Printf("workflow: load run for finish failed: %v", err)
		return
	}
	// Audit write precedes the terminal UPDATE: the UPDATE must be the orchestration goroutine's last DB write.
	// Under the original order (audit after UPDATE), when a polling test observed the terminal state the goroutine still had one
	// unobservable audit insert left; concurrent with TempDir cleanup that means "directory not empty"
	// (confirmed in CI by TestWorkflowFanoutOutputEmpty; TestCovTerminalAgentClose is the same class).
	// Observing the terminal state implies no later write, which deterministically holds for the success/failure-stop/cancel paths.
	details := map[string]interface{}{
		"workflow":  run.WorkflowName,
		"status":    status,
		"steps_run": failedIdx + 1,
	}
	if reason != "" {
		details["reason"] = reason
	}
	s.audit.LogResource(actor, audit.ActionWorkflowRun, audit.ResourceWorkflow, run.ID,
		details, "", "")
	run.Status = status
	finished := time.Now()
	run.FinishedAt = &finished
	// Terminal conditional write (M2c, same semantics as Job CancelJob): only applies while still running. The race between cancel
	// and a step's natural terminal state is reachable (the kill loses to exec's finish-up and the step ends failed);
	// whoever lands the terminal state first wins -- cancelled is not flipped to failed/success
	hit, err := s.db.FinishWorkflowRun(run.ID, status, finished)
	if err != nil {
		log.Printf("workflow: update run final state failed: %v", err)
		return
	}
	if hit == 0 {
		log.Printf("workflow: run %s already terminal, skip finish as %s", run.ID, status)
	}
}

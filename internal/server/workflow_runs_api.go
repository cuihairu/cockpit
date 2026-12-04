// Workflow run ledger/detail/cancel HTTP surface (split out from api_workflow.go by responsibility):
// ledger and detail reads, cancel (terminal conditional write + in-flight step Job linked kill).
package server

import (
	"log"
	"net/http"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/storage"
)

// handleWorkflowRunsList the run ledger for a given definition
func (s *Server) handleWorkflowRunsList(w http.ResponseWriter, r *http.Request, id string) {
	if _, err := s.db.GetWorkflow(id); err != nil {
		s.handleError(w, r, http.StatusNotFound, "workflow not found")
		return
	}
	runs, err := s.db.ListWorkflowRuns(id)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to list runs")
		return
	}
	out := make([]workflowRunView, 0, len(runs))
	for i := range runs {
		out = append(out, toWorkflowRunView(&runs[i]))
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"runs": out})
}

func (s *Server) handleWorkflowRunGet(w http.ResponseWriter, r *http.Request, id string) {
	run, err := s.db.GetWorkflowRun(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "run not found")
		return
	}
	s.writeJSON(w, http.StatusOK, toWorkflowRunView(run))
}

// handleWorkflowRunCancel cancel a run (W3 stop advance + M2c C8 kill in-flight): set
// cancelled -- the orchestrator checks this status before advancing the next step and stops; in-flight step Jobs go through
// job.cancel linked kill (a runaway command no longer runs to its full timeout), the killed Job's write-back hits
// runWorkflowStep's C7 cancel guard, the step snapshot records cancelled + stopReason
// "run cancelled" (same semantics as F5 not-run targets).
func (s *Server) handleWorkflowRunCancel(w http.ResponseWriter, r *http.Request, id string) {
	run, err := s.db.GetWorkflowRun(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "run not found")
		return
	}
	if run.Status != storage.WorkflowRunStatusRunning {
		s.handleError(w, r, http.StatusConflict, "run is not running")
		return
	}
	username := actorName(r)
	// Audit write precedes the terminal UPDATE (same write-order invariant as finishWorkflowRun: observing the terminal state implies
	// no later write to the run row -- this handler no longer touches the run row)
	s.audit.LogResource(username, audit.ActionWorkflowCancel, audit.ResourceWorkflow, id,
		map[string]interface{}{"workflow": run.WorkflowName},
		s.getClientIP(r), r.UserAgent())
	run.Status = storage.WorkflowRunStatusCancelled
	finished := time.Now()
	run.FinishedAt = &finished
	// Conditional terminal write (M2c, same semantics as finishWorkflowRun): only applies while still running --
	// under the cancel vs. step-natural-terminal race the first to land wins, the latecomer gets an honest 409
	hit, err := s.db.FinishWorkflowRun(id, storage.WorkflowRunStatusCancelled, finished)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to cancel run")
		return
	}
	if hit == 0 {
		s.handleError(w, r, http.StatusConflict, "run is not running")
		return
	}
	// C8: linked kill of in-flight step Jobs (best-effort -- unreachable individual targets only log,
	// the run is already terminal and is not rolled back)
	s.cancelRunJobs(id)
	s.writeJSON(w, http.StatusOK, toWorkflowRunView(run))
}

// cancelRunJobs kills a run's in-flight step Jobs (M2c C8): running ones get per-job job.cancel +
// a conditional UPDATE to cancelled; pending (the microsecond window between row creation and dispatch) gets DB-only conditional cancel,
// preventing the cancel ledger from leaving orphan pending rows with no terminal state. No separate cancel audit is emitted (its exec write-back
// already has a job_run audit).
func (s *Server) cancelRunJobs(runID string) {
	s.cancelRunJobsStatus(runID, storage.JobStatusRunning)
	s.cancelRunJobsStatus(runID, storage.JobStatusPending)
}

// cancelRunJobsStatus kills a run's step Jobs in a given in-flight status: running go through job.cancel +
// a conditional UPDATE (the core of C8); pending can be directly conditionally cancelled, 0 rows hit means it just flipped to
// running (cancel vs. dispatch race) -- the running kill path is the fallback (same C6-style
// fallthrough, unknown IDs are idempotent on the agent side, worst case the cancel arrives before exec and is a no-op).
func (s *Server) cancelRunJobsStatus(runID, status string) {
	jobs, err := s.db.ListJobsFiltered(status, "", "", runID, 50)
	if err != nil {
		log.Printf("workflow: list %s step jobs for cancel failed: %v", status, err)
		return
	}
	for i := range jobs {
		job := &jobs[i]
		if status == storage.JobStatusPending {
			hit, err := s.db.CancelJob(job.ID, storage.JobStatusPending, time.Now())
			if err != nil {
				log.Printf("workflow: mark step job %s cancelled failed: %v", job.ID, err)
				continue
			}
			if hit == 1 {
				continue
			}
			// flipped to running -> RPC kill fallback
		}
		if _, err := s.CallAgent(job.Target, jobCancelMethod,
			map[string]interface{}{"id": job.ID}); err != nil {
			log.Printf("workflow: kill step job %s failed: %v", job.ID, err)
			continue
		}
		if _, err := s.db.CancelJob(job.ID, storage.JobStatusRunning, time.Now()); err != nil {
			log.Printf("workflow: mark step job %s cancelled failed: %v", job.ID, err)
		}
	}
}

// actorName extracts the request username (falls back to unknown with no auth context; background goroutines pass nil)
func actorName(r *http.Request) string {
	if r == nil {
		return "workflow"
	}
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		return userInfo.Username
	}
	return "unknown"
}

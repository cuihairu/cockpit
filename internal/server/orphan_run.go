package server

import (
	"log"
	"time"

	"github.com/cuihairu/cockpit/internal/storage"
)

// Server-restart orphan sweep (runs before the approval gate): Job dispatch
// (dispatchJobAsync) and workflow advancement (advanceWorkflow) are both in-process goroutines, lost on restart — leftover pending/
// running Job rows and running WorkflowRun rows no longer have an advancer; waiting on forever would hang forever.
// During startup (before HTTP starts accepting traffic) they are converged once into the failed terminal state, same approach as backup's
// recoverOrphanBackupRuns: per-row conditional UPDATE, never rewriting rows already in a terminal state.

// orphanErrMsg error summary recorded when orphaned rows are settled (goes into Job.error; runs have no error column so only the status is recorded).
const orphanErrMsg = "server restarted during execution"

// recoverOrphanRuns converges non-terminal Jobs (pending/running) left over from the restart and running
// WorkflowRuns into failed. The Job side and the run side are independent: if one side's query fails, only log and
// continue; the other side sweeps as usual (one side being unavailable must not stall the other side's orphan convergence).
func (s *Server) recoverOrphanRuns() {
	swept := 0
	// running before pending: pending rows hold the window state where the dispatch goroutine
	// has not yet flipped after row creation; after a restart none of them has an advancer
	for _, status := range []string{storage.JobStatusRunning, storage.JobStatusPending} {
		jobs, err := s.db.ListJobsFiltered(status, "", "", "", 10000)
		if err != nil {
			log.Printf("recover orphan jobs (%s): %v", status, err)
			continue
		}
		for _, job := range jobs {
			if _, err := s.db.FailJob(job.ID, status, time.Now(), orphanErrMsg); err != nil {
				log.Printf("recover job %s: %v", job.ID, err)
				continue
			}
			swept++
		}
	}

	runs, err := s.db.RunningWorkflowRuns()
	if err != nil {
		log.Printf("recover orphan workflow runs: %v", err)
		return
	}
	for _, run := range runs {
		if _, err := s.db.FinishWorkflowRun(run.ID, storage.WorkflowRunStatusFailed, time.Now()); err != nil {
			log.Printf("recover workflow run %s: %v", run.ID, err)
			continue
		}
		swept++
	}

	if swept > 0 {
		log.Printf("Recovered %d orphan job/run records", swept)
	}
}

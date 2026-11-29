package storage

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// Job execution model (design in docs/guide/jobs-design.md).
//
// Job is the control plane's unified execution abstraction: every "click to run an ops action" becomes
// a persistent Job record. type determines the action semantics (agent.exec is the first built-in type),
// target is the executing agent, and Parameters holds JSON inputs. State machine:
//
//	pending → running → success | failed
//
// Output and exit code are written back on completion; only the tail of
// Parameters/Output is stored to prevent table bloat (output cap JobMaxOutput).
const (
	JobStatusPending   = "pending"
	JobStatusRunning   = "running"
	JobStatusSuccess   = "success"
	JobStatusFailed    = "failed"
	JobStatusCancelled = "cancelled"

	// JobMaxOutput output retention cap (bytes): only the tail of the run output is kept
	JobMaxOutput = 64 * 1024
)

// Job is a persisted record of a single execution
type Job struct {
	ID         string `gorm:"primaryKey" json:"id"`
	Type       string `gorm:"index" json:"type"`
	Target     string `gorm:"index" json:"target"` // agent id
	Actor      string `json:"actor"`
	Parameters string `json:"-"` // JSON-encoded input params (parsed back into an object at the API layer on read)
	Status     string `gorm:"index" json:"status"`
	ExitCode   int    `json:"exitCode,omitempty"`
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
	// WorkflowRunID the owning Workflow run (empty = standalone Job); workflow-design W5
	WorkflowRunID string `gorm:"index;default:''" json:"workflowRunId,omitempty"`
	// DedupKey dedup key (hash of type+target+normalized params); used at submission
	// time to block duplicate in-flight (non-terminal) submissions with the same params for the same target, see task-recovery-design §6.1
	DedupKey string `gorm:"index;default:''" json:"dedupKey,omitempty"`
	// RetriedFrom the original Job id (manual-retry provenance chain; empty = original creation)
	RetriedFrom string     `gorm:"index;default:''" json:"retriedFrom,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty"`
}

// CreateJob creates a new Job (the caller fills in ID/Type/Target/Actor/Status)
func (d *DB) CreateJob(job *Job) error {
	return d.db.Create(job).Error
}

// GetJob fetches a single record by ID
func (d *DB) GetJob(id string) (*Job, error) {
	var job Job
	if err := d.db.First(&job, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &job, nil
}

// ListJobs returns the most recent limit records (newest first, descending by time)
func (d *DB) ListJobs(limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 50
	}
	var jobs []Job
	if err := d.db.Order("created_at desc").Limit(limit).Find(&jobs).Error; err != nil {
		return nil, err
	}
	return jobs, nil
}

// GetActiveJobByDedupKey finds an in-flight (pending/running) Job with the same key, for submission
// dedup (task-recovery-design §6.1). Terminal Jobs do not count as in-flight: a task with the same
// params can be created again (history stays queryable and retryable), so the legitimate "run the
// same params again after completion" need is not blocked. Returns nil, nil when no in-flight duplicate exists.
func (d *DB) GetActiveJobByDedupKey(dedupKey string) (*Job, error) {
	var job Job
	err := d.db.Where("dedup_key = ? AND status IN ?",
		dedupKey, []string{JobStatusPending, JobStatusRunning}).
		Order("created_at desc").First(&job).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &job, nil
}

// UpdateJob writes back the execution result (status/exit code/output/error/timestamps)
func (d *DB) UpdateJob(job *Job) error {
	return d.db.Model(job).Save(job).Error
}

// CancelJob conditionally writes the terminal state cancelled (C6): it only takes effect when the current status matches fromStatus,
// returning the number of rows actually hit. Callers no longer rely on check-then-update —
// the pending→running flip race is closed inside the UPDATE.
func (d *DB) CancelJob(id, fromStatus string, finished time.Time) (int64, error) {
	res := d.db.Model(&Job{}).Where("id = ? AND status = ?", id, fromStatus).
		Updates(map[string]interface{}{"status": JobStatusCancelled, "finished_at": finished})
	return res.RowsAffected, res.Error
}

// FailJob conditionally writes the terminal state failed (orphan cleanup): it only takes effect when the current
// status matches fromStatus, recording the error summary with the terminal state. Used at server restart to clean
// up leftover pending/running rows — the same conditional UPDATE as CancelJob: scans never rewrite terminal rows.
func (d *DB) FailJob(id, fromStatus string, finished time.Time, errMsg string) (int64, error) {
	res := d.db.Model(&Job{}).Where("id = ? AND status = ?", id, fromStatus).
		Updates(map[string]interface{}{"status": JobStatusFailed, "error": errMsg, "finished_at": finished})
	return res.RowsAffected, res.Error
}

// MarkJobCancelledOutput writes back only the execution result for a Job already in the cancelled terminal
// state (the terminal-side C7 guard): after exec is killed, dispatchJobAsync receives a killed result;
// output/exit_code/error must be added to the ledger, but the status must remain cancelled.
func (d *DB) MarkJobCancelledOutput(id, output, errMsg string, exitCode int) error {
	return d.db.Model(&Job{}).Where("id = ? AND status = ?", id, JobStatusCancelled).
		Updates(map[string]interface{}{"output": output, "exit_code": exitCode, "error": errMsg}).Error
}

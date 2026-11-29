package storage

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// Workflow and asynchronous Job model (design see docs/guide/workflow-design.md).
//
// A Workflow is "an orchestration of a set of Jobs": the definition (Workflow) persists an ordered chain of steps,
// and each run (WorkflowRun) incrementally creates real Jobs into the unified ledger. The run state machine:
//
//	running → success | failed | cancelled
//
// Step runtime state is stored as a JSON snapshot in run.Steps; historical runs remain readable after the definition is deleted.
// ErrWorkflowRunConflict this workflow already has a running instance (S4 concurrent double-run protection).
// CreateWorkflowRun atomically checks inside a transaction and returns; callers map this to 409.
var ErrWorkflowRunConflict = errors.New("workflow has an active run")

const (
	WorkflowRunStatusRunning   = "running"
	WorkflowRunStatusSuccess   = "success"
	WorkflowRunStatusFailed    = "failed"
	WorkflowRunStatusCancelled = "cancelled"

	// WorkflowMaxSteps upper limit on steps per workflow
	WorkflowMaxSteps = 20
)

// Workflow orchestration definition
type Workflow struct {
	ID          string    `gorm:"primaryKey" json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Steps       string    `json:"-"` // steps array as a JSON string (parsed back into objects at the API layer)
	CreatedBy   string    `json:"createdBy"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// WorkflowRun a single run instance (WorkflowName is redundant so the ledger stays readable after the definition is deleted)
type WorkflowRun struct {
	ID           string     `gorm:"primaryKey" json:"id"`
	WorkflowID   string     `gorm:"index" json:"workflowId"`
	WorkflowName string     `json:"workflowName"`
	Status       string     `gorm:"index" json:"status"`
	Actor        string     `json:"actor"`
	Steps        string     `json:"-"` // JSON snapshot of runtime state
	CreatedAt    time.Time  `json:"createdAt"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
}

// CreateWorkflow creates a new definition
func (d *DB) CreateWorkflow(wf *Workflow) error {
	return d.db.Create(wf).Error
}

// GetWorkflow gets a definition by ID
func (d *DB) GetWorkflow(id string) (*Workflow, error) {
	var wf Workflow
	if err := d.db.First(&wf, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &wf, nil
}

// ListWorkflows lists definitions (newest first)
func (d *DB) ListWorkflows() ([]Workflow, error) {
	var wfs []Workflow
	if err := d.db.Order("created_at desc").Find(&wfs).Error; err != nil {
		return nil, err
	}
	return wfs, nil
}

// UpdateWorkflow writes back a definition (name/description/steps/updated_at)
func (d *DB) UpdateWorkflow(wf *Workflow) error {
	return d.db.Model(wf).Save(wf).Error
}

// DeleteWorkflow deletes a definition (historical runs are retained, no cascade)
func (d *DB) DeleteWorkflow(id string) error {
	return d.db.Delete(&Workflow{}, "id = ?", id).Error
}

// CreateWorkflowRun creates a new run instance. Atomically validates inside a transaction that this workflow has no running
// instance (check-then-act race S4 for concurrent POST /run): if a run is already in progress,
// returns ErrWorkflowRunConflict without inserting a second one.
func (d *DB) CreateWorkflowRun(run *WorkflowRun) error {
	return d.db.Transaction(func(tx *gorm.DB) error {
		var cnt int64
		if err := tx.Model(&WorkflowRun{}).
			Where("workflow_id = ? AND status = ?", run.WorkflowID, WorkflowRunStatusRunning).
			Count(&cnt).Error; err != nil {
			return err
		}
		if cnt > 0 {
			return ErrWorkflowRunConflict
		}
		return tx.Create(run).Error
	})
}

// GetWorkflowRun gets a run instance by ID
func (d *DB) GetWorkflowRun(id string) (*WorkflowRun, error) {
	var run WorkflowRun
	if err := d.db.First(&run, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &run, nil
}

// ListWorkflowRuns run ledger for a definition (newest first)
func (d *DB) ListWorkflowRuns(workflowID string) ([]WorkflowRun, error) {
	var runs []WorkflowRun
	if err := d.db.Where("workflow_id = ?", workflowID).
		Order("created_at desc").Find(&runs).Error; err != nil {
		return nil, err
	}
	return runs, nil
}

// UpdateWorkflowRun writes back run state (status/steps/finished_at)
func (d *DB) UpdateWorkflowRun(run *WorkflowRun) error {
	return d.db.Model(run).Save(run).Error
}

// FinishWorkflowRun conditional terminal-state write-back (M2c): takes effect only while the run is still running, returns
// the number of rows actually matched. When cancellation (handleWorkflowRunCancel) races with a step's natural terminal state, the first to land
// wins; a later failed/success must not overwrite a run already in a terminal state (same convention as Job CancelJob)
func (d *DB) FinishWorkflowRun(id, status string, finished time.Time) (int64, error) {
	res := d.db.Model(&WorkflowRun{}).Where("id = ? AND status = ?", id, WorkflowRunStatusRunning).
		Updates(map[string]interface{}{"status": status, "finished_at": finished})
	return res.RowsAffected, res.Error
}

// ActiveWorkflowRun returns the in-progress run for a definition (nil if none, not treated as an error)
func (d *DB) ActiveWorkflowRun(workflowID string) (*WorkflowRun, error) {
	var run WorkflowRun
	err := d.db.Where("workflow_id = ? AND status = ?", workflowID, WorkflowRunStatusRunning).
		First(&run).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &run, nil
}

// RunningWorkflowRuns all in-progress runs (for orphan cleanup after server restart, not filtered by definition)
func (d *DB) RunningWorkflowRuns() ([]WorkflowRun, error) {
	var runs []WorkflowRun
	if err := d.db.Where("status = ?", WorkflowRunStatusRunning).Find(&runs).Error; err != nil {
		return nil, err
	}
	return runs, nil
}

// ListJobsFiltered Job ledger with filters (status/target/type/parent run; empty values do not filter)
func (d *DB) ListJobsFiltered(status, target, jobType, runID string, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 50
	}
	q := d.db.Model(&Job{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	if target != "" {
		q = q.Where("target = ?", target)
	}
	if jobType != "" {
		q = q.Where("type = ?", jobType)
	}
	if runID != "" {
		q = q.Where("workflow_run_id = ?", runID)
	}
	var jobs []Job
	if err := q.Order("created_at desc").Limit(limit).Find(&jobs).Error; err != nil {
		return nil, err
	}
	return jobs, nil
}

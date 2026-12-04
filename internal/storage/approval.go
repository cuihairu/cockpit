package storage

import (
	"time"
)

// Approval gate (workflow-design M2d): a high-risk Job first lands an approval record after submission and is dispatched only once approved.
//
// The waiting state is persisted in the database, not in a goroutine — when M2b was chartered, "waiting-state goroutines cannot be revived" was the blocking point for the approval
// gate; the SQLite row remains pending after a server restart and is advanced by an explicit human approval, so there are no orphans.
// Decoupled from jobs/workflow_runs: no Job row is created while the approval is unapproved (in audit terms "submission" and "execution"
// are two separable entries); after approval the JobID is written back for two-way reconciliation.

const (
	ApprovalStatusPending  = "pending"
	ApprovalStatusApproved = "approved"
	ApprovalStatusRejected = "rejected"
	ApprovalStatusExpired  = "expired"
)

// Approval one pending/decided approval.
type Approval struct {
	// ID unique identifier of the approval.
	ID string `gorm:"primaryKey" json:"id"`
	// Kind type of the request object (always "job" today; field kept for workflow-definition-level approval extension).
	Kind string `json:"kind"`
	// Payload JSON of jobCreatePayload (dispatched verbatim after approval; stored without altering its semantics).
	Payload string `json:"-"`
	// Summary command summary, used so list views avoid parsing JSON (stored truncated).
	Summary string `json:"summary,omitempty"`
	// Target agent to execute on.
	Target string `gorm:"index" json:"target"`
	// Actor submitter.
	Actor string `json:"actor"`
	// Status pending / approved / rejected / expired.
	Status string `gorm:"index" json:"status"`
	// ExpiresAt expiry time while pending (after expiry DecideApproval no longer matches, see below).
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// DecidedBy decision maker (may differ from the submitter; a second confirmation by the same person is also legitimate in personal scenarios, audit distinguishes them).
	DecidedBy string `json:"decidedBy,omitempty"`
	// DecidedAt decision time.
	DecidedAt *time.Time `json:"decidedAt,omitempty"`
	// JobID Job dispatched after approval (for reconciliation; empty = not dispatched).
	JobID string `gorm:"index;default:''" json:"jobId,omitempty"`
	// CreatedAt submission time.
	CreatedAt time.Time `json:"createdAt"`
}

// CreateApproval creates a new approval record.
func (d *DB) CreateApproval(a *Approval) error {
	return d.db.Create(a).Error
}

// GetApproval gets a single record by ID.
func (d *DB) GetApproval(id string) (*Approval, error) {
	var a Approval
	if err := d.db.First(&a, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &a, nil
}

// ListApprovals approval ledger (newest first); empty status = no filter.
func (d *DB) ListApprovals(status string, limit int) ([]Approval, error) {
	if limit <= 0 {
		limit = 50
	}
	q := d.db.Model(&Approval{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var list []Approval
	if err := q.Order("created_at desc").Limit(limit).Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// DecideApproval conditional terminal-state write-back of approved/rejected: matches only while still pending and not yet expired
// (expiry is closed within the same condition, no separate check-then-update steps needed). Returns the number of rows actually matched — under concurrent duplicate
// approvals only the first one matches; the rest get 0 rows, which maps to 409.
func (d *DB) DecideApproval(id, status, by string, at time.Time) (int64, error) {
	res := d.db.Model(&Approval{}).
		Where("id = ? AND status = ? AND (expires_at IS NULL OR expires_at > ?)", id, ApprovalStatusPending, at).
		Updates(map[string]interface{}{
			"status":     status,
			"decided_by": by,
			"decided_at": at,
		})
	return res.RowsAffected, res.Error
}

// SetApprovalJobID writes back the dispatched Job ID after approval (terminal rows only, for idempotent reconciliation).
func (d *DB) SetApprovalJobID(id, jobID string) error {
	return d.db.Model(&Approval{}).Where("id = ?", id).
		Updates(map[string]interface{}{"job_id": jobID}).Error
}

// ExpireApprovals batch-lands expired pending rows as expired; decided rows are unaffected.
// Converges with DecideApproval from both directions: either running first is safe (the mutual exclusion is in status).
func (d *DB) ExpireApprovals(now time.Time) (int64, error) {
	res := d.db.Model(&Approval{}).
		Where("status = ? AND expires_at IS NOT NULL AND expires_at <= ?", ApprovalStatusPending, now).
		Updates(map[string]interface{}{"status": ApprovalStatusExpired})
	return res.RowsAffected, res.Error
}

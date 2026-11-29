package storage

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ProbeTargetSnapshot target observation snapshot reported by the probe agent
// (cockpit-probe-agent) (service-detection agent B5): one row per agent+target, upserted, queried for
// "what state each target is in now". Complements ProbeResult probe history (recorded round by round
// on the server side): this table holds the latest value of the agent-side authoritative snapshot.
type ProbeTargetSnapshot struct {
	ID      string `gorm:"primaryKey" json:"id"`
	AgentID string `gorm:"uniqueIndex:idx_probe_target_snapshot,priority:1" json:"agentId"`
	Target  string `gorm:"uniqueIndex:idx_probe_target_snapshot,priority:2" json:"target"`
	// State three states: unknown (cold zone) / healthy / faulty (consistent with core/healthprobe)
	State       string    `gorm:"index" json:"state"`
	Since       time.Time `json:"since"`
	LastChecked time.Time `json:"lastChecked"`
	LastError   string    `json:"lastError"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// BeforeCreate GORM hook
func (p *ProbeTargetSnapshot) BeforeCreate(tx *gorm.DB) error {
	if p.ID == "" {
		p.ID = uuid.New().String()
	}
	return nil
}

// ProbeWindow fault window reported by the probe agent (queried for "what time range was unavailable",
// croupier system-role probe semantics): unique upsert on (agent,target,started_at); a window-close
// report changes EndedAt from nil to a timestamp. Cleanup outside the retention period follows ProbeResult (D10).
type ProbeWindow struct {
	ID        string     `gorm:"primaryKey" json:"id"`
	AgentID   string     `gorm:"index:idx_probe_window_agent,priority:1;uniqueIndex:idx_probe_window_key,priority:1" json:"agentId"`
	Target    string     `gorm:"index:idx_probe_window_agent,priority:2;uniqueIndex:idx_probe_window_key,priority:2" json:"target"`
	StartedAt time.Time  `gorm:"index:idx_probe_window_agent,priority:3;uniqueIndex:idx_probe_window_key,priority:3" json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt"`
	LastError string     `json:"lastError"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// BeforeCreate GORM hook
func (p *ProbeWindow) BeforeCreate(tx *gorm.DB) error {
	if p.ID == "" {
		p.ID = uuid.New().String()
	}
	return nil
}

// UpsertProbeTargets batch-upserts target snapshots (overwrites the same agent+target).
func (d *DB) UpsertProbeTargets(agentID string, rows []ProbeTargetSnapshot) error {
	if len(rows) == 0 {
		return nil
	}
	now := time.Now()
	for i := range rows {
		rows[i].AgentID = agentID
		rows[i].UpdatedAt = now
	}
	return d.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "agent_id"}, {Name: "target"}},
		DoUpdates: clause.AssignmentColumns([]string{"state", "since", "last_checked", "last_error", "updated_at"}),
	}).Create(&rows).Error
}

// UpsertProbeWindows batch-upserts fault windows (overwrites the same agent+target+started_at;
// repeated reports are idempotent; window-close reports refresh ended_at).
func (d *DB) UpsertProbeWindows(agentID string, rows []ProbeWindow) error {
	if len(rows) == 0 {
		return nil
	}
	now := time.Now()
	for i := range rows {
		rows[i].AgentID = agentID
		rows[i].UpdatedAt = now
	}
	return d.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "agent_id"}, {Name: "target"}, {Name: "started_at"}},
		DoUpdates: clause.AssignmentColumns([]string{"ended_at", "last_error", "updated_at"}),
	}).Create(&rows).Error
}

// ListProbeTargets lists all target snapshots (for panel queries, with stable agent/target ordering).
func (d *DB) ListProbeTargets() ([]*ProbeTargetSnapshot, error) {
	var rows []*ProbeTargetSnapshot
	err := d.db.Order("agent_id, target").Find(&rows).Error
	return rows, err
}

// ListProbeWindows queries fault windows: optional agent/target filters, started_at descending.
func (d *DB) ListProbeWindows(agentID, target string, limit int) ([]*ProbeWindow, error) {
	if limit <= 0 {
		limit = 50
	}
	q := d.db.Model(&ProbeWindow{})
	if agentID != "" {
		q = q.Where("agent_id = ?", agentID)
	}
	if target != "" {
		q = q.Where("target = ?", target)
	}
	var rows []*ProbeWindow
	err := q.Order("started_at DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// DeleteProbeWindowsOlderThan clears windows outside the retention period (same D10 cadence as ProbeResult).
func (d *DB) DeleteProbeWindowsOlderThan(cutoff time.Time) (int64, error) {
	res := d.db.Where("started_at < ?", cutoff).Delete(&ProbeWindow{})
	return res.RowsAffected, res.Error
}

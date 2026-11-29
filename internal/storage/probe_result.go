package storage

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ProbeResult probe history record (see docs/guide/probe-enhance-design.md M2 / D7)
//
// One row per target per probe round; heartbeat rows keep the most recent N by (resource_type, resource_id).
// name is kept redundantly so history remains readable after a service is deleted.
type ProbeResult struct {
	ID           string    `gorm:"primaryKey" json:"id"`
	ResourceType string    `gorm:"index:idx_probe_target,priority:1" json:"resourceType"`
	ResourceID   string    `gorm:"index:idx_probe_target,priority:2" json:"resourceId"`
	Name         string    `json:"name"`
	Status       string    `gorm:"index" json:"status"` // up, down, degraded
	LatencyMs    int       `json:"latencyMs"`
	Message      string    `json:"message"`
	CheckedAt    time.Time `gorm:"index:idx_probe_target,priority:3" json:"checkedAt"`
}

// BeforeCreate GORM hook
func (p *ProbeResult) BeforeCreate(tx *gorm.DB) error {
	if p.ID == "" {
		p.ID = uuid.New().String()
	}
	return nil
}

// CreateProbeResults batch-writes the results of one probe round
func (d *DB) CreateProbeResults(results []*ProbeResult) error {
	if len(results) == 0 {
		return nil
	}
	return d.db.Create(&results).Error
}

// ListProbeResults returns the most recent limit history rows for a target (checked_at descending)
func (d *DB) ListProbeResults(resourceType, resourceID string, limit int) ([]*ProbeResult, error) {
	if limit <= 0 {
		limit = 50
	}
	var results []*ProbeResult
	err := d.db.Where("resource_type = ? AND resource_id = ?", resourceType, resourceID).
		Order("checked_at DESC").Limit(limit).Find(&results).Error
	return results, err
}

// DeleteProbeResultsOlderThan clears history older than the retention period (D10: 30 days, once every 24h)
func (d *DB) DeleteProbeResultsOlderThan(cutoff time.Time) (int64, error) {
	res := d.db.Where("checked_at < ?", cutoff).Delete(&ProbeResult{})
	return res.RowsAffected, res.Error
}

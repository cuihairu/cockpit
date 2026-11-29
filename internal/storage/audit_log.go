package storage

import (
	"time"

	"gorm.io/gorm"
)

// AuditLog audit log
type AuditLog struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	UserID     string    `gorm:"index;size:50" json:"user_id"`
	Username   string    `gorm:"size:100;index" json:"username"`
	Action     string    `gorm:"size:50;index" json:"action"`    // login, logout, create, update, delete, view
	Resource   string    `gorm:"size:100;index" json:"resource"` // user, agent, domain, certificate, service, etc.
	ResourceID string    `gorm:"size:100" json:"resource_id"`    // resource ID
	Details    string    `gorm:"type:text" json:"details"`       // detailed information in JSON format
	IP         string    `gorm:"size:50" json:"ip"`
	UserAgent  string    `gorm:"size:500" json:"user_agent"`
	Status     string    `gorm:"size:20;index" json:"status"` // success, failure
	CreatedAt  time.Time `gorm:"index" json:"created_at"`
}

// TableName specifies the table name
func (AuditLog) TableName() string {
	return "audit_logs"
}

// CreateAuditLog creates an audit log entry
func (d *DB) CreateAuditLog(log *AuditLog) error {
	return d.db.Create(log).Error
}

// auditLogFind injection point: in production this is gorm Find; Count and Find run consecutively,
// and a db-layer error alone cannot trigger the Find failure branch in isolation, so tests cover it via this injection.
var auditLogFind = func(q *gorm.DB, dest interface{}) error {
	return q.Find(dest).Error
}

// GetAuditLogs retrieves a list of audit log entries
func (d *DB) GetAuditLogs(offset, limit int, filters map[string]interface{}) ([]AuditLog, int64, error) {
	var logs []AuditLog
	var total int64

	query := d.db.Model(&AuditLog{})

	// apply filters
	if action, ok := filters["action"]; ok {
		query = query.Where("action = ?", action)
	}
	if resource, ok := filters["resource"]; ok {
		query = query.Where("resource = ?", resource)
	}
	if username, ok := filters["username"]; ok {
		query = query.Where("username LIKE ?", "%"+username.(string)+"%")
	}
	if status, ok := filters["status"]; ok {
		query = query.Where("status = ?", status)
	}
	if startTime, ok := filters["start_time"]; ok {
		query = query.Where("created_at >= ?", startTime)
	}
	if endTime, ok := filters["end_time"]; ok {
		query = query.Where("created_at <= ?", endTime)
	}

	// count
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	// paginated query, in descending time order
	if err := auditLogFind(query.Order("created_at DESC").Offset(offset).Limit(limit), &logs); err != nil {
		return nil, 0, err
	}

	return logs, total, nil
}

// GetAuditLogByID retrieves a single audit log entry
func (d *DB) GetAuditLogByID(id uint) (*AuditLog, error) {
	var log AuditLog
	err := d.db.First(&log, id).Error
	if err != nil {
		return nil, err
	}
	return &log, nil
}

// DeleteAuditLogsBefore deletes logs before the given time (for cleanup)
func (d *DB) DeleteAuditLogsBefore(before time.Time) (int64, error) {
	result := d.db.Where("created_at < ?", before).Delete(&AuditLog{})
	return result.RowsAffected, result.Error
}

// GetAuditLogStats retrieves audit log statistics
func (d *DB) GetAuditLogStats() (map[string]interface{}, error) {
	stats := make(map[string]interface{})

	// query the total count
	var total int64
	if err := d.db.Model(&AuditLog{}).Count(&total).Error; err == nil {
		stats["total_logs"] = total
	}

	// query today's logs
	var todayCount int64
	today := time.Now().Truncate(24 * time.Hour)
	if err := d.db.Model(&AuditLog{}).Where("created_at >= ?", today).Count(&todayCount).Error; err == nil {
		stats["today_logs"] = todayCount
	}

	// query failed logs
	var failedCount int64
	if err := d.db.Model(&AuditLog{}).Where("status = ?", "failure").Count(&failedCount).Error; err == nil {
		stats["failed_logs"] = failedCount
	}

	return stats, nil
}

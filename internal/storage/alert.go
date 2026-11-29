package storage

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Alert alert/notification model
type Alert struct {
	ID           string    `gorm:"primaryKey" json:"id"`
	Type         string    `gorm:"index;not null" json:"type"` // info, warning, error, success
	Title        string    `gorm:"not null" json:"title"`
	Message      string    `gorm:"not null" json:"message"`
	ResourceID   *string   `json:"resource_id,omitempty"`
	ResourceType *string   `json:"resource_type,omitempty"`
	Read         bool      `gorm:"index;default:false" json:"read"`
	CreatedAt    time.Time `json:"created_at"`
}

// BeforeCreate GORM hook
func (a *Alert) BeforeCreate(tx *gorm.DB) error {
	if a.ID == "" {
		a.ID = uuid.New().String()
	}
	return nil
}

// CreateAlert creates an alert
func (d *DB) CreateAlert(alert *Alert) error {
	return d.db.Create(alert).Error
}

// GetAlert gets a single alert
func (d *DB) GetAlert(id string) (*Alert, error) {
	var alert Alert
	err := d.db.First(&alert, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &alert, err
}

// ListAlerts lists alerts
func (d *DB) ListAlerts(limit int) ([]*Alert, error) {
	var alerts []*Alert
	query := d.db.Order("created_at DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	err := query.Find(&alerts).Error
	return alerts, err
}

// ListUnreadAlerts lists unread alerts
func (d *DB) ListUnreadAlerts() ([]*Alert, error) {
	var alerts []*Alert
	err := d.db.Where("read = ?", false).Order("created_at DESC").Find(&alerts).Error
	return alerts, err
}

// MarkAlertAsRead marks an alert as read
func (d *DB) MarkAlertAsRead(id string) error {
	return d.db.Model(&Alert{}).
		Where("id = ?", id).
		Update("read", true).Error
}

// MarkAllAlertsAsRead marks all alerts as read
func (d *DB) MarkAllAlertsAsRead() error {
	return d.db.Model(&Alert{}).
		Where("read = ?", false).
		Update("read", true).Error
}

// DeleteAlert deletes an alert
func (d *DB) DeleteAlert(id string) error {
	return d.db.Delete(&Alert{}, "id = ?", id).Error
}

// DeleteOldAlerts deletes old alerts
func (d *DB) DeleteOldAlerts(olderThan time.Duration) error {
	cutoff := time.Now().Add(-olderThan)
	return d.db.Where("created_at < ?", cutoff).Delete(&Alert{}).Error
}

// CreateSystemAlert creates a system alert
func (d *DB) CreateSystemAlert(alertType, title, message string) error {
	alert := &Alert{
		Type:    alertType,
		Title:   title,
		Message: message,
		Read:    false,
	}
	return d.CreateAlert(alert)
}

// GetUnreadCount gets the number of unread alerts
func (d *DB) GetUnreadCount() (int64, error) {
	var count int64
	err := d.db.Model(&Alert{}).Where("read = ?", false).Count(&count).Error
	return count, err
}

// HasUnreadAlert checks whether an unread alert for the same resource and title already exists (alert deduplication, see
// docs/guide/probe-enhance-design.md M2 / D15). Unread means "not yet known to the user";
// once read, a recurrence of the same issue creates a new alert and notifies again.
func (d *DB) HasUnreadAlert(resourceType, resourceID, title string) (bool, error) {
	var count int64
	q := d.db.Model(&Alert{}).Where("read = ? AND title = ?", false, title)
	if resourceType == "" {
		q = q.Where("resource_type IS NULL OR resource_type = ''")
	} else {
		q = q.Where("resource_type = ?", resourceType)
	}
	if resourceID == "" {
		q = q.Where("resource_id IS NULL OR resource_id = ''")
	} else {
		q = q.Where("resource_id = ?", resourceID)
	}
	err := q.Count(&count).Error
	return count > 0, err
}

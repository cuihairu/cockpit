package storage

import (
	"gorm.io/gorm/clause"
)

// Setting is the generic key-value settings table (server runtime config, e.g. probe intervals).
type Setting struct {
	Key       string `gorm:"primarykey;size:128" json:"key"`
	Value     string `gorm:"size:4096" json:"value"`
	UpdatedAt int64  `json:"updatedAt"`
}

// GetSetting reads a setting value; when absent it returns an empty string and gorm.ErrRecordNotFound.
func (d *DB) GetSetting(key string) (string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	var s Setting
	err := d.db.Where("`key` = ?", key).First(&s).Error
	if err != nil {
		return "", err
	}
	return s.Value, nil
}

// SetSetting writes a setting (upsert).
func (d *DB) SetSetting(key, value string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&Setting{
		Key:   key,
		Value: value,
	}).Error
}

// DeleteSetting deletes a setting; deleting 0 rows for a missing key also returns nil (idempotent).
// Note: gorm's Delete never returns ErrRecordNotFound, so no special case is needed.
func (d *DB) DeleteSetting(key string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.db.Where("`key` = ?", key).Delete(&Setting{}).Error
}

// ListSettingKeys lists setting keys by prefix (used by service health probes to scan config
// per agent, service-health-design.md D3). The `_` in the prefix is a wildcard in LIKE — harmless
// for this prefix (no key in use of the form serviceXhealth.config.*).
func (d *DB) ListSettingKeys(prefix string) ([]string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	var keys []string
	err := d.db.Model(&Setting{}).Where("`key` LIKE ?", prefix+"%").Pluck("`key`", &keys).Error
	return keys, err
}

package storage

import (
	"gorm.io/gorm"
)

// ============ BackupConfig backup configuration ============
//
// Backups run locally on the Agent side (see docs/guide/backup-design.md); this table is the
// scheduling and display data source for the server control plane.

// CreateBackupConfig inserts a backup configuration
func (d *DB) CreateBackupConfig(cfg *BackupConfig) error {
	return d.db.Create(cfg).Error
}

// UpdateBackupConfig updates all fields of a configuration by primary key
func (d *DB) UpdateBackupConfig(cfg *BackupConfig) error {
	return d.db.Save(cfg).Error
}

// GetBackupConfig retrieves a configuration by primary key
func (d *DB) GetBackupConfig(id uint) (*BackupConfig, error) {
	var cfg BackupConfig
	if err := d.db.First(&cfg, id).Error; err != nil {
		return nil, err
	}
	return &cfg, nil
}

// ListBackupConfigs lists all backup configurations
func (d *DB) ListBackupConfigs() ([]*BackupConfig, error) {
	var list []*BackupConfig
	err := d.db.Order("id").Find(&list).Error
	return list, err
}

// DueBackupConfigs returns enabled configurations that are due for scheduling
func (d *DB) DueBackupConfigs(now int64) ([]*BackupConfig, error) {
	var list []*BackupConfig
	err := d.db.Where("enabled = ? AND next_run_at > 0 AND next_run_at <= ? AND last_status <> ?",
		true, now, "running").Find(&list).Error
	return list, err
}

// DeleteBackupConfig deletes a configuration and cascades to its run history
func (d *DB) DeleteBackupConfig(id uint) error {
	return d.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("config_id = ?", id).Delete(&BackupRun{}).Error; err != nil {
			return err
		}
		return tx.Delete(&BackupConfig{}, id).Error
	})
}

// ============ BackupRun run history ============

// CreateBackupRun inserts a running record
func (d *DB) CreateBackupRun(run *BackupRun) error {
	return d.db.Create(run).Error
}

// UpdateBackupRun fills in the final status of a run record
func (d *DB) UpdateBackupRun(run *BackupRun) error {
	return d.db.Save(run).Error
}

// GetBackupRun retrieves a run record by primary key
func (d *DB) GetBackupRun(id uint) (*BackupRun, error) {
	var run BackupRun
	if err := d.db.First(&run, id).Error; err != nil {
		return nil, err
	}
	return &run, nil
}

// ListBackupRuns lists run history, filtered by configuration when configID>0, taking the most recent limit entries in descending order
func (d *DB) ListBackupRuns(configID uint, limit int) ([]*BackupRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := d.db.Order("id DESC").Limit(limit)
	if configID > 0 {
		q = q.Where("config_id = ?", configID)
	}
	var list []*BackupRun
	err := q.Find(&list).Error
	return list, err
}

// RunningBackupRuns queries run records still in the running state (used to mark them failed after a server restart)
func (d *DB) RunningBackupRuns() ([]*BackupRun, error) {
	var list []*BackupRun
	err := d.db.Where("status = ?", "running").Find(&list).Error
	return list, err
}

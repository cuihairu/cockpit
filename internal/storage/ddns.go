package storage

import (
	"time"
)

// DDNSConfig A single DDNS record configuration (see docs/guide/ddns-design.md D5):
// During patrol, the bound agent probes the public IP and compares it
// against the RecordName entry in ZoneName on Cloudflare; create if missing, update if changed.
type DDNSConfig struct {
	ID         uint      `gorm:"primarykey" json:"id"`
	AgentID    string    `gorm:"index;size:64" json:"agentId"`
	ZoneID     string    `gorm:"size:64" json:"zoneId"`
	ZoneName   string    `gorm:"size:255" json:"zoneName"`
	RecordName string    `gorm:"size:255" json:"recordName"` // Full record name, e.g. home.example.com
	Type       string    `gorm:"size:8" json:"type"`         // A / AAAA
	Enabled    bool      `json:"enabled"`
	LastIP     string    `gorm:"size:64" json:"lastIP"`     // IP last synced to DNS
	LastStatus string    `gorm:"size:16" json:"lastStatus"` // never / ok / failed
	LastError  string    `gorm:"size:512" json:"lastError"` // Reason when failed
	CheckedAt  int64     `json:"checkedAt"`                 // Unix seconds of the last check, 0 = never
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// CreateDDNSConfig creates a new DDNS configuration
func (d *DB) CreateDDNSConfig(cfg *DDNSConfig) error {
	return d.db.Create(cfg).Error
}

// UpdateDDNSConfig updates all config fields by primary key
func (d *DB) UpdateDDNSConfig(cfg *DDNSConfig) error {
	return d.db.Save(cfg).Error
}

// GetDDNSConfig fetches the config by primary key
func (d *DB) GetDDNSConfig(id uint) (*DDNSConfig, error) {
	var cfg DDNSConfig
	if err := d.db.First(&cfg, id).Error; err != nil {
		return nil, err
	}
	return &cfg, nil
}

// ListDDNSConfigs lists all DDNS configs (in creation order)
func (d *DB) ListDDNSConfigs() ([]*DDNSConfig, error) {
	var list []*DDNSConfig
	if err := d.db.Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// DeleteDDNSConfig deletes the config by primary key
func (d *DB) DeleteDDNSConfig(id uint) error {
	return d.db.Delete(&DDNSConfig{}, id).Error
}

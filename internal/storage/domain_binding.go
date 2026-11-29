package storage

import (
	"time"

	"gorm.io/gorm"
)

// DomainBinding Service domain binding (see docs/guide/domain-binding-design.md D1/D2):
// The single source of truth for "domain -> target service on an agent". On apply, the three
// auto switches act independently: autoDNS creates the A record, autoProxy deploys the
// reverse-proxy site, autoCert adds the domain to certificate monitoring (inventory Domain).
type DomainBinding struct {
	ID        uint   `gorm:"primarykey" json:"id"`
	Domain    string `gorm:"uniqueIndex;size:255" json:"domain"` // blog.example.com
	AgentID   string `gorm:"index;size:64" json:"agentId"`
	Target    string `gorm:"size:255" json:"target"` // host:port or docker://service-name
	Enabled   bool   `json:"enabled"`
	AutoDNS   bool   `json:"autoDns"`
	AutoProxy bool   `json:"autoProxy"`
	AutoCert  bool   `json:"autoCert"`
	// Snapshot of the most recent apply result (shown on the list page, for troubleshooting; drift checking is computed separately)
	LastApplyStatus string    `gorm:"size:16" json:"lastApplyStatus"` // never / ok / failed
	LastError       string    `gorm:"size:512" json:"lastError"`
	AppliedAt       int64     `json:"appliedAt"` // Unix seconds, 0 = never
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// ListDomainBindings lists all bindings (ordered by domain)
func (d *DB) ListDomainBindings() ([]*DomainBinding, error) {
	var list []*DomainBinding
	if err := d.db.Order("domain").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// ListDomainBindingsByAgent lists bindings for an agent (data source for the agent-side domain list)
func (d *DB) ListDomainBindingsByAgent(agentID string) ([]*DomainBinding, error) {
	var list []*DomainBinding
	if err := d.db.Where("agent_id = ?", agentID).Order("domain").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// GetDomainBinding fetches a binding by domain (domain is unique)
func (d *DB) GetDomainBinding(domain string) (*DomainBinding, error) {
	var b DomainBinding
	if err := d.db.Where("domain = ?", domain).First(&b).Error; err != nil {
		return nil, err
	}
	return &b, nil
}

// GetDomainBindingByAgentTarget fetches a binding by agent+target (for resolving probe references,
// see domain-binding-design.md D7). Targets may take the docker:// form (with slashes):
// callers split the agentID at the first slash and pass the whole string. Returns ErrNotFound on a miss.
func (d *DB) GetDomainBindingByAgentTarget(agentID, target string) (*DomainBinding, error) {
	var b DomainBinding
	err := d.db.Where("agent_id = ? AND target = ?", agentID, target).First(&b).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &b, nil
}

// SaveDomainBinding registers/updates a binding (POST semantics, upsert on the unique domain key)
func (d *DB) SaveDomainBinding(b *DomainBinding) error {
	existing, err := d.GetDomainBinding(b.Domain)
	if err != nil {
		return d.db.Create(b).Error
	}
	b.ID = existing.ID
	// Preserve the last apply snapshot: registration/update does not change historical apply state
	b.LastApplyStatus = existing.LastApplyStatus
	b.LastError = existing.LastError
	b.AppliedAt = existing.AppliedAt
	return d.db.Save(b).Error
}

// UpdateDomainBindingApply writes back the apply result snapshot
func (d *DB) UpdateDomainBindingApply(domain, status, lastErr string, appliedAt int64) error {
	return d.db.Model(&DomainBinding{}).Where("domain = ?", domain).
		Updates(map[string]interface{}{
			"last_apply_status": status,
			"last_error":        lastErr,
			"applied_at":        appliedAt,
		}).Error
}

// DeleteDomainBinding removes the registration (D8: does not touch already-deployed DNS/sites/monitoring items)
func (d *DB) DeleteDomainBinding(domain string) error {
	return d.db.Where("domain = ?", domain).Delete(&DomainBinding{}).Error
}

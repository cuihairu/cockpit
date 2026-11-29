package storage

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// Agent upgrade and rollback (P0 Agent part four, see docs/design/agent-upgrade-rollback.md).
// The control plane only handles artifact registration/validation, the per-agent explicit upgrade intent state machine, health checks, and rollback success
// condition determination; OS-level replacement of the agent binary requires acceptance on real machines (design §2 honestly deferred, this part does not push packages).

// AgentUpgradeStatus upgrade intent states (design §3.2 state machine).
const (
	UpgradeStatusPlanned    = "planned"     // intent created, artifact validation passed, pending deployment
	UpgradeStatusDeploying  = "deploying"   // armed, waiting for agent redeployment (replacement is external/on real machines)
	UpgradeStatusVerifying  = "verifying"   // observed the agent reporting the target version, health window timer running
	UpgradeStatusSucceeded  = "succeeded"   // stable at the target version within the health window
	UpgradeStatusRolledBack = "rolled_back" // rollback succeeded: agent back on the original version
	UpgradeStatusFailed     = "failed"      // window expired/anomaly, manual intervention required
)

// TerminalUpgradeStatus set of terminal states (no further transitions).
func TerminalUpgradeStatus(s string) bool {
	return s == UpgradeStatusSucceeded || s == UpgradeStatusRolledBack || s == UpgradeStatusFailed
}

// AgentArtifact upgrade artifact registration (design §3.1 upgrade artifact validation).
// Upserts by version+arch+os (idempotent); sha256 and content consistency are validated at the API layer.
type AgentArtifact struct {
	ID      string `gorm:"primaryKey" json:"id"`
	Version string `gorm:"uniqueIndex:idx_artifact_vao" json:"version"`
	Arch    string `gorm:"uniqueIndex:idx_artifact_vao" json:"arch"`
	OS      string `gorm:"uniqueIndex:idx_artifact_vao" json:"os"`
	Size    int64  `json:"size"`
	SHA256  string `gorm:"index" json:"sha256"`
	// MinVersion lowest upgradable starting point (semver-lite); empty = unlimited (any version can upgrade to this artifact)
	MinVersion string    `json:"minVersion"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// AgentUpgrade per-agent explicit upgrade intent (design §3.2; not bulk, single agent only).
// RequiredCaps is the capability contract the agent must still declare after upgrade (empty = no validation); validation failure
// is one of the rollback conditions (design §3.3).
type AgentUpgrade struct {
	ID           string     `gorm:"primaryKey" json:"id"`
	AgentID      string     `gorm:"index" json:"agentId"`
	FromVersion  string     `json:"fromVersion"`
	ToVersion    string     `json:"toVersion"`
	ArtifactID   string     `json:"artifactId"`
	Status       string     `gorm:"index;default:planned" json:"status"`
	Reason       string     `json:"reason,omitempty"`
	Operator     string     `json:"operator"`
	RequiredCaps []string   `gorm:"serializer:json" json:"requiredCapabilities,omitempty"`
	DeployedAt   *time.Time `json:"deployedAt,omitempty"`
	VerifiedAt   *time.Time `json:"verifiedAt,omitempty"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
}

// SaveArtifact registers an artifact (upserts by version+arch+os, idempotent).
// When a registration for the same platform already exists, its primary key is retained (overwriting content instead of creating a new row);
// the random id supplied by the caller is ignored here — otherwise repeated uploads for the same platform would hit the unique constraint.
func (d *DB) SaveArtifact(a *AgentArtifact) error {
	if existing, err := d.GetArtifact(a.Version, a.Arch, a.OS); err == nil && existing != nil {
		a.ID = existing.ID
		if a.CreatedAt.IsZero() {
			a.CreatedAt = existing.CreatedAt
		}
	}
	return d.db.Save(a).Error
}

// GetArtifact looks up an artifact by version+arch+os; returns (nil, nil) if not found.
func (d *DB) GetArtifact(version, arch, osName string) (*AgentArtifact, error) {
	var a AgentArtifact
	err := d.db.Where("version = ? AND arch = ? AND os = ?", version, arch, osName).
		First(&a).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &a, nil
}

// ListArtifacts lists all artifacts (newest first).
func (d *DB) ListArtifacts() ([]AgentArtifact, error) {
	var out []AgentArtifact
	err := d.db.Order("created_at desc").Find(&out).Error
	return out, err
}

// CreateUpgrade creates a new upgrade intent.
func (d *DB) CreateUpgrade(u *AgentUpgrade) error {
	return d.db.Create(u).Error
}

// GetUpgrade looks up an intent by id; returns (nil, nil) if not found.
func (d *DB) GetUpgrade(id string) (*AgentUpgrade, error) {
	var u AgentUpgrade
	err := d.db.Where("id = ?", id).First(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &u, nil
}

// ListUpgrades lists intents (agentID empty = all; newest first, limit<=0 uses 50).
func (d *DB) ListUpgrades(agentID string, limit int) ([]AgentUpgrade, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []AgentUpgrade
	q := d.db
	if agentID != "" {
		q = q.Where("agent_id = ?", agentID)
	}
	err := q.Order("created_at desc").Limit(limit).Find(&out).Error
	return out, err
}

// ListActiveUpgrades lists non-terminal intents (used by the patrol loop to advance them).
func (d *DB) ListActiveUpgrades() ([]AgentUpgrade, error) {
	var out []AgentUpgrade
	err := d.db.Where("status NOT IN ?",
		[]string{UpgradeStatusSucceeded, UpgradeStatusRolledBack, UpgradeStatusFailed}).
		Order("created_at asc").Find(&out).Error
	return out, err
}

// AdvanceUpgrade conditional transition: flips to toStatus only while still at fromStatus.
// Returns RowsAffected (0 = not advanced, meaning it was already advanced by a concurrent/other loop).
func (d *DB) AdvanceUpgrade(id, fromStatus, toStatus, reason string, now time.Time) (int64, error) {
	updates := map[string]interface{}{
		"status":     toStatus,
		"reason":     reason,
		"updated_at": now,
	}
	switch toStatus {
	case UpgradeStatusDeploying:
		updates["deployed_at"] = now
	case UpgradeStatusVerifying:
		updates["verified_at"] = now
	case UpgradeStatusSucceeded, UpgradeStatusRolledBack, UpgradeStatusFailed:
		updates["finished_at"] = now
	}
	res := d.db.Model(&AgentUpgrade{}).Where("id = ? AND status = ?", id, fromStatus).
		Updates(updates)
	return res.RowsAffected, res.Error
}

package storage

import (
	"time"

	"gorm.io/gorm"
)

// AcmeDeployTarget ACME certificate deployment target (D14 multi-target extension, D-2026-10-12-3):
// one certificate can be pushed to multiple gateway agents (primary gateway + backup gateway scenario),
// one (certificate, agent) binding per row, with deployment status tracked per row. The five columns in the
// AcmeCert row from the single-target era were migrated into this table once by backfillAcmeDeployTargets and
// then deprecated (the columns are kept only for rollback safety, reads and writes no longer go through them).
type AcmeDeployTarget struct {
	ID              uint   `gorm:"primarykey" json:"id"`
	CertID          uint   `gorm:"index;uniqueIndex:idx_acme_deploy_target" json:"certId"`
	AgentID         string `gorm:"size:100;uniqueIndex:idx_acme_deploy_target" json:"agentId"`
	CertPath        string `gorm:"size:255" json:"certPath"`
	KeyPath         string `gorm:"size:255" json:"keyPath"`
	LastDeployAt    int64  `json:"lastDeployAt"`                    // last deployment attempt (including failures) in Unix seconds, 0 = never
	LastDeployError string `gorm:"size:512" json:"lastDeployError"` // empty = the last deployment succeeded

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ListAcmeDeployTargets lists a certificate's deployment targets in ascending ID order
func (d *DB) ListAcmeDeployTargets(certID uint) ([]AcmeDeployTarget, error) {
	var list []AcmeDeployTarget
	if err := d.db.Where("cert_id = ?", certID).Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// ReplaceAcmeDeployTargets replaces a certificate's deployment targets wholesale (delete-then-insert
// inside a transaction; binding edit semantics: the array in the request is the full set). Deployment
// status is reset per row — a rebinding is treated as a new target rather than a continuation of the old state.
func (d *DB) ReplaceAcmeDeployTargets(certID uint, targets []AcmeDeployTarget) error {
	return d.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("cert_id = ?", certID).Delete(&AcmeDeployTarget{}).Error; err != nil {
			return err
		}
		for i := range targets {
			t := targets[i]
			t.ID = 0
			t.CertID = certID
			t.LastDeployAt = 0
			t.LastDeployError = ""
			if err := tx.Create(&t).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateAcmeDeployTargetStatus writes back the deployment status of a single target (empty errMsg = success)
func (d *DB) UpdateAcmeDeployTargetStatus(id uint, at int64, errMsg string) error {
	return d.db.Model(&AcmeDeployTarget{}).Where("id = ?", id).Updates(map[string]interface{}{
		"last_deploy_at":    at,
		"last_deploy_error": errMsg,
	}).Error
}

// DeleteAcmeDeployTargets cleans up a certificate's deployment targets when the certificate is deleted
func (d *DB) DeleteAcmeDeployTargets(certID uint) error {
	return d.db.Where("cert_id = ?", certID).Delete(&AcmeDeployTarget{}).Error
}

// backfillAcmeDeployTargets one-shot migration from single target to multi-target: certificates with a non-empty
// DeployAgentID and no target rows of their own get one row migrated into the table and the five per-row columns
// cleared. Idempotent: the columns are already cleared after migration, so a second startup hits zero rows.
func backfillAcmeDeployTargets(d *DB) error {
	var certs []*AcmeCert
	if err := d.db.Where("deploy_agent_id <> ''").Order("id").Find(&certs).Error; err != nil {
		return err
	}
	for _, c := range certs {
		var n int64
		if err := d.db.Model(&AcmeDeployTarget{}).Where("cert_id = ?", c.ID).Count(&n).Error; err != nil {
			return err
		}
		if n == 0 {
			t := AcmeDeployTarget{
				CertID:          c.ID,
				AgentID:         c.DeployAgentID,
				CertPath:        c.DeployCertPath,
				KeyPath:         c.DeployKeyPath,
				LastDeployAt:    c.LastDeployAt,
				LastDeployError: c.LastDeployError,
			}
			if err := d.db.Create(&t).Error; err != nil {
				return err
			}
		}
		// the five per-row columns are zeroed (columns kept, reads and writes no longer go through them; repeat startups with n>0 also zeroed as a fallback)
		if err := d.db.Model(c).Select("deploy_agent_id", "deploy_cert_path", "deploy_key_path", "last_deploy_at", "last_deploy_error").Updates(map[string]interface{}{
			"deploy_agent_id":   "",
			"deploy_cert_path":  "",
			"deploy_key_path":   "",
			"last_deploy_at":    0,
			"last_deploy_error": "",
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

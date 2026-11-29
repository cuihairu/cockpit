package storage

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// AcmeAccount ACME account (single-row table, ID=1; design in docs/guide/acme-design.md D5).
// PrivateKeyPEM is only stored in the database; the API layer strips it before responding (D9).
type AcmeAccount struct {
	ID              uint      `gorm:"primarykey" json:"id"`
	Email           string    `gorm:"size:255" json:"email"`
	PrivateKeyPEM   string    `gorm:"size:4096;serializer:acmeprivkey" json:"-"` // encrypted at rest (vault-design.md V6 wave 2)
	RegistrationURI string    `gorm:"size:512" json:"registrationURI"`
	CADirectory     string    `gorm:"size:64" json:"caDirectory"` // directory used when the account was registered (staging/production accounts are not interchangeable)
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// AcmeCert one certificate issuance configuration together with its latest artifacts. The three PEM fields are
// persisted in the database and stripped by the API layer when responding (D9) — PEM only goes out through the download endpoint.
type AcmeCert struct {
	ID              uint      `gorm:"primarykey" json:"id"`
	Domains         []string  `gorm:"serializer:json" json:"domains"` // the first entry is primary
	PrimaryDomain   string    `gorm:"index;size:255" json:"primaryDomain"`
	CADirectory     string    `gorm:"size:32" json:"caDirectory"` // staging / production
	Status          string    `gorm:"size:16" json:"status"`      // pending / issued / failed
	CertificatePEM  string    `gorm:"size:16384" json:"-"`
	IssuerPEM       string    `gorm:"size:8192" json:"-"`
	PrivateKeyPEM   string    `gorm:"size:8192;serializer:acmeprivkey" json:"-"` // encrypted at rest (vault-design.md V6 wave 2)
	ExpiresAt       time.Time `gorm:"index" json:"expiresAt"`
	RenewBeforeDays int       `gorm:"default:30" json:"renewBeforeDays"` // 7~90
	AutoRenew       bool      `json:"autoRenew"`
	LastRenewAt     int64     `json:"lastRenewAt"`               // last issuance attempt (including failures) in Unix seconds, 0 = never — basis for inspection failure throttling (D8)
	LastStatus      string    `gorm:"size:16" json:"lastStatus"` // never / ok / failed
	LastError       string    `gorm:"size:512" json:"lastError"`
	CheckedAt       int64     `json:"checkedAt"` // last time an inspection saw it, 0 = never

	// Legacy deployment target columns (D14 single-target era, deprecated): multi-target migration moved
	// them to the AcmeDeployTarget table (D-2026-10-12-3), cleared after a one-time migration at startup;
	// the columns are kept only for rollback safety, reads and writes no longer go through them
	DeployAgentID   string `gorm:"size:100;index" json:"-"`
	DeployCertPath  string `gorm:"size:255" json:"-"`
	DeployKeyPath   string `gorm:"size:255" json:"-"`
	LastDeployAt    int64  `json:"-"`
	LastDeployError string `gorm:"size:512" json:"-"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

var ErrAcmeAccountNotFound = errors.New("acme account not found")

// GetAcmeAccount reads the account (single row); returns ErrAcmeAccountNotFound if none exists
func (d *DB) GetAcmeAccount() (*AcmeAccount, error) {
	var acc AcmeAccount
	err := d.db.First(&acc, 1).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrAcmeAccountNotFound
	}
	if err != nil {
		return nil, err
	}
	return &acc, nil
}

// SaveAcmeAccount idempotently writes the account (fixed ID=1; overwrites if it exists — email change / re-registration scenarios)
func (d *DB) SaveAcmeAccount(acc *AcmeAccount) error {
	acc.ID = 1
	return d.db.Save(acc).Error
}

// UpdateAcmeAccountEmail only changes the email (must be synced to the CA if the account is already registered, see the api layer)
func (d *DB) UpdateAcmeAccountEmail(email string) error {
	acc, err := d.GetAcmeAccount()
	if err != nil {
		return err
	}
	acc.Email = email
	return d.db.Save(acc).Error
}

// DeleteAcmeAccount clears the account (the next issuance re-registers)
func (d *DB) DeleteAcmeAccount() error {
	return d.db.Delete(&AcmeAccount{}, 1).Error
}

// CreateAcmeCert
func (d *DB) CreateAcmeCert(cert *AcmeCert) error {
	if cert.PrimaryDomain == "" && len(cert.Domains) > 0 {
		cert.PrimaryDomain = cert.Domains[0]
	}
	return d.db.Create(cert).Error
}

// UpdateAcmeCert
func (d *DB) UpdateAcmeCert(cert *AcmeCert) error {
	if cert.PrimaryDomain == "" && len(cert.Domains) > 0 {
		cert.PrimaryDomain = cert.Domains[0]
	}
	return d.db.Save(cert).Error
}

// GetAcmeCert
func (d *DB) GetAcmeCert(id uint) (*AcmeCert, error) {
	var cert AcmeCert
	if err := d.db.First(&cert, id).Error; err != nil {
		return nil, err
	}
	return &cert, nil
}

// ListAcmeCerts lists certificates in ascending ID order
func (d *DB) ListAcmeCerts() ([]*AcmeCert, error) {
	var list []*AcmeCert
	if err := d.db.Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// DeleteAcmeCert only deletes the local record and does not revoke with the CA (D9); deployment targets are deleted along with it
func (d *DB) DeleteAcmeCert(id uint) error {
	return d.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("cert_id = ?", id).Delete(&AcmeDeployTarget{}).Error; err != nil {
			return err
		}
		return tx.Delete(&AcmeCert{}, id).Error
	})
}

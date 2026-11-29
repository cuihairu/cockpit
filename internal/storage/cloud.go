package storage

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/cuihairu/cockpit/internal/cloud"

	"gorm.io/gorm"
)

// Persistence layer for cloud accounts and cloud instances (part 2: docs/design/cloud-provider.md §5/§6).
// Credential red line: only vault references in `${VAR}` form are stored in the table; plaintext never
// reaches the database or logs; resolution happens at runtime (ResolveCloudCredentialRef), unset values fail closed.

// cloudCredentialRefRe is the only legal form of a credential reference: the whole string is `${VAR_NAME}`. Mid-string
// splicing and leading/trailing characters are rejected outright — any character outside the reference could hide plaintext.
var cloudCredentialRefRe = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// ValidateCloudCredentialRef validates the reference form. Both empty strings and illegal forms are rejected:
// an account without credentials is a configuration error and must not pass silently.
func ValidateCloudCredentialRef(ref string) error {
	if !cloudCredentialRefRe.MatchString(ref) {
		return fmt.Errorf("credential ref must be exactly ${VAR_NAME}, got %d chars", len(ref))
	}
	return nil
}

// ResolveCloudCredentialRef resolves a `${VAR}` reference to the credential value (via environment
// variables, the same discipline as the PERSONA_CONNECT_TOKEN vault injection surface). Reports an error
// when the variable is unset, rather than returning an empty string and letting it through silently.
func ResolveCloudCredentialRef(ref string) (string, error) {
	m := cloudCredentialRefRe.FindStringSubmatch(ref)
	if m == nil {
		return "", fmt.Errorf("invalid credential ref form")
	}
	v := os.Getenv(m[1])
	if v == "" {
		return "", fmt.Errorf("credential env %s not set", m[1])
	}
	return v, nil
}

// CloudAccount cloud account (table cloud_accounts).
type CloudAccount struct {
	ID            string    `gorm:"primaryKey;size:32" json:"id"`
	Vendor        string    `gorm:"size:32;uniqueIndex:idx_cloud_acct_vendor_alias" json:"vendor"`
	Alias         string    `gorm:"size:64;uniqueIndex:idx_cloud_acct_vendor_alias" json:"alias"`
	CredentialRef string    `gorm:"size:128" json:"credentialRef"`   // only a ${VAR} reference, guarded by ValidateCloudCredentialRef
	Region        string    `gorm:"size:64" json:"region,omitempty"` // default region for adapter queries/creation (cloud APIs query at region level)
	Scopes        []string  `gorm:"serializer:json" json:"scopes"`
	Enabled       bool      `json:"enabled"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// CloudAccountInput input parameters for writing an account.
type CloudAccountInput struct {
	Vendor        string
	Alias         string
	CredentialRef string
	Region        string
	Scopes        []string
	Enabled       bool
}

// CloudInstance cloud instance (table cloud_instances; the persisted form of the domain model
// internal/cloud.Instance, without touching the existing ComputeInstance).
type CloudInstance struct {
	ID               string    `gorm:"primaryKey;size:32" json:"id"`
	AccountID        string    `gorm:"size:32;uniqueIndex:idx_cloud_inst_acct_native" json:"accountId"`
	NativeID         string    `gorm:"size:128;uniqueIndex:idx_cloud_inst_acct_native" json:"nativeId"`
	Name             string    `gorm:"size:128" json:"name"`
	Region           string    `gorm:"size:64" json:"region"`
	Zone             string    `gorm:"size:64" json:"zone,omitempty"`
	Spec             string    `gorm:"size:64" json:"spec,omitempty"`
	Status           string    `gorm:"size:32" json:"status"`
	BillingMode      string    `gorm:"size:32" json:"billingMode"`
	BillingContinues bool      `json:"billingContinues"` // resource status != billing status, an explicit field with no inference
	RawVendorStatus  string    `gorm:"size:128" json:"rawVendorStatus,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

// CloudInstanceInput input parameters for writing an instance.
type CloudInstanceInput struct {
	AccountID        string
	NativeID         string
	Name             string
	Region           string
	Zone             string
	Spec             string
	Status           string
	BillingMode      string
	BillingContinues bool
	RawVendorStatus  string
}

// CloudOperationRecord persisted cloud operation (table cloud_operations; the persisted form of the
// domain model internal/cloud.Operation). Keeping cloud operations only in process memory would lose
// accepted operations after a service restart (audit finding :273); they are stored in the database so that
// creations/releases still executing in the cloud can be tracked after a restart.
type CloudOperationRecord struct {
	ID              string    `gorm:"primaryKey;size:64" json:"id"`
	AccountID       string    `gorm:"size:32;index:idx_cloud_op_acct_id" json:"accountId"`
	Kind            string    `gorm:"size:16" json:"kind"`
	NativeID        string    `gorm:"size:128" json:"nativeId,omitempty"`
	VendorRequestID string    `gorm:"size:128" json:"vendorRequestId"`
	Status          string    `gorm:"size:16" json:"status"`
	Error           string    `gorm:"size:512" json:"error,omitempty"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// Composite unique index: operation IDs are unique within the same account, the same operation ID is allowed across different accounts.
func (CloudOperationRecord) TableName() string { return "cloud_operations" }

// CloudOperationInput input parameters for writing an operation.
type CloudOperationInput struct {
	AccountID       string
	Kind            string
	NativeID        string
	VendorRequestID string
	Status          string
	Error           string
	UpdatedAt       time.Time
}

// UpsertCloudOperation saves/updates a cloud operation (same account + operation ID counts as an update).
func (d *DB) UpsertCloudOperation(in *CloudOperationInput) error {
	if in.AccountID == "" || in.Kind == "" || in.VendorRequestID == "" {
		return errors.New("account_id, kind and vendor_request_id required")
	}
	rec := CloudOperationRecord{
		ID:        cloud.OperationID(in.Kind, in.VendorRequestID),
		AccountID: in.AccountID, Kind: in.Kind, NativeID: in.NativeID,
		VendorRequestID: in.VendorRequestID, Status: in.Status, Error: in.Error,
		UpdatedAt: in.UpdatedAt,
	}
	return d.db.Save(&rec).Error
}

// ListCloudOperations returns all operations under an account (hard-filtered by account, never across accounts).
func (d *DB) ListCloudOperations(accountID string) ([]CloudOperationRecord, error) {
	var out []CloudOperationRecord
	err := d.db.Where("account_id = ?", accountID).Order("updated_at").Find(&out).Error
	return out, err
}

// GetCloudOperation fetches a single operation by account + operation ID; returns ErrNotFound if absent.
func (d *DB) GetCloudOperation(accountID, operationID string) (CloudOperationRecord, error) {
	var out CloudOperationRecord
	err := d.db.Where("account_id = ? AND id = ?", accountID, operationID).First(&out).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return out, ErrNotFound
	}
	return out, err
}

// UpsertCloudAccount saves/updates a cloud account (same vendor + alias counts as an update).
func (d *DB) UpsertCloudAccount(in *CloudAccountInput) error {
	if in.Vendor == "" || in.Alias == "" {
		return errors.New("vendor and alias required")
	}
	if err := ValidateCloudCredentialRef(in.CredentialRef); err != nil {
		return err
	}

	var existing CloudAccount
	err := d.db.Where("vendor = ? AND alias = ?", in.Vendor, in.Alias).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		id, err := newRemoteCredentialID()
		if err != nil {
			return err
		}
		rec := CloudAccount{
			ID: id, Vendor: in.Vendor, Alias: in.Alias,
			CredentialRef: in.CredentialRef, Scopes: in.Scopes,
			Region: in.Region, Enabled: true, // new accounts default to enabled; updates go through in.Enabled
		}
		return d.db.Create(&rec).Error
	}
	if err != nil {
		return err
	}
	updates := map[string]interface{}{
		"credential_ref": in.CredentialRef,
		"region":         in.Region,
		"scopes":         in.Scopes,
		"enabled":        in.Enabled,
	}
	return d.db.Model(&existing).Updates(updates).Error
}

// GetCloudAccount fetches a single account by ID; returns ErrNotFound if absent.
func (d *DB) GetCloudAccount(id string) (CloudAccount, error) {
	var out CloudAccount
	err := d.db.First(&out, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return out, ErrNotFound
	}
	return out, err
}

// ListCloudAccounts returns all cloud accounts.
func (d *DB) ListCloudAccounts() ([]CloudAccount, error) {
	var out []CloudAccount
	err := d.db.Order("created_at").Find(&out).Error
	return out, err
}

// DeleteCloudAccount deletes a cloud account; returns ErrNotFound if it does not exist.
func (d *DB) DeleteCloudAccount(id string) error {
	return d.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("account_id = ?", id).Delete(&CloudInstance{}).Error; err != nil {
			return err
		}
		res := tx.Delete(&CloudAccount{}, "id = ?", id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// UpsertCloudInstance saves/updates a cloud instance (same account + native ID counts as an update).
func (d *DB) UpsertCloudInstance(in *CloudInstanceInput) error {
	if in.AccountID == "" || in.NativeID == "" {
		return errors.New("account_id and native_id required")
	}

	var existing CloudInstance
	err := d.db.Where("account_id = ? AND native_id = ?", in.AccountID, in.NativeID).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		id, err := newRemoteCredentialID()
		if err != nil {
			return err
		}
		rec := CloudInstance{
			ID: id, AccountID: in.AccountID, NativeID: in.NativeID,
			Name: in.Name, Region: in.Region, Zone: in.Zone, Spec: in.Spec,
			Status: in.Status, BillingMode: in.BillingMode,
			BillingContinues: in.BillingContinues, RawVendorStatus: in.RawVendorStatus,
		}
		return d.db.Create(&rec).Error
	}
	if err != nil {
		return err
	}
	updates := map[string]interface{}{
		"name":              in.Name,
		"region":            in.Region,
		"zone":              in.Zone,
		"spec":              in.Spec,
		"status":            in.Status,
		"billing_mode":      in.BillingMode,
		"billing_continues": in.BillingContinues,
		"raw_vendor_status": in.RawVendorStatus,
	}
	return d.db.Model(&existing).Updates(updates).Error
}

// ListCloudInstances returns the instances under an account (hard-filtered by account, never across accounts).
func (d *DB) ListCloudInstances(accountID string) ([]CloudInstance, error) {
	var out []CloudInstance
	err := d.db.Where("account_id = ?", accountID).Order("created_at").Find(&out).Error
	return out, err
}

// GetCloudInstance fetches a single instance by ID; returns ErrNotFound if absent.
func (d *DB) GetCloudInstance(id string) (CloudInstance, error) {
	var out CloudInstance
	err := d.db.First(&out, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return out, ErrNotFound
	}
	return out, err
}

// DeleteCloudInstance deletes a cloud instance; returns ErrNotFound if it does not exist.
func (d *DB) DeleteCloudInstance(id string) error {
	res := d.db.Delete(&CloudInstance{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

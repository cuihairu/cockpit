package storage

import (
	"encoding/hex"
	"errors"
	"time"

	"github.com/cuihairu/cockpit/internal/vault"
	"gorm.io/gorm"
)

// newRemoteCredentialID generates a credential record ID (16-byte hex).
// It reuses the randRead injection point of password.go.
func newRemoteCredentialID() (string, error) {
	b := make([]byte, 16)
	if _, err := randRead(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// RemoteCredentialInput holds plaintext credential input; it is turned into ciphertext inside the storage layer and plaintext is never persisted.
type RemoteCredentialInput struct {
	UserID     string
	AgentID    string
	Host       string
	Port       int
	Protocol   string // ssh / rdp / vnc
	Username   string
	Domain     string
	Password   string
	PrivateKey string
}

// RemoteCredentialPlain holds decrypted connection credentials. Only the
// use_saved injection path of handleTicketCreate uses it; it never enters logs, audits, or HTTP responses.
type RemoteCredentialPlain struct {
	Username   string
	Domain     string
	Password   string
	PrivateKey string
}

// RemoteCredentialMeta holds credential metadata (the only output shape of the list API — plaintext never leaves storage).
type RemoteCredentialMeta struct {
	ID          string    `json:"id"`
	AgentID     string    `json:"agentId"`
	Host        string    `json:"host"`
	Port        int       `json:"port"`
	Protocol    string    `json:"protocol"`
	Username    string    `json:"username"`
	Domain      string    `json:"domain,omitempty"`
	HasPassword bool      `json:"hasPassword"`
	HasPrivKey  bool      `json:"hasPrivateKey"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// UpsertRemoteCredential saves/updates a credential (same user + same target is treated as an update).
// An empty password/private key is stored as an empty string, meaning "this field is not kept".
func (d *DB) UpsertRemoteCredential(in *RemoteCredentialInput) error {
	pwEnc, err := encryptOptional(in.Password)
	if err != nil {
		return err
	}
	keyEnc, err := encryptOptional(in.PrivateKey)
	if err != nil {
		return err
	}

	var existing RemoteCredential
	err = d.db.Where(
		"user_id = ? AND agent_id = ? AND host = ? AND port = ? AND protocol = ?",
		in.UserID, in.AgentID, in.Host, in.Port, in.Protocol,
	).First(&existing).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		id, err := newRemoteCredentialID()
		if err != nil {
			return err
		}
		return d.db.Create(&RemoteCredential{
			ID:            id,
			UserID:        in.UserID,
			AgentID:       in.AgentID,
			Host:          in.Host,
			Port:          in.Port,
			Protocol:      in.Protocol,
			Username:      in.Username,
			Domain:        in.Domain,
			PasswordEnc:   pwEnc,
			PrivateKeyEnc: keyEnc,
		}).Error
	}
	if err != nil {
		return err
	}

	return d.db.Model(&existing).Updates(map[string]interface{}{
		"username":        in.Username,
		"domain":          in.Domain,
		"password_enc":    pwEnc,
		"private_key_enc": keyEnc,
	}).Error
}

// GetRemoteCredential fetches the decrypted credential by (user, target). Returns ErrNotFound when no record exists.
func (d *DB) GetRemoteCredential(userID, agentID, host, protocol string, port int) (*RemoteCredentialPlain, error) {
	var row RemoteCredential
	err := d.db.Where(
		"user_id = ? AND agent_id = ? AND host = ? AND port = ? AND protocol = ?",
		userID, agentID, host, port, protocol,
	).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return decryptRemoteCredential(&row)
}

// ListRemoteCredentials lists the current user's credential metadata (newest update first).
func (d *DB) ListRemoteCredentials(userID string) ([]RemoteCredentialMeta, error) {
	var rows []RemoteCredential
	if err := d.db.Where("user_id = ?", userID).
		Order("updated_at DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	metas := make([]RemoteCredentialMeta, 0, len(rows))
	for i := range rows {
		metas = append(metas, remoteCredentialMeta(&rows[i]))
	}
	return metas, nil
}

// DeleteRemoteCredential deletes one credential of the current user and reports
// whether a record was actually deleted (false = missing or not owned by the user; indistinguishable to prevent probing).
func (d *DB) DeleteRemoteCredential(userID, id string) (bool, error) {
	res := d.db.Where("user_id = ? AND id = ?", userID, id).Delete(&RemoteCredential{})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// The sole source of vault-domain ciphertext is the crypto core consolidated
// into internal/vault (vault-design.md V6 first wave): new writes carry a v1 version prefix, reads stay compatible with legacy v0 (zero migration).
// The seam variables let tests inject failure branches (the former cryptoRand injection point moved with the core).
var (
	vaultEncrypt = vault.Encrypt
	vaultDecrypt = vault.Decrypt
)

// encryptOptional stores empty strings as-is (semantics: field not kept); non-empty values go through AES-GCM.
func encryptOptional(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	return vaultEncrypt(plain)
}

func decryptRemoteCredential(row *RemoteCredential) (*RemoteCredentialPlain, error) {
	plain := &RemoteCredentialPlain{
		Username: row.Username,
		Domain:   row.Domain,
	}
	var err error
	if row.PasswordEnc != "" {
		if plain.Password, err = vaultDecrypt(row.PasswordEnc); err != nil {
			return nil, err
		}
	}
	if row.PrivateKeyEnc != "" {
		if plain.PrivateKey, err = vaultDecrypt(row.PrivateKeyEnc); err != nil {
			return nil, err
		}
	}
	return plain, nil
}

func remoteCredentialMeta(row *RemoteCredential) RemoteCredentialMeta {
	return RemoteCredentialMeta{
		ID:          row.ID,
		AgentID:     row.AgentID,
		Host:        row.Host,
		Port:        row.Port,
		Protocol:    row.Protocol,
		Username:    row.Username,
		Domain:      row.Domain,
		HasPassword: row.PasswordEnc != "",
		HasPrivKey:  row.PrivateKeyEnc != "",
		UpdatedAt:   row.UpdatedAt,
	}
}

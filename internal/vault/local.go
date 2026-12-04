package vault

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// LocalProvider is the default local encrypted implementation (V4): the sqlite vault_entries table
// plus the convergent crypto core, self-hosted with zero external dependencies. Keys come from the
// env source chain (V5, process-level); Lock/Unlock gate the session (key erasure follows V3/V4).
type LocalProvider struct {
	db    *gorm.DB
	sess  *Session
	audit AuditFunc
}

// VaultEntry vault_entries row: username/value are stored only as ciphertext, meta is non-sensitive JSON.
type VaultEntry struct {
	Path        string    `gorm:"primaryKey;size:255" json:"path"`
	Kind        string    `gorm:"size:32" json:"kind"`
	UsernameEnc string    `gorm:"size:4096" json:"-"`
	ValueEnc    string    `gorm:"size:12288" json:"-"`
	Meta        string    `gorm:"size:2048" json:"-"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// TableName keeps the table name consistent with the existing GORM naming (plural).
func (VaultEntry) TableName() string { return "vault_entries" }

// NewLocal builds the local provider and migrates the vault_entries table (V4).
func NewLocal(db *gorm.DB, ttl time.Duration, audit AuditFunc) (*LocalProvider, error) {
	if db == nil {
		return nil, errors.New("vault: nil db")
	}
	if err := db.AutoMigrate(&VaultEntry{}); err != nil {
		return nil, fmt.Errorf("vault: migrate: %w", err)
	}
	p := &LocalProvider{db: db, sess: NewSession(ttl), audit: audit}
	// The process-level key is loaded by init from the env source chain (V5); by default it
	// unlocks with the process, matching the semantics of the existing storage/crypto.go.
	p.sess.Unlock()
	return p, nil
}

// Name returns the provider name (used for V7 config selection).
func (p *LocalProvider) Name() string { return "local" }

// Unlock unlocks / re-verifies the passphrase (V2): once unlocked, the passphrase must derive
// from the current key (guarding against an accidental key switch); locked, it re-derives and opens.
func (p *LocalProvider) Unlock(passphrase string) error {
	if passphrase == "" {
		return errors.New("vault: empty passphrase")
	}
	newKey := DeriveKey(passphrase)
	if p.sess.Check() == nil {
		if len(newKey) != len(encryptionKey) || string(newKey) != string(encryptionKey) {
			return errors.New("vault: passphrase mismatch")
		}
		p.sess.Unlock()
		return nil
	}
	ApplyKey(passphrase)
	p.sess.Unlock()
	if p.audit != nil {
		p.audit("vault.unlock", "", true)
	}
	return nil
}

// Lock closes the session gate (V3: the key stays in process, see the LocalProvider doc).
func (p *LocalProvider) Lock() {
	p.sess.Lock()
	if p.audit != nil {
		p.audit("vault.lock", "", true)
	}
}

// Write writes/updates an entry (same path overwrites). An empty Username/Value means "do not keep it".
func (p *LocalProvider) Write(path string, e *Entry) error {
	if path == "" {
		return errors.New("vault: path required")
	}
	if e == nil {
		return errors.New("vault: nil entry")
	}
	if err := p.sess.Check(); err != nil {
		return err
	}
	row, err := encodeEntry(e)
	if err != nil {
		return err
	}
	row.Path = path
	row.UpdatedAt = time.Now()
	var count int64
	if err := p.db.Model(&VaultEntry{}).Where("path = ?", path).Count(&count).Error; err != nil {
		p.auditFail("vault.write", path)
		return fmt.Errorf("vault: write %s: %w", path, err)
	}
	if count > 0 {
		err = p.db.Model(&VaultEntry{}).Where("path = ?", path).Updates(map[string]any{
			"kind": row.Kind, "username_enc": row.UsernameEnc,
			"value_enc": row.ValueEnc, "meta": row.Meta, "updated_at": row.UpdatedAt,
		}).Error
	} else {
		row.CreatedAt = row.UpdatedAt
		err = p.db.Create(row).Error
	}
	if err != nil {
		p.auditFail("vault.write", path)
		return fmt.Errorf("vault: write %s: %w", path, err)
	}
	p.auditOK("vault.write", path)
	return nil
}

// Read fetches an entry by path (the only plaintext exit, for immediate caller use).
func (p *LocalProvider) Read(path string) (*Entry, error) {
	if err := p.sess.Check(); err != nil {
		return nil, err
	}
	var row VaultEntry
	if err := p.db.First(&row, "path = ?", path).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			p.auditFail("vault.read", path)
			return nil, ErrNotFound
		}
		p.auditFail("vault.read", path)
		return nil, fmt.Errorf("vault: read %s: %w", path, err)
	}
	e, err := decodeEntry(&row)
	if err != nil {
		p.auditFail("vault.read", path)
		return nil, err
	}
	p.auditOK("vault.read", path)
	return e, nil
}

// List lists metadata by path prefix — plaintext never leaves the store (V2).
func (p *LocalProvider) List(prefix string) ([]EntryMeta, error) {
	if err := p.sess.Check(); err != nil {
		return nil, err
	}
	var rows []VaultEntry
	q := p.db.Order("path")
	if prefix != "" {
		q = q.Where("path LIKE ?", prefix+"%")
	}
	if err := q.Find(&rows).Error; err != nil {
		p.auditFail("vault.list", prefix)
		return nil, fmt.Errorf("vault: list %s: %w", prefix, err)
	}
	metas := make([]EntryMeta, 0, len(rows))
	for i := range rows {
		metas = append(metas, EntryMeta{
			Path:        rows[i].Path,
			Kind:        rows[i].Kind,
			HasUsername: rows[i].UsernameEnc != "",
			HasValue:    rows[i].ValueEnc != "",
			UpdatedAt:   rows[i].UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	p.auditOK("vault.list", prefix)
	return metas, nil
}

// Delete deletes an entry; a missing one returns ErrNotFound.
func (p *LocalProvider) Delete(path string) error {
	if err := p.sess.Check(); err != nil {
		return err
	}
	res := p.db.Delete(&VaultEntry{}, "path = ?", path)
	if res.Error != nil {
		p.auditFail("vault.delete", path)
		return fmt.Errorf("vault: delete %s: %w", path, res.Error)
	}
	if res.RowsAffected == 0 {
		p.auditFail("vault.delete", path)
		return ErrNotFound
	}
	p.auditOK("vault.delete", path)
	return nil
}

func (p *LocalProvider) auditOK(action, path string) {
	if p.audit != nil {
		p.audit(action, path, true)
	}
}

func (p *LocalProvider) auditFail(action, path string) {
	if p.audit != nil {
		p.audit(action, path, false)
	}
}

// encodeEntry encrypts to the stored form (an empty string is stored as is = not kept).
func encodeEntry(e *Entry) (*VaultEntry, error) {
	row := &VaultEntry{Kind: e.Kind}
	if e.Username != "" {
		enc, err := Encrypt(e.Username)
		if err != nil {
			return nil, fmt.Errorf("vault: encrypt username: %w", err)
		}
		row.UsernameEnc = enc
	}
	if e.Value != "" {
		enc, err := Encrypt(e.Value)
		if err != nil {
			return nil, fmt.Errorf("vault: encrypt value: %w", err)
		}
		row.ValueEnc = enc
	}
	if len(e.Meta) > 0 {
		b, err := json.Marshal(e.Meta)
		if err != nil {
			return nil, fmt.Errorf("vault: encode meta: %w", err)
		}
		row.Meta = string(b)
	}
	return row, nil
}

// decodeEntry decrypts to an in-memory entry; bad ciphertext reports a category, never plaintext.
func decodeEntry(row *VaultEntry) (*Entry, error) {
	e := &Entry{Path: row.Path, Kind: row.Kind}
	if row.UsernameEnc != "" {
		plain, err := Decrypt(row.UsernameEnc)
		if err != nil {
			return nil, fmt.Errorf("vault: decrypt username: %w", err)
		}
		e.Username = plain
	}
	if row.ValueEnc != "" {
		plain, err := Decrypt(row.ValueEnc)
		if err != nil {
			return nil, fmt.Errorf("vault: decrypt value: %w", err)
		}
		e.Value = plain
	}
	if row.Meta != "" {
		if err := json.Unmarshal([]byte(row.Meta), &e.Meta); err != nil {
			return nil, fmt.Errorf("vault: decode meta: %w", err)
		}
	}
	return e, nil
}

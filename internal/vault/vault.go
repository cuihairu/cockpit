// Package vault the server-side credential-keeper abstraction (vault-design.md V1-V8).
// The Provider's six operations (unlock/read/write/list/delete), KDF, and unlock-session semantics converge in this
// package; implementations carry no encryption of their own; plaintext only ever flows in memory, never into logs/audit/error messages.
package vault

import (
	"errors"
	"fmt"
	"sync"
)

// Entry a credential entry. Value/Username are plaintext and only ever flow in memory.
type Entry struct {
	Path     string            // Unique addressing: <domain>/<name>, e.g. remote/<id>, nas/<name>
	Kind     string            // password / private_key / api_token / pair
	Username string            // Optional accompanying username
	Value    string            // Plaintext value
	Meta     map[string]string // Non-sensitive metadata (addr/type etc.)
}

// EntryMeta the list-argument shape——plaintext never leaves the store (V2).
type EntryMeta struct {
	Path        string    `json:"path"`
	Kind        string    `json:"kind"`
	HasUsername bool      `json:"hasUsername"`
	HasValue    bool      `json:"hasValue"`
	UpdatedAt   string    `json:"updatedAt"`
}

// Provider the vault provider interface (V2). Errors carry only path and reason category, never plaintext.
type Provider interface {
	Name() string
	// Unlock unlock (idempotent): when already unlocked, re-verifies the passphrase and refreshes the session.
	Unlock(passphrase string) error
	// Lock invalidates the session immediately.
	Lock()
	Read(path string) (*Entry, error)
	Write(path string, e *Entry) error
	List(prefix string) ([]EntryMeta, error)
	Delete(path string) error
}

// error categories (V2 red line: error messages carry no plaintext; the caller decides down-grading or rejection based on the category).
var (
	ErrLocked          = errors.New("vault: locked")
	ErrNotFound        = errors.New("vault: entry not found")
	ErrUnknownProvider = errors.New("vault: unknown provider")
	// ErrUnsupported the provider does not support the operation (e.g. Write/Delete on a read-only implementation).
	// Fail explicitly rather than swallow it silently or down-grade (V7 red line: no down-grading).
	ErrUnsupported = errors.New("vault: operation not supported by provider")
)

// AuditFunc the audit hook (V2): the vault package emits audit uniformly; implementations must not log on their own.
// action ∈ vault.unlock/read/write/delete; details contain only path and outcome, no plaintext.
type AuditFunc func(action, path string, success bool)

// Factory builds a provider from a config section (V7 registry).
type Factory func(cfg map[string]string) (Provider, error)

var (
	regMu    sync.Mutex
	registry = map[string]Factory{}
)

// Register registers a provider factory (V7). Same-name overwrites (tests can reset).
func Register(name string, f Factory) {
	regMu.Lock()
	defer regMu.Unlock()
	registry[name] = f
}

// New builds a provider by name; an unknown name returns ErrUnknownProvider (V7: fail at startup rather than down-grade).
func New(name string, cfg map[string]string) (Provider, error) {
	regMu.Lock()
	f, ok := registry[name]
	regMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownProvider, name)
	}
	return f(cfg)
}

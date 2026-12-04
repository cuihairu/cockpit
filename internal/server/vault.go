package server

import (
	"fmt"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/storage"
	"github.com/cuihairu/cockpit/internal/vault"
)

// systemVaultAuditUser username placeholder for provider-level audit (operations by the process itself,
// not initiated by an HTTP request; user-level actions are audited separately by the existing vault-token gate).
const systemVaultAuditUser = "cockpit"

// initVault builds the vault provider (vault-design.md V4/V7): defaults to local,
// an unknown provider returns an error and the startup path terminates the process (no degradation). The local implementation attaches to
// the vault_entries table (via the same sqlite) and audit hooks.
func initVault(cfg *config.VaultConfig, db *storage.DB, logger *audit.Logger) (vault.Provider, error) {
	name := "local"
	var ttl time.Duration
	if cfg != nil {
		if cfg.Provider != "" {
			name = cfg.Provider
		}
		ttl = cfg.SessionTTL
	}
	var hook vault.AuditFunc
	if logger != nil {
		hook = func(action, path string, ok bool) {
			details := map[string]string{"path": path}
			if ok {
				logger.LogSuccess(systemVaultAuditUser, action, "vault", path, details, "", "")
			} else {
				logger.LogFailure(systemVaultAuditUser, action, "vault", path, details, "", "")
			}
		}
	}
	vault.Register("local", func(map[string]string) (vault.Provider, error) {
		return vault.NewLocal(db.Gorm(), ttl, hook)
	})
	// persona (read-only Connect API implementation, interface mapping see docs/guide/persona-vault-mapping.md):
	// endpoint/token/timeout go into the cfg map, an unset session_ttl falls back to the global one; validation is done in
	// NewPersona (when provider=persona is selected it errors at startup, fail-fast without degradation).
	personaCfg := map[string]string{}
	personaTTL := ttl
	if cfg != nil && cfg.Providers != nil && cfg.Providers.Persona != nil {
		pc := cfg.Providers.Persona
		if pc.Endpoint != "" {
			personaCfg["endpoint"] = pc.Endpoint
		}
		if pc.Token != "" {
			personaCfg["token"] = pc.Token
		}
		if pc.Timeout > 0 {
			personaCfg["timeout"] = pc.Timeout.String()
		}
		if pc.SessionTTL > 0 {
			personaTTL = pc.SessionTTL
		}
	}
	vault.Register("persona", func(map[string]string) (vault.Provider, error) {
		return vault.NewPersona(personaCfg, personaTTL, hook)
	})
	p, err := vault.New(name, nil)
	if err != nil {
		return nil, fmt.Errorf("vault provider %q: %w", name, err)
	}
	return p, nil
}

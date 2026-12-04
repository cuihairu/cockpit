package server

import (
	"fmt"
	"strings"

	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/vault"
)

// vaultRefPrefix vault reference prefix for yaml secret fields (vault-design.md V6 second wave,
// decision D-2026-10-12-1): a field whose value looks like "vault:dns/cloudflare" is resolved to the entry
// value via the provider at startup. Precedence env > yaml > vault -- env override happens at
// config.Load (applyEnv); a vault reference only survives when env does not override that field; no implicit
// backfill from conventional paths (implicit would let "whether the vault has an entry" silently change config semantics). Parse failure
// terminates at startup (V7 no degradation); error messages contain only the field name and path, no credential content.
const vaultRefPrefix = "vault:"

// resolveVaultRef resolves a single-field reference; non-references are returned as-is. Errors carry only path.
func resolveVaultRef(p vault.Provider, raw string) (string, error) {
	if !strings.HasPrefix(raw, vaultRefPrefix) {
		return raw, nil
	}
	path := strings.TrimPrefix(raw, vaultRefPrefix)
	if path == "" {
		return "", fmt.Errorf("vault ref: empty path")
	}
	e, err := p.Read(path)
	if err != nil {
		return "", fmt.Errorf("vault ref %s: %w", path, err)
	}
	if e.Value == "" {
		return "", fmt.Errorf("vault ref %s: entry has no value", path)
	}
	return e.Value, nil
}

// applyVaultSecretRefs resolves all vault: references in cfg to plaintext at once (flowing only in
// the in-memory config, V6 second wave: DNS/overlay/notification/SMTP). If any reference
// fails to resolve it returns an error, and the startup path terminates the process.
func applyVaultSecretRefs(cfg *config.Config, p vault.Provider) error {
	if cfg == nil || p == nil {
		return nil
	}
	resolve := func(field *string, name string) error {
		v, err := resolveVaultRef(p, *field)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", name, err)
		}
		*field = v
		return nil
	}
	if cfg.DNS != nil {
		if cfg.DNS.Cloudflare != nil {
			if err := resolve(&cfg.DNS.Cloudflare.APIToken, "dns.cloudflare.api_token"); err != nil {
				return err
			}
		}
		if cfg.DNS.DNSPod != nil {
			if err := resolve(&cfg.DNS.DNSPod.LoginToken, "dns.dnspod.login_token"); err != nil {
				return err
			}
		}
		if cfg.DNS.AliDNS != nil {
			if err := resolve(&cfg.DNS.AliDNS.AccessKey, "dns.alidns.access_key"); err != nil {
				return err
			}
			if err := resolve(&cfg.DNS.AliDNS.SecretKey, "dns.alidns.secret_key"); err != nil {
				return err
			}
		}
	}
	if cfg.Overlay != nil {
		if cfg.Overlay.ZeroTier != nil {
			if err := resolve(&cfg.Overlay.ZeroTier.APIToken, "overlay.zerotier.api_token"); err != nil {
				return err
			}
		}
		if cfg.Overlay.Tailscale != nil {
			if err := resolve(&cfg.Overlay.Tailscale.APIToken, "overlay.tailscale.api_token"); err != nil {
				return err
			}
		}
	}
	if cfg.Notification != nil {
		for i, n := range cfg.Notification.Ntfy {
			if n == nil {
				continue
			}
			if err := resolve(&n.Token, fmt.Sprintf("notification.ntfy[%d].token", i)); err != nil {
				return err
			}
		}
		for i, wb := range cfg.Notification.Webhook {
			if wb == nil {
				continue
			}
			if err := resolve(&wb.Secret, fmt.Sprintf("notification.webhook[%d].secret", i)); err != nil {
				return err
			}
		}
		for i, tg := range cfg.Notification.Telegram {
			if tg == nil {
				continue
			}
			if err := resolve(&tg.BotToken, fmt.Sprintf("notification.telegram[%d].bot_token", i)); err != nil {
				return err
			}
		}
	}
	if cfg.Email != nil && cfg.Email.SMTP != nil {
		if err := resolve(&cfg.Email.SMTP.Password, "email.smtp.password"); err != nil {
			return err
		}
	}
	return nil
}

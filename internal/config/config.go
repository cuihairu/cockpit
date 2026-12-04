package config

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"time"

	"gopkg.in/yaml.v3"
)

// Config top-level configuration structure
type Config struct {
	Server        *ServerConfig        `yaml:"server"`
	Database      *DatabaseConfig      `yaml:"database"`
	JWT           *JWTConfig           `yaml:"jwt"`
	Email         *EmailConfig         `yaml:"email"`
	Notification  *NotificationConfig  `yaml:"notification"`
	Agent         *AgentConfig         `yaml:"agent"`
	Inventory     *InventoryConfig     `yaml:"inventory,omitempty"`
	RemoteControl *RemoteControlConfig `yaml:"remote_control,omitempty"`
	DNS           *DNSConfig           `yaml:"dns,omitempty"`
	Overlay       *OverlayConfig       `yaml:"overlay,omitempty"`
	Vault         *VaultConfig         `yaml:"vault,omitempty"`
	Probe         *ProbeConfig         `yaml:"probe,omitempty"`
	Stacks        *StacksConfig        `yaml:"stacks,omitempty"`
	Jobs          *JobsConfig          `yaml:"jobs,omitempty"`
	Upgrade       *UpgradeConfig       `yaml:"upgrade,omitempty"`
}

// JobsConfig execution Job configuration (task-recovery-design §6.3 execution window).
type JobsConfig struct {
	// Window execution window (submission-time gating): nil = unconfigured = allow all day
	// (backward-compatible default). The default does not change existing behavior.
	Window *JobWindowConfig `yaml:"window,omitempty"`
}

// UpgradeConfig agent upgrade and rollback configuration (agent-upgrade-rollback §3.3).
// Unconfigured = all defaults (window 120s, artifact cap 256MB).
type UpgradeConfig struct {
	// HealthWindowS health window seconds: after an upgrade the agent must re-register within the window and be stably on
	// the target version to count as succeeded (<=0/default = 120)
	HealthWindowS int `yaml:"healthWindowS,omitempty"`
	// MaxArtifactMB upgrade artifact size cap MB (<=0/default = 256)
	MaxArtifactMB int `yaml:"maxArtifactMB,omitempty"`
}

// JobWindowConfig execution window (local-timezone wall clock): Start/End are "HH:MM",
// Days empty = daily. A submission outside the window is rejected immediately, not queued or backfilled (existing tasks are not rescheduled).
type JobWindowConfig struct {
	Start string   `yaml:"start,omitempty"`
	End   string   `yaml:"end,omitempty"`
	Days  []string `yaml:"days,omitempty"`
}

// StacksConfig stacks deployment-related configuration (stack-deploy-design.md P2 ②).
type StacksConfig struct {
	// WebhookToken the token that triggers deployment via git-repo webhook (X-Cockpit-Token header).
	// empty = webhook endpoint disabled (off by default, enabled by explicit configuration——data egress / external trigger
	// opt-in follows the same convention as notification.enabled). Constant-time comparison.
	WebhookToken string `yaml:"webhook_token,omitempty"`
}

// ProbeConfig automatic probe configuration (probe-enhance-design.md M1: the interval can also be saved via the UI,
// the DB-saved value takes priority over this file).
type ProbeConfig struct {
	// Interval probe interval (the period of one full detection round). Default 5m; out-of-range is automatically clamped to
	// [30s, 1h] (consistent with internal/probe's Min/MaxIntervalSeconds——probe
	// package depends on this package via notification, this package cannot import in reverse to take the constant). At startup
	// read once; the interval saved via the UI (Setting table) can still take effect immediately at runtime.
	Interval time.Duration `yaml:"interval,omitempty"`
}

// probe interval default value and bounds (mirrors internal/probe's DefaultInterval /
// MinIntervalSeconds / MaxIntervalSeconds, see the ProbeConfig.Interval comment)
const (
	ProbeDefaultInterval = 5 * time.Minute
	ProbeMinInterval     = 30 * time.Second
	ProbeMaxInterval     = time.Hour
)

// VaultConfig vault configuration (vault-design.md V4/V5/V7): provider selection and
// session semantics; keys are not stored in yaml, they go through env (COCKPIT_VAULT_KEY, falling back to
// TOTP_ENCRYPTION_KEY), no key field appears in yaml.
type VaultConfig struct {
	// Provider vault provider: empty = local (default local encryption implementation, zero external dependencies);
	// unknown values error at startup (V7 does not degrade)
	Provider string `yaml:"provider,omitempty"`
	// SessionTTL provider-level unlock session duration; 0 = process lifetime (self-hosted
	// unattended-restart default). The user-level re-verification gate (vault token 10min) is not affected at the API layer
	SessionTTL time.Duration `yaml:"session_ttl,omitempty"`
	// Providers per-provider configuration section (V7: vault.providers.<name>.*); only in effect
	// when the Provider selects the corresponding implementation. The subtree is strictly decoded by known fields; unknown fields error
	// (guards against misspelled keys failing silently)
	Providers *VaultProvidersConfig `yaml:"providers,omitempty"`
}

// VaultProvidersConfig per-provider configuration section (V7). When a new provider is added, here
// hang the sub-struct and strict decoding (docs/guide/vault-design.md §5).
type VaultProvidersConfig struct {
	Persona *PersonaVaultConfig `yaml:"persona,omitempty"`
}

// PersonaVaultConfig persona Connect API integration parameters (read-only implementation, interface mapping and
// blockers see docs/guide/persona-vault-mapping.md). Only effective when
// vault.provider: persona
type PersonaVaultConfig struct {
	// Endpoint Connect API base (persona connect serve, e.g.
	// http://127.0.0.1:8747), required
	Endpoint string `yaml:"endpoint,omitempty"`
	// Token Connect token (pconn_…, treated like a password); PERSONA_CONNECT_TOKEN env
	// takes priority, yaml does not store the secret
	Token string `yaml:"token,omitempty"`
	// Timeout Connect API HTTP timeout; 0 = 5s
	Timeout time.Duration `yaml:"timeout,omitempty"`
	// SessionTTL persona session duration; 0 = fall back to global vault.session_ttl
	SessionTTL time.Duration `yaml:"session_ttl,omitempty"`
}

// DNSConfig DNS management configuration (M1: Cloudflare; M2 extends DNSPod/Aliyun——ACME D13,
// provider decides the API used by ACME DNS-01; DNS management and DDNS remain Cloudflare-only)
type DNSConfig struct {
	// Provider ACME DNS-01 provider: empty = cloudflare (backward-compatible) / dnspod / alidns
	Provider   string               `yaml:"provider,omitempty"`
	Cloudflare *CloudflareDNSConfig `yaml:"cloudflare,omitempty"`
	DNSPod     *DNSPodConfig        `yaml:"dnspod,omitempty"`
	AliDNS     *AliDNSConfig        `yaml:"alidns,omitempty"`
}

// CloudflareDNSConfig Cloudflare API token (recommended to use env CLOUDFLARE_API_TOKEN
// injected, secret not stored in yaml)
type CloudflareDNSConfig struct {
	APIToken string `yaml:"api_token,omitempty"`
}

// DNSPodConfig DNSPod credentials ("ID,Token" merged format; env DNSPOD_LOGIN_TOKEN takes priority)
type DNSPodConfig struct {
	LoginToken string `yaml:"login_token,omitempty"`
}

// AliDNSConfig Aliyun AccessKey (env ALIYUN_ACCESS_KEY / ALIYUN_ACCESS_KEY_SECRET takes priority)
type AliDNSConfig struct {
	AccessKey string `yaml:"access_key,omitempty"`
	SecretKey string `yaml:"secret_key,omitempty"`
}

// OverlayConfig overlay cloud management-plane configuration (see overlay-design.md M2 D12; observation is on the agent,
// management credentials are account-level, the server talks directly to the cloud API)
type OverlayConfig struct {
	ZeroTier  *ZeroTierCloudConfig  `yaml:"zerotier,omitempty"`
	Tailscale *TailscaleCloudConfig `yaml:"tailscale,omitempty"`
}

// ZeroTierCloudConfig ZeroTier Central API token (env ZEROTIER_API_TOKEN takes priority)
type ZeroTierCloudConfig struct {
	APIToken string `yaml:"api_token,omitempty"`
}

// TailscaleCloudConfig Tailscale API token (env TAILSCALE_API_TOKEN takes priority;
// Tailnet empty = "-", i.e. the default tailnet the token belongs to)
type TailscaleCloudConfig struct {
	APIToken string `yaml:"api_token,omitempty"`
	Tailnet  string `yaml:"tailnet,omitempty"`
}

// RemoteControlConfig remote control (Terminal/Desktop/VNC) related configuration
type RemoteControlConfig struct {
	// when true, AllowArbitraryTarget skips the target allow-list validation (only enabled in development/debug environments).
	// default false: the host must hit AllowedTargets.
	AllowArbitraryTarget bool `yaml:"allow_arbitrary_target"`
	// AllowedTargets explicit list of allowed target hostnames, IPs, or CIDRs (ports unrestricted).
	AllowedTargets []string `yaml:"allowed_targets"`
	// EgressPolicies targets and ports accessible per Agent; when empty, per-Agent restriction is not enabled.
	EgressPolicies []*RemoteEgressPolicy `yaml:"egress,omitempty"`
}

// RemoteEgressPolicy defines the scope of targets a given Agent can access.
type RemoteEgressPolicy struct {
	AgentID        string   `yaml:"agent_id"`
	AllowedTargets []string `yaml:"allowed_targets,omitempty"`
	AllowedPorts   []int    `yaml:"allowed_ports,omitempty"`
}

// ServerConfig server configuration
type ServerConfig struct {
	Host              string                   `yaml:"host"`
	Port              int                      `yaml:"port"`
	StaticDir         string                   `yaml:"static_dir"`
	AgentRegistration *AgentRegistrationConfig `yaml:"agent_registration"`
}

// AgentRegistrationConfig agent registration admission policy (2026-10-18 audit remediation: default
// fail-closed. An unknown agent is allowed only if it carries an enrollment_secret or explicitly allow_unknown
// to register; legacy secret-less agents are rejected on reconnect by default, requiring explicit allow_secretless).
type AgentRegistrationConfig struct {
	AllowUnknown     bool   `yaml:"allow_unknown"`
	AllowSecretless  bool   `yaml:"allow_secretless"`
	EnrollmentSecret string `yaml:"enrollment_secret"`
}

// DatabaseConfig database configuration
type DatabaseConfig struct {
	Path string `yaml:"path"`
}

// JWTConfig JWT configuration
type JWTConfig struct {
	Secret     string        `yaml:"secret"`
	Expiration time.Duration `yaml:"expiration"`
}

// EmailConfig email configuration
type EmailConfig struct {
	Enabled bool        `yaml:"enabled"`
	SMTP    *SMTPConfig `yaml:"smtp"`
	BaseURL string      `yaml:"base_url"`
}

// SMTPConfig SMTP configuration
type SMTPConfig struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	From     string `yaml:"from"`
	FromName string `yaml:"from_name"`
}

// NotificationConfig notification configuration
type NotificationConfig struct {
	Enabled  bool                    `yaml:"enabled"`
	Herald   *HeraldConfig           `yaml:"herald"`
	Ntfy     []*NtfyConfig           `yaml:"ntfy"`
	Webhook  []*WebhookConfig        `yaml:"webhook"`
	Telegram []*TelegramConfig       `yaml:"telegram"`
	Events   map[string]*EventConfig `yaml:"events"`
}

// HeraldConfig Herald service configuration
type HeraldConfig struct {
	BaseURL string        `yaml:"base_url"`
	Timeout time.Duration `yaml:"timeout"`
}

// NtfyConfig ntfy channel configuration (JSON publish mode, POST {server}/)
type NtfyConfig struct {
	Server   string        `yaml:"server"`
	Topic    string        `yaml:"topic"`
	Token    string        `yaml:"token,omitempty"`
	Priority string        `yaml:"priority,omitempty"` // min/low/default/high/urgent, or derived from level when empty
	Timeout  time.Duration `yaml:"timeout,omitempty"`
}

// WebhookConfig generic webhook channel configuration
type WebhookConfig struct {
	URL     string        `yaml:"url"`
	Secret  string        `yaml:"secret,omitempty"` // as the X-Cockpit-Secret header, for the receiver to authenticate
	Timeout time.Duration `yaml:"timeout,omitempty"`
}

// TelegramConfig Telegram Bot channel configuration
type TelegramConfig struct {
	BotToken string        `yaml:"bot_token"`
	ChatID   string        `yaml:"chat_id"`
	Timeout  time.Duration `yaml:"timeout,omitempty"`
}

// EventConfig event configuration
type EventConfig struct {
	Type    string `yaml:"type"`
	Enabled bool   `yaml:"enabled"`
}

// AgentConfig Agent configuration
type AgentConfig struct {
	APIKeyHeader string `yaml:"api_key_header"`
	// ExpireMinutes Agent expiration threshold (minutes): past this duration with no heartbeat/report it is judged expired
	// ——the server automatically marks stale-online DB rows offline, the UI hides expired rows by default (does not delete the DB,
	// keys/labels/profiles are preserved). Default 5; negative value disables auto-expiration; env
	// AGENT_EXPIRE_MINUTES takes priority.
	ExpireMinutes int `yaml:"expire_minutes,omitempty"`
}

// InventoryConfig Inventory configuration
type InventoryConfig struct {
	Path   string `yaml:"path,omitempty"`   // inventory file path
	Watch  bool   `yaml:"watch,omitempty"`  // whether to watch for file changes
	Strict bool   `yaml:"strict,omitempty"` // whether to strictly validate inventory at startup
}

// Load load configuration from a file
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	// expand environment variables first
	expandedData := expandEnvInContent(string(data))

	var cfg Config
	if err := yaml.Unmarshal([]byte(expandedData), &cfg); err != nil {
		return nil, err
	}

	// the vault.providers subtree is strictly decoded by known fields (V7: unknown fields error at startup, guarding
	// against misspelled keys failing silently); the remaining configuration sections keep lenient decoding (backward-compatible).
	if err := strictVaultProviders([]byte(expandedData)); err != nil {
		return nil, err
	}

	applyDefaults(&cfg)
	return &cfg, nil
}

// strictVaultProviders applies KnownFields strict decoding to the vault.providers subtree in yaml
// decoding. When the vault/providers section is absent (or null) it is skipped——the env-injected persona
// configuration does not go through yaml, so no check is needed.
func strictVaultProviders(data []byte) error {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return err
	}
	if len(root.Content) == 0 {
		return nil
	}
	vaultNode := mappingValue(root.Content[0], "vault")
	if vaultNode == nil {
		return nil
	}
	provNode := mappingValue(vaultNode, "providers")
	if provNode == nil || provNode.Kind != yaml.MappingNode {
		return nil // section missing or null: no field to check
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	if err := enc.Encode(provNode); err != nil {
		return err
	}
	enc.Close()
	dec := yaml.NewDecoder(&buf)
	dec.KnownFields(true)
	var sub VaultProvidersConfig
	if err := dec.Decode(&sub); err != nil {
		return fmt.Errorf("vault.providers: %w", err)
	}
	return nil
}

// mappingValue fetches the value node for key in a mapping node; returns nil for non-mapping or missing.
func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// expandEnvInContent expands environment variables in content
func expandEnvInContent(content string) string {
	// matches the ${VAR_NAME} format
	re := regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

	return re.ReplaceAllStringFunc(content, func(match string) string {
		// extract the variable name
		varName := match[2 : len(match)-1]
		if val := os.Getenv(varName); val != "" {
			return val
		}
		return ""
	})
}

// LoadOrDefault loads configuration or returns the default.
func LoadOrDefault(path string) *Config {
	cfg, err := Load(path)
	if err != nil {
		cfg = &Config{}
	}
	applyDefaults(cfg)
	return cfg
}

// Normalize returns the configuration with defaults filled in.
func Normalize(cfg *Config) *Config {
	if cfg == nil {
		cfg = &Config{}
	}
	applyDefaults(cfg)
	return cfg
}

func applyDefaults(cfg *Config) {
	if cfg.Server == nil {
		cfg.Server = &ServerConfig{}
	}
	if cfg.Server.AgentRegistration == nil {
		cfg.Server.AgentRegistration = &AgentRegistrationConfig{}
	}
	if cfg.Server.Host == "" {
		cfg.Server.Host = "127.0.0.1" // defaults to listening on localhost only, safer
	}
	if cfg.Server.Port == 0 {
		cfg.Server.Port = 9000
	}

	if cfg.Database == nil {
		cfg.Database = &DatabaseConfig{}
	}
	if cfg.Database.Path == "" {
		cfg.Database.Path = "./data/cockpit.db"
	}

	if cfg.JWT == nil {
		cfg.JWT = &JWTConfig{}
	}
	if cfg.JWT.Secret == "" {
		cfg.JWT.Secret = "change-me"
	}
	if cfg.JWT.Expiration == 0 {
		cfg.JWT.Expiration = 24 * time.Hour
	}

	if cfg.Email == nil {
		cfg.Email = &EmailConfig{}
	}
	if cfg.Notification == nil {
		cfg.Notification = &NotificationConfig{}
	}

	if cfg.Probe == nil {
		cfg.Probe = &ProbeConfig{}
	}
	if cfg.Stacks == nil {
		cfg.Stacks = &StacksConfig{}
	}
	if cfg.Probe.Interval <= 0 {
		cfg.Probe.Interval = ProbeDefaultInterval
	}
	if cfg.Probe.Interval < ProbeMinInterval {
		cfg.Probe.Interval = ProbeMinInterval
	}
	if cfg.Probe.Interval > ProbeMaxInterval {
		cfg.Probe.Interval = ProbeMaxInterval
	}

	if cfg.Agent == nil {
		cfg.Agent = &AgentConfig{}
	}
	if cfg.Agent.APIKeyHeader == "" {
		cfg.Agent.APIKeyHeader = "X-API-Key"
	}
	if cfg.Agent.ExpireMinutes == 0 {
		cfg.Agent.ExpireMinutes = 5
	}

	if cfg.Inventory == nil {
		cfg.Inventory = &InventoryConfig{}
	}
	if cfg.RemoteControl == nil {
		cfg.RemoteControl = &RemoteControlConfig{}
	}

	if cfg.DNS == nil {
		cfg.DNS = &DNSConfig{}
	}
	if cfg.DNS.Cloudflare == nil {
		cfg.DNS.Cloudflare = &CloudflareDNSConfig{}
	}
	if cfg.DNS.DNSPod == nil {
		cfg.DNS.DNSPod = &DNSPodConfig{}
	}
	if cfg.DNS.AliDNS == nil {
		cfg.DNS.AliDNS = &AliDNSConfig{}
	}
	// env takes priority over yaml (the convention of not storing secrets in files)
	if v := os.Getenv("CLOUDFLARE_API_TOKEN"); v != "" {
		cfg.DNS.Cloudflare.APIToken = v
	}
	if v := os.Getenv("DNSPOD_LOGIN_TOKEN"); v != "" {
		cfg.DNS.DNSPod.LoginToken = v
	}
	if v := os.Getenv("ALIYUN_ACCESS_KEY"); v != "" {
		cfg.DNS.AliDNS.AccessKey = v
	}
	if v := os.Getenv("ALIYUN_ACCESS_KEY_SECRET"); v != "" {
		cfg.DNS.AliDNS.SecretKey = v
	}

	if cfg.Overlay == nil {
		cfg.Overlay = &OverlayConfig{}
	}
	if cfg.Overlay.ZeroTier == nil {
		cfg.Overlay.ZeroTier = &ZeroTierCloudConfig{}
	}
	if cfg.Overlay.Tailscale == nil {
		cfg.Overlay.Tailscale = &TailscaleCloudConfig{}
	}
	if v := os.Getenv("ZEROTIER_API_TOKEN"); v != "" {
		cfg.Overlay.ZeroTier.APIToken = v
	}
	if v := os.Getenv("TAILSCALE_API_TOKEN"); v != "" {
		cfg.Overlay.Tailscale.APIToken = v
	}

	if cfg.Vault == nil {
		cfg.Vault = &VaultConfig{}
	}
	if cfg.Vault.Provider == "" {
		cfg.Vault.Provider = "local"
	}
	// persona token: env takes priority over yaml (the convention of not storing secrets in files); the Providers section
	// is lazily created; the yaml of a local-only deployment does not contain empty sections
	if v := os.Getenv("PERSONA_CONNECT_TOKEN"); v != "" {
		if cfg.Vault.Providers == nil {
			cfg.Vault.Providers = &VaultProvidersConfig{}
		}
		if cfg.Vault.Providers.Persona == nil {
			cfg.Vault.Providers.Persona = &PersonaVaultConfig{}
		}
		cfg.Vault.Providers.Persona.Token = v
	}
}

package vault

// persona Connect API read-only implementation (V7 registry; interface mapping and blockers see
// docs/guide/persona-vault-mapping.md). The credential is a persona Connect token
// (injected via env, never written to yaml/logs); consumers expose no unlock/lock/write
// endpoints - Unlock runs a health+items double-probe handshake, Write/Delete return ErrUnsupported
// explicitly. fail-closed: unreachable/unlocked always wraps ErrLocked and refuses service; never degrade to local.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// personaConnectPath Connect API base path (persona connect-server build_router).
const personaConnectPath = "/api/v1/connect"

// personaDefaultTimeout default HTTP timeout (vault-design.md section 5.5).
const personaDefaultTimeout = 5 * time.Second

// personaSecretFields type slug -> data variant name and secret field (PascalCase external
// label enumeration, credential.rs CredentialData). Types missing from the table have no single secret field
// (bank_card/certificate/identity are multi-field composites), Value is always empty.
var personaSecretFields = map[string][2]string{
	"password":         {"Password", "password"},
	"api_key":          {"ApiKey", "api_key"},
	"totp":             {"TwoFactor", "secret_key"},
	"note":             {"SecureNote", "note"},
	"server_config":    {"ServerConfig", "password"},
	"game_account":     {"GameToken", "secret_key"},
	"software_license": {"SoftwareLicense", "license_key"},
}

// PersonaProvider persona Connect API provider.
type PersonaProvider struct {
	endpoint   string // Connect API base (http://127.0.0.1:port; placeholder http://localhost for a unix endpoint)
	socketPath string // non-empty = unix socket path (unix:// endpoint); Dial ignores host and connects directly
	token      string // Connect token (pconn_..., treated as a password)
	client     *http.Client
	sess       *Session
	audit      AuditFunc
}

// NewPersona builds the persona provider. cfg keys: endpoint (required), token (required,
// usually injected from PERSONA_CONNECT_TOKEN via the config default), timeout (optional, default 5s).
// ttl is the parsed session duration (persona session_ttl or the global fallback, decided by the assembler).
// Missing endpoint/token fails at startup (fail-fast, no half initialization).
//
// endpoint takes two forms:
//   - http(s)://host[:port]  -- TCP base (`persona connect serve`, default transport);
//   - unix:///abs/path.sock  -- unix domain socket (persona's
//     `connect serve --unix-socket`, 0600 + accept-layer owner uid check).
//     Request base is fixed http://localhost (persona does not check the Host header over unix transport);
//     the actual connection goes straight to the socket via a custom Dial, skipping DNS/TCP.
func NewPersona(cfg map[string]string, ttl time.Duration, audit AuditFunc) (*PersonaProvider, error) {
	endpoint := strings.TrimRight(cfg["endpoint"], "/")
	if endpoint == "" {
		return nil, errors.New("vault: persona: endpoint required")
	}
	var socketPath string
	switch {
	case strings.HasPrefix(endpoint, "http://"), strings.HasPrefix(endpoint, "https://"):
		// TCP base used as-is.
	default:
		// absolute-path unix:// endpoint (unix:///abs/path); every other form (missing
		// path, non-unix scheme, non-absolute path) fails fast.
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "unix" || u.Opaque != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") {
			return nil, errors.New("vault: persona: endpoint must be an http(s) url or unix:///path/to/connect.sock")
		}
		socketPath = u.Path
		endpoint = "http://localhost"
	}
	token := cfg["token"]
	if token == "" {
		return nil, errors.New("vault: persona: token required (env PERSONA_CONNECT_TOKEN)")
	}
	timeout := personaDefaultTimeout
	if v := cfg["timeout"]; v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("vault: persona: timeout %q: %w", v, err)
		}
		if d <= 0 {
			return nil, errors.New("vault: persona: timeout must be positive")
		}
		timeout = d
	}
	client := &http.Client{Timeout: timeout}
	if socketPath != "" {
		// fresh Transport: no inherited http.Proxy env vars (a unix connection is proxy-free),
		// no TLS (base fixed to http). DialContext ignores addr and connects straight to the socket.
		dialer := &net.Dialer{}
		client.Transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socketPath)
			},
		}
	}
	return &PersonaProvider{
		endpoint:   endpoint,
		socketPath: socketPath,
		token:      token,
		client:     client,
		sess:       NewSession(ttl),
		audit:      audit,
	}, nil
}

// Name provider name (used for V7 config selection).
func (p *PersonaProvider) Name() string { return "persona" }

// Unlock unlock handshake (idempotent): persona has no consumer passphrase endpoint, passphrase is not involved
// (the credential is the config-injected token). Both probes pass = service reachable (health) and the token is valid,
// vault unlocked (items), then open the local session gate and refresh the TTL.
func (p *PersonaProvider) Unlock(passphrase string) error {
	if _, err := p.call(http.MethodGet, "/health"); err != nil {
		p.auditFail("vault.unlock", "")
		return err
	}
	if _, err := p.call(http.MethodGet, "/items"); err != nil {
		p.auditFail("vault.unlock", "")
		return err
	}
	p.sess.Unlock()
	p.auditOK("vault.unlock", "")
	return nil
}

// Lock only closes the local session gate (persona itself cannot be locked - mapping doc section 2).
func (p *PersonaProvider) Lock() {
	p.sess.Lock()
	p.auditOK("vault.lock", "")
}

// Read fetches an entry (path = persona entry UUID; the only plaintext exit).
func (p *PersonaProvider) Read(path string) (*Entry, error) {
	if path == "" {
		return nil, errors.New("vault: path required")
	}
	if err := p.sess.Check(); err != nil {
		return nil, err
	}
	data, err := p.call(http.MethodGet, "/items/"+url.PathEscape(path))
	if err != nil {
		p.auditFail("vault.read", path)
		return nil, err
	}
	var item personaItem
	if err := json.Unmarshal(data, &item); err != nil {
		p.auditFail("vault.read", path)
		return nil, fmt.Errorf("vault: persona read %s: decode item: %w", path, err)
	}
	value, dataFields, err := personaExtractSecret(item.Type, item.Data)
	if err != nil {
		p.auditFail("vault.read", path)
		return nil, fmt.Errorf("vault: persona read %s: %w", path, err)
	}
	meta := map[string]string{
		"persona_title":      item.Title,
		"persona_updated_at": item.UpdatedAt,
	}
	if len(item.URLs) > 0 {
		meta["persona_urls"] = strings.Join(item.URLs, ",")
	}
	if len(dataFields) > 0 {
		meta["persona_data"] = strings.Join(dataFields, ",")
	}
	p.auditOK("vault.read", path)
	return &Entry{
		Path:     item.ID,
		Kind:     item.Type,
		Username: item.Username,
		Value:    value,
		Meta:     meta,
	}, nil
}

// Write persona interface is read-only: explicit ErrUnsupported after the session gate (no silent degrade).
func (p *PersonaProvider) Write(path string, e *Entry) error {
	if e == nil {
		return errors.New("vault: nil entry")
	}
	if path == "" {
		return errors.New("vault: path required")
	}
	if err := p.sess.Check(); err != nil {
		return err
	}
	p.auditFail("vault.write", path)
	return fmt.Errorf("vault: persona write %s: %w", path, ErrUnsupported)
}

// List lists entry metadata (plaintext never leaves the vault, V2); prefix filters by path client-side.
func (p *PersonaProvider) List(prefix string) ([]EntryMeta, error) {
	if err := p.sess.Check(); err != nil {
		return nil, err
	}
	data, err := p.call(http.MethodGet, "/items")
	if err != nil {
		p.auditFail("vault.list", prefix)
		return nil, err
	}
	var items []personaItemMeta
	if err := json.Unmarshal(data, &items); err != nil {
		p.auditFail("vault.list", prefix)
		return nil, fmt.Errorf("vault: persona list %s: decode items: %w", prefix, err)
	}
	metas := make([]EntryMeta, 0, len(items))
	for i := range items {
		if prefix != "" && !strings.HasPrefix(items[i].ID, prefix) {
			continue
		}
		_, hasSecret := personaSecretFields[items[i].Type]
		metas = append(metas, EntryMeta{
			Path:        items[i].ID,
			Kind:        items[i].Type,
			HasUsername: false, // list metadata carries no username (mapping doc section 4)
			HasValue:    hasSecret,
			UpdatedAt:   items[i].UpdatedAt,
		})
	}
	p.auditOK("vault.list", prefix)
	return metas, nil
}

// Delete persona interface is read-only: same as Write, explicit ErrUnsupported.
func (p *PersonaProvider) Delete(path string) error {
	if path == "" {
		return errors.New("vault: path required")
	}
	if err := p.sess.Check(); err != nil {
		return err
	}
	p.auditFail("vault.delete", path)
	return fmt.Errorf("vault: persona delete %s: %w", path, ErrUnsupported)
}

// personaEnvelope Connect API envelope: success {"ok":true,"data":...}, error
// {"ok":false,"error":{code,message}}.
type personaEnvelope struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Error *personaAPIError `json:"error"`
}

type personaAPIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type personaItemMeta struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Type      string   `json:"type"`
	URLs      []string `json:"urls"`
	UpdatedAt string   `json:"updated_at"`
}

// personaItem details = metadata + username + data (external label variant, kept verbatim
// and handed to personaExtractSecret, so secret fields never expand into the log-visible struct).
type personaItem struct {
	personaItemMeta
	Username string          `json:"username"`
	Data     json.RawMessage `json:"data"`
}

// call issues one Connect API request with the token and unwraps the envelope. Transport
// failure/timeout/non-200/ok=false are all classified by personaHTTPError.
func (p *PersonaProvider) call(method, path string) (json.RawMessage, error) {
	req, err := http.NewRequest(method, p.endpoint+personaConnectPath+path, nil)
	if err != nil {
		return nil, fmt.Errorf("vault: persona %s %s: build request: %w", method, path, ErrLocked)
	}
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	// Do not set Origin: persona answers 403 to Origin-bearing requests (browser cross-origin
	// guard); non-browser clients omit this header per the EXTERNAL_INTEGRATION.md convention.
	resp, err := p.client.Do(req)
	if err != nil {
		// transport failure/timeout fail-closed: reject under the locked class (no degrade to local, V7).
		return nil, fmt.Errorf("vault: persona %s %s unreachable: %v: %w", method, path, err, ErrLocked)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<22))
	if err != nil {
		return nil, fmt.Errorf("vault: persona %s %s: read response: %v: %w", method, path, err, ErrLocked)
	}
	var env personaEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("vault: persona %s %s: status %d: invalid envelope: %w", method, path, resp.StatusCode, ErrLocked)
	}
	if resp.StatusCode != http.StatusOK || !env.OK {
		return nil, personaHTTPError(resp.StatusCode, &env)
	}
	return env.Data, nil
}

// personaHTTPError classifies by (status code, error code): 404 -> ErrNotFound; 401 -> explicit
// token error (the remedy is swapping the token, not waiting for unlock, so do not wrap ErrLocked); 429 -> explicit rate limit;
// everything else (503 vault_locked/421/403/5xx) always wraps ErrLocked fail-closed.
// Messages carry only the status code and error code, never the token/plaintext (red line).
func personaHTTPError(status int, env *personaEnvelope) error {
	code := ""
	if env != nil && env.Error != nil {
		code = env.Error.Code
	}
	switch {
	case status == http.StatusNotFound || code == "not_found":
		return fmt.Errorf("vault: persona: %w (not_found)", ErrNotFound)
	case status == http.StatusUnauthorized || code == "unauthorized":
		return fmt.Errorf("vault: persona: token rejected (unauthorized): check PERSONA_CONNECT_TOKEN")
	case status == http.StatusTooManyRequests || code == "rate_limited":
		return fmt.Errorf("vault: persona: rate limited (120 req/min per token)")
	case status == http.StatusServiceUnavailable || code == "vault_locked":
		return fmt.Errorf("vault: persona: %w (vault_locked, owner must unlock)", ErrLocked)
	default:
		return fmt.Errorf("vault: persona: %w (status %d code %q)", ErrLocked, status, code)
	}
}

// personaExtractSecret takes the secret field value out of the data variant. Returns (value, field-name list, error):
// mapped types take the field value; unmapped types (bank_card etc.) yield an empty value and a non-empty
// field-name list (for Meta.persona_data, field names are not sensitive); missing data yields both empty.
// A variant that does not match the type errors explicitly (an odd data shape is never silently treated as empty).
func personaExtractSecret(kind string, data json.RawMessage) (string, []string, error) {
	if len(data) == 0 || string(data) == "null" {
		return "", nil, nil
	}
	var variants map[string]json.RawMessage
	if err := json.Unmarshal(data, &variants); err != nil {
		return "", nil, fmt.Errorf("decode data: %w", err)
	}
	if len(variants) != 1 {
		return "", nil, errors.New("data must have exactly one variant")
	}
	var variant string
	var payload json.RawMessage
	for k, v := range variants {
		variant, payload = k, v
	}
	if ref, ok := personaSecretFields[kind]; ok {
		if variant != ref[0] {
			return "", nil, fmt.Errorf("data variant %q does not match type %q", variant, kind)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			return "", nil, fmt.Errorf("decode %s data: %w", variant, err)
		}
		raw, ok := fields[ref[1]]
		if !ok || string(raw) == "null" {
			return "", nil, nil // field may be empty (e.g. server_config.password is Option)
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", nil, fmt.Errorf("decode %s.%s: %w", variant, ref[1], err)
		}
		return value, nil, nil
	}
	// unmapped-secret types: list the field names only (no values, not sensitive).
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return "", nil, fmt.Errorf("decode %s data: %w", variant, err)
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	return "", names, nil
}

func (p *PersonaProvider) auditOK(action, path string) {
	if p.audit != nil {
		p.audit(action, path, true)
	}
}

func (p *PersonaProvider) auditFail(action, path string) {
	if p.audit != nil {
		p.audit(action, path, false)
	}
}

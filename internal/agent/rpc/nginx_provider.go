package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ============ Nginx Proxy Provider ============
//
// Nginx site visualization delivery (see proxy-design.md): cockpit manages only its own
// conf fragments (confDir/cockpit-site-*.conf), leaving user configuration untouched (D2).
// Site metadata is embedded in the file header comment (D3); on read-back it re-reads its
// own rendered output, no need to parse nginx syntax. The apply flow "nginx -t -> write -> reload, roll
// back on failure" (D4) ensures that a failed apply still leaves the site in its old state.

const (
	// nginxTestTimeout per-command timeout for nginx -t / reload
	nginxTestTimeout = 10 * time.Second
	// nginxMetaPrefix leading-comment prefix of a fragment file
	nginxMetaPrefix = "# cockpit:meta "
	// nginxMaxExtra passthrough cap for extra directives
	nginxMaxExtra = 4 * 1024
)

var (
	// proxyNameRe site name (part of the file name), same as backupNameRe
	proxyNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// proxyDomainRe domain/wildcard (single server_name value)
	proxyDomainRe = regexp.MustCompile(`^[A-Za-z0-9*.\-]{1,253}$`)
	// proxyUpstreamRe upstream host:port
	proxyUpstreamRe = regexp.MustCompile(`^[A-Za-z0-9.:\-]{1,253}$`)
	// proxyFileRe fragment file name (filter after listing the directory)
	proxyFileRe = regexp.MustCompile(`^cockpit-site-([a-z0-9][a-z0-9_-]{0,63})\.conf$`)
)

// ProxySite declaration of one reverse-proxy site
type ProxySite struct {
	Name        string   `json:"name"`
	ServerNames []string `json:"serverNames"`
	Upstream    string   `json:"upstream"`
	Scheme      string   `json:"scheme"` // http / https
	TLSCert     string   `json:"tlsCert,omitempty"`
	TLSKey      string   `json:"tlsKey,omitempty"`
	Websocket   bool     `json:"websocket,omitempty"`
	Extra       string   `json:"extra,omitempty"`
}

// validate site parameter validation (the server side uses the same rules, defense on both ends)
func (s *ProxySite) validate() error {
	if !proxyNameRe.MatchString(s.Name) {
		return fmt.Errorf("invalid site name %q", s.Name)
	}
	if len(s.ServerNames) == 0 || len(s.ServerNames) > 16 {
		return fmt.Errorf("serverNames must contain 1-16 entries")
	}
	for _, d := range s.ServerNames {
		if !proxyDomainRe.MatchString(d) {
			return fmt.Errorf("invalid server name %q", d)
		}
	}
	if !proxyUpstreamRe.MatchString(s.Upstream) {
		return fmt.Errorf("invalid upstream %q", s.Upstream)
	}
	switch s.Scheme {
	case "http":
	case "https":
		if !strings.HasPrefix(s.TLSCert, "/") || !strings.HasPrefix(s.TLSKey, "/") {
			return fmt.Errorf("https requires absolute tlsCert and tlsKey paths")
		}
	default:
		return fmt.Errorf("scheme must be http or https")
	}
	if len(s.Extra) > nginxMaxExtra {
		return fmt.Errorf("extra directives too large (max %d bytes)", nginxMaxExtra)
	}
	return nil
}

// Commander abstraction for running external commands (for test injection)
type Commander func(ctx context.Context, name string, args ...string) (stdout []byte, stderr []byte, err error)

func defaultCommander(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// NginxConfig provider configuration (for test injection)
type NginxConfig struct {
	ConfDir string    // fragment directory, default /etc/nginx/conf.d
	Run     Commander // command runner, default exec
}

// NginxProvider Nginx reverse-proxy management Provider
type NginxProvider struct {
	confDir  string
	run      Commander
	baseline BaselineRecorder // drift baseline hook (see drift-design.md D7), nil means no recording
}

// SetBaseline injects the drift baseline hook (wired up in providers.go)
func (p *NginxProvider) SetBaseline(b BaselineRecorder) { p.baseline = b }

func NewNginxProvider(cfg NginxConfig) *NginxProvider {
	confDir := cfg.ConfDir
	if confDir == "" {
		if v := os.Getenv("COCKPIT_NGINX_CONF_DIR"); v != "" {
			confDir = v
		} else {
			confDir = "/etc/nginx/conf.d"
		}
	}
	run := cfg.Run
	if run == nil {
		run = defaultCommander
	}
	return &NginxProvider{confDir: confDir, run: run}
}

func (p *NginxProvider) Type() string { return "nginx" }

func (p *NginxProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "status":
		return p.Status()
	case "sites":
		return p.Sites()
	case "site.get":
		return p.GetSite(paramString(params, "name"))
	case "site.apply":
		site, err := siteFromParams(params)
		if err != nil {
			return nil, err
		}
		return p.ApplySite(site)
	case "site.delete":
		return p.DeleteSite(paramString(params, "name"))
	default:
		return nil, fmt.Errorf("unknown nginx action: %s", action)
	}
}

func siteFromParams(params map[string]interface{}) (*ProxySite, error) {
	raw, ok := params["site"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("site object required")
	}
	b, _ := json.Marshal(raw)
	var site ProxySite
	if err := json.Unmarshal(b, &site); err != nil {
		return nil, fmt.Errorf("bad site payload: %w", err)
	}
	return &site, nil
}

// DetectNginx probes the nginx executable and its version; returns an empty version when not installed
func DetectNginx() (version string, ok bool) {
	if _, err := exec.LookPath("nginx"); err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, stderr, err := defaultCommander(ctx, "nginx", "-v")
	if err != nil && stderr == nil {
		return "", false
	}
	// nginx -v prints the version to stderr: nginx version: nginx/1.24.0
	line := strings.TrimSpace(string(stderr))
	if _, ver, found := strings.Cut(line, "nginx/"); found {
		return "nginx/" + strings.Fields(ver)[0], true
	}
	return "nginx", true
}

// ============ RPC implementation ============

// Status nginx installation status overview
func (p *NginxProvider) Status() (interface{}, error) {
	sites, err := p.loadSites()
	if err != nil {
		return nil, err
	}
	reloadMode := "signal"
	if _, err := exec.LookPath("systemctl"); err == nil {
		reloadMode = "systemctl"
	}
	version, ok := DetectNginx()
	return map[string]interface{}{
		"backend":    "nginx", // the web status card renders by backend (M2 D16)
		"installed":  ok,
		"version":    version,
		"confDir":    p.confDir,
		"siteCount":  len(sites),
		"reloadMode": reloadMode,
	}, nil
}

// Sites lists the sites owned by cockpit (parses the meta comment)
func (p *NginxProvider) Sites() (interface{}, error) {
	sites, err := p.loadSites()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, len(sites))
	for i := range sites {
		s := &sites[i]
		out = append(out, map[string]interface{}{
			"name":        s.Name,
			"serverNames": s.ServerNames,
			"upstream":    s.Upstream,
			"scheme":      s.Scheme,
			"websocket":   s.Websocket,
		})
	}
	return map[string]interface{}{"sites": out}, nil
}

// GetSite shows the site metadata plus the full rendered config
func (p *NginxProvider) GetSite(name string) (interface{}, error) {
	if !proxyNameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid site name %q", name)
	}
	content, err := os.ReadFile(p.sitePath(name))
	if err != nil {
		return nil, fmt.Errorf("site not found: %s", name)
	}
	site, err := parseMeta(content)
	if err != nil {
		return nil, fmt.Errorf("corrupted meta: %w", err)
	}
	return map[string]interface{}{"name": name, "site": site, "content": string(content)}, nil
}

// ApplySite validate -> nginx -t -> write fragment -> reload; an nginx -t failure writes nothing,
// a reload failure rolls back the old content (D4).
func (p *NginxProvider) ApplySite(site *ProxySite) (interface{}, error) {
	if err := site.validate(); err != nil {
		return nil, err
	}
	if err := p.testConfig(); err != nil {
		return nil, err
	}

	path := p.sitePath(site.Name)
	var previous []byte // nil = did not exist before
	if b, err := os.ReadFile(path); err == nil {
		previous = b
	}
	written := []byte(renderSite(site))
	if err := os.WriteFile(path, written, 0o644); err != nil {
		return nil, fmt.Errorf("write config: %w", err)
	}
	if err := p.reload(); err != nil {
		// rollback: restore the original content if there was one, otherwise remove the new file
		if previous != nil {
			_ = os.WriteFile(path, previous, 0o644)
		} else {
			_ = os.Remove(path)
		}
		_ = p.reload() // best-effort restore of the live state after rollback; a failure no longer masks the original error
		return nil, fmt.Errorf("reload failed (config rolled back): %w", err)
	}
	// record the baseline after write and reload succeeded (baseline = the content actually live, D8)
	if p.baseline != nil {
		p.baseline.Record("nginx", site.Name, written)
	}
	return map[string]interface{}{"name": site.Name, "file": filepath.Base(path)}, nil
}

// DeleteSite remove the fragment file -> reload; restore the file if reload fails
func (p *NginxProvider) DeleteSite(name string) (interface{}, error) {
	if !proxyNameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid site name %q", name)
	}
	path := p.sitePath(name)
	previous, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("site not found: %s", name)
	}
	if err := os.Remove(path); err != nil {
		return nil, fmt.Errorf("remove config: %w", err)
	}
	if err := p.reload(); err != nil {
		_ = os.WriteFile(path, previous, 0o644)
		_ = p.reload()
		return nil, fmt.Errorf("reload failed (site restored): %w", err)
	}
	if p.baseline != nil {
		p.baseline.Forget("nginx", name)
	}
	return map[string]interface{}{}, nil
}

// ============ internals ============

func (p *NginxProvider) sitePath(name string) string {
	return filepath.Join(p.confDir, "cockpit-site-"+name+".conf")
}

// loadSites scans the fragment directory, parses the meta in each file header; corrupted entries are skipped
func (p *NginxProvider) loadSites() ([]ProxySite, error) {
	matches, err := filepath.Glob(filepath.Join(p.confDir, "cockpit-site-*.conf"))
	if err != nil {
		return nil, err
	}
	sites := make([]ProxySite, 0, len(matches))
	for _, path := range matches {
		base := filepath.Base(path)
		m := proxyFileRe.FindStringSubmatch(base)
		if m == nil {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		site, err := parseMeta(b)
		if err != nil {
			continue // corrupted meta (possibly hand-edited) does not interrupt the listing
		}
		sites = append(sites, *site)
	}
	return sites, nil
}

// testConfig nginx -t syntax check; on failure returns a summary with stderr (the precondition for not writing)
func (p *NginxProvider) testConfig() error {
	ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
	defer cancel()
	_, stderr, err := p.run(ctx, "nginx", "-t")
	if err == nil {
		return nil
	}
	return fmt.Errorf("nginx -t failed: %s", commandErrSummary(stderr, err))
}

// commandErrSummary extracts a readable summary of a command failure (stderr first, truncated to 2KB)
func commandErrSummary(stderr []byte, err error) string {
	summary := strings.TrimSpace(string(stderr))
	if len(summary) > 2048 {
		summary = summary[:2048]
	}
	if summary == "" {
		summary = err.Error()
	}
	return summary
}

// reload graceful reload: systemctl first, falling back to nginx -s reload on failure (D5)
func (p *NginxProvider) reload() error {
	ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
	defer cancel()
	if _, err := exec.LookPath("systemctl"); err == nil {
		_, stderr, err := p.run(ctx, "systemctl", "reload", "nginx")
		if err == nil {
			return nil
		}
		// switch to the signal path on "unit does not exist / systemd not running"; other failures error out directly
		if !systemctlMissing(string(stderr)) {
			return fmt.Errorf("systemctl reload nginx: %s", commandErrSummary(stderr, err))
		}
	}
	_, stderr, err := p.run(ctx, "nginx", "-s", "reload")
	if err != nil {
		return fmt.Errorf("nginx reload: %s", commandErrSummary(stderr, err))
	}
	return nil
}

// systemctlMissing switches to the signal path when systemctl reload reports "no such unit"-style errors
func systemctlMissing(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "not found") || strings.Contains(s, "不存在") ||
		strings.Contains(s, "failed to connect") || // systemd not running (inside a container)
		strings.Contains(s, "not been booted") // systemctl binary present but systemd not running (systemd package hand-installed in a container)
}

// parseMeta parses the meta comment from the first line of the fragment content
func parseMeta(content []byte) (*ProxySite, error) {
	text := string(content)
	line := text
	if idx := strings.Index(text, "\n"); idx >= 0 {
		line = text[:idx]
	}
	if !strings.HasPrefix(line, nginxMetaPrefix) {
		return nil, fmt.Errorf("missing meta header")
	}
	var site ProxySite
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, nginxMetaPrefix)), &site); err != nil {
		return nil, err
	}
	return &site, nil
}

// renderSite renders a fragment: first-line meta comment + server block (with an 80-redirect block for https)
func renderSite(s *ProxySite) string {
	meta, _ := json.Marshal(s)
	var b strings.Builder
	b.WriteString(nginxMetaPrefix)
	b.Write(meta)
	b.WriteString("\n\n")

	if s.Scheme == "https" {
		// port 80 -> 301 to https
		b.WriteString("server {\n    listen 80;\n")
		for _, d := range s.ServerNames {
			b.WriteString(fmt.Sprintf("    server_name %s;\n", d))
		}
		b.WriteString("    return 301 https://$host$request_uri;\n}\n\n")
	}

	b.WriteString("server {\n")
	if s.Scheme == "https" {
		b.WriteString("    listen 443 ssl;\n")
	} else {
		b.WriteString("    listen 80;\n")
	}
	for _, d := range s.ServerNames {
		b.WriteString(fmt.Sprintf("    server_name %s;\n", d))
	}
	if s.Scheme == "https" {
		b.WriteString(fmt.Sprintf("    ssl_certificate %s;\n", s.TLSCert))
		b.WriteString(fmt.Sprintf("    ssl_certificate_key %s;\n", s.TLSKey))
	}

	b.WriteString("\n    location / {\n")
	b.WriteString(fmt.Sprintf("        proxy_pass http://%s;\n", s.Upstream))
	b.WriteString("        proxy_set_header Host $host;\n")
	b.WriteString("        proxy_set_header X-Real-IP $remote_addr;\n")
	b.WriteString("        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n")
	b.WriteString("        proxy_set_header X-Forwarded-Proto $scheme;\n")
	if s.Websocket {
		b.WriteString("        proxy_http_version 1.1;\n")
		b.WriteString("        proxy_set_header Upgrade $http_upgrade;\n")
		b.WriteString("        proxy_set_header Connection \"upgrade\";\n")
	}
	b.WriteString("    }\n")

	if strings.TrimSpace(s.Extra) != "" {
		b.WriteString("\n    # extra directives\n")
		b.WriteString(strings.TrimRight(s.Extra, "\n"))
		b.WriteString("\n")
	}

	b.WriteString("}\n")
	return b.String()
}

package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ============ Traefik Proxy Provider ============
//
// Traefik site visual publishing (see proxy-design.md M2 D11-D16): only the file
// provider dynamic directory is used, one YAML snippet file per site, isomorphic with the nginx conf.d snippet
// pattern; D2 "snippets under our own name, zero touch on user config" holds as-is.
// No nginx -t/reload equivalent — after rendering, a yaml.Unmarshal self-check (no write on failure);
// the file provider hot-reloads; a bad file freezes hot updates for the whole directory and the freeze lifts automatically once fixed (D13
// real-machine tested behavior, not local isolation).

const (
	// traefikVersionTimeout traefik version probe timeout
	traefikVersionTimeout = 5 * time.Second
	// traefikDynamicDirDefault file provider dynamic directory default
	traefikDynamicDirDefault = "/etc/traefik/dynamic"
	// traefikStaticConfig static config file (reads providers.file.directory)
	traefikStaticConfig = "/etc/traefik/traefik.yml"
	// traefikStaticConfigYaml the .yaml spelling of the above
	traefikStaticConfigYaml = "/etc/traefik/traefik.yaml"
)

// traefikFileRe snippet file name (isomorphic with nginx, .yml extension)
var traefikFileRe = regexp.MustCompile(`^cockpit-site-([a-z0-9][a-z0-9_-]{0,63})\.yml$`)

// traefikStaticConfigs static config candidate paths (for test injection)
var traefikStaticConfigs = []string{traefikStaticConfig, traefikStaticConfigYaml}

// TraefikProvider Traefik dynamic config management Provider
type TraefikProvider struct {
	dir      string // file provider dynamic directory
	run      Commander
	baseline BaselineRecorder // drift baseline hook (see drift-design.md D7), nil means no recording
}

// SetBaseline injects the drift baseline hook (wired in providers.go)
func (p *TraefikProvider) SetBaseline(b BaselineRecorder) { p.baseline = b }

// NewTraefikProvider dir receives the dynamicDir from capability metadata (decided at probe time),
// empty falls back to the default directory; run nil uses exec
func NewTraefikProvider(dir string, run Commander) *TraefikProvider {
	if dir == "" {
		dir = traefikDynamicDirDefault
	}
	if run == nil {
		run = defaultCommander
	}
	return &TraefikProvider{dir: dir, run: run}
}

func (p *TraefikProvider) Type() string { return "traefik" }

func (p *TraefikProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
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
		return nil, fmt.Errorf("unknown traefik action: %s", action)
	}
}

// DetectTraefik probes the dynamic directory (D12): COCKPIT_TRAEFIK_DIR override (same
// convention as COCKPIT_NGINX_CONF_DIR) → the static config's providers.file.directory →
// default /etc/traefik/dynamic; the directory existing is enough to pass. Does not rely on LookPath — Traefik
// hosts are mostly containerized without a binary; the directory (including host-side paths mounted via docker) is the source of truth;
// write-permission failure is reported honestly at apply time. Returns the directory for capability metadata.
func DetectTraefik() (dir string, ok bool) {
	if v := os.Getenv("COCKPIT_TRAEFIK_DIR"); v != "" {
		if st, err := os.Stat(v); err == nil && st.IsDir() {
			return v, true
		}
		return "", false
	}
	dir = traefikDirFromStatic(traefikStaticConfigs)
	if dir == "" {
		dir = traefikDynamicDirDefault
	}
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		return dir, true
	}
	return "", false
}

// traefikDirFromStatic reads candidate static configs in order and takes providers.file.directory;
// returns the empty string when all are missing or fail to parse
func traefikDirFromStatic(paths []string) string {
	for _, cfg := range paths {
		b, err := os.ReadFile(cfg)
		if err != nil {
			continue
		}
		var m struct {
			Providers struct {
				File struct {
					Directory string `yaml:"directory"`
				} `yaml:"file"`
			} `yaml:"providers"`
		}
		if err := yaml.Unmarshal(b, &m); err == nil && m.Providers.File.Directory != "" {
			return m.Providers.File.Directory
		}
	}
	return ""
}

// ============ RPC implementation ============

// Status overview: dynamic directory + site count. version is non-empty only when the host happens to have the traefik binary
// (commonly empty for containerized deployments; the panel shows "-", D16)
func (p *TraefikProvider) Status() (interface{}, error) {
	sites, err := p.loadSites()
	if err != nil {
		return nil, fmt.Errorf("scan dynamic dir: %w", err)
	}
	return map[string]interface{}{
		"backend":    "traefik",
		"installed":  true,
		"version":    p.detectVersion(),
		"confDir":    p.dir,
		"siteCount":  len(sites),
		"reloadMode": "hot", // file provider hot reload, no reload command
	}, nil
}

// detectVersion first line of traefik version (containerized hosts usually lack the command; returns empty on failure).
// v2 output's first line looks like "Version:      v2.9.6", v3 is a bare version number; both are compatible.
func (p *TraefikProvider) detectVersion() string {
	ctx, cancel := context.WithTimeout(context.Background(), traefikVersionTimeout)
	defer cancel()
	out, _, err := p.run(ctx, "traefik", "version")
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(out))
	if idx := strings.Index(line, "\n"); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	if _, v, found := strings.Cut(line, "Version:"); found {
		return strings.TrimSpace(v)
	}
	return line
}

// Sites lists sites owned by cockpit (parses meta; corrupted entries skipped)
func (p *TraefikProvider) Sites() (interface{}, error) {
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

// GetSite views the site metadata and the full rendered config
func (p *TraefikProvider) GetSite(name string) (interface{}, error) {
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

// ApplySite validate → render → yaml self-check (no write on failure) → atomic write (D13).
// The file provider's hot reload has no reload branch: the self-check guarantees the written artifact is always valid; if the directory
// already contains a (foreign) bad file, hot updates freeze for the whole directory while existing sites keep serving last-good,
// and this method overwriting the bad snippet unfreezes it — no "site stays as-is when apply fails" rollback need.
func (p *TraefikProvider) ApplySite(site *ProxySite) (interface{}, error) {
	if err := site.validate(); err != nil {
		return nil, err
	}
	// extra is an nginx-specific passthrough; traefik refuses to render arbitrary YAML snippets (D14 injection surface)
	if strings.TrimSpace(site.Extra) != "" {
		return nil, fmt.Errorf("extra directives are not supported by the traefik backend")
	}

	written := renderTraefikSite(site)
	// Post-render self-check (D13): the renderer guarantees valid output; the injection point lets tests cover the defensive branch
	if err := traefikSelfCheck(written); err != nil {
		return nil, fmt.Errorf("rendered config failed self-check: %w", err)
	}

	path := p.sitePath(site.Name)
	// temp file + rename atomic write: the snippet hot reload watches is either old or new, never half-written
	tmp := path + ".cockpit-tmp"
	if err := os.WriteFile(tmp, written, 0o644); err != nil {
		return nil, fmt.Errorf("write config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("write config: %w", err)
	}
	// Written to disk takes effect immediately (hot reload); record the baseline (baseline = what is actually live)
	if p.baseline != nil {
		p.baseline.Record("traefik", site.Name, written)
	}
	return map[string]interface{}{"name": site.Name, "file": filepath.Base(path)}, nil
}

// DeleteSite deletes the snippet file; hot reload has no rollback branch, delete failure returns the error as-is
func (p *TraefikProvider) DeleteSite(name string) (interface{}, error) {
	if !proxyNameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid site name %q", name)
	}
	path := p.sitePath(name)
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("site not found: %s", name)
	}
	if err := os.Remove(path); err != nil {
		return nil, fmt.Errorf("remove config: %w", err)
	}
	if p.baseline != nil {
		p.baseline.Forget("traefik", name)
	}
	return map[string]interface{}{}, nil
}

// ============ internal ============

func (p *TraefikProvider) sitePath(name string) string {
	return filepath.Join(p.dir, "cockpit-site-"+name+".yml")
}

// loadSites scans the dynamic directory for cockpit snippets, parsing each file's header meta; corrupted entries skipped
func (p *TraefikProvider) loadSites() ([]ProxySite, error) {
	matches, err := filepath.Glob(filepath.Join(p.dir, "cockpit-site-*.yml"))
	if err != nil {
		return nil, err
	}
	sites := make([]ProxySite, 0, len(matches))
	for _, path := range matches {
		base := filepath.Base(path)
		if traefikFileRe.FindStringSubmatch(base) == nil {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		site, err := parseMeta(b)
		if err != nil {
			continue // corrupted meta (possibly hand-edited) does not abort the list
		}
		sites = append(sites, *site)
	}
	return sites, nil
}

// ============ rendering (D14 mapping)============

type traefikDynamicConfig struct {
	HTTP *traefikHTTP `yaml:"http,omitempty"`
	TLS  *traefikTLS  `yaml:"tls,omitempty"`
}

type traefikHTTP struct {
	Routers     map[string]traefikRouter     `yaml:"routers"`
	Middlewares map[string]traefikMiddleware `yaml:"middlewares,omitempty"`
	Services    map[string]traefikService    `yaml:"services"`
}

type traefikRouter struct {
	Rule        string    `yaml:"rule"`
	EntryPoints []string  `yaml:"entryPoints,omitempty"`
	Middlewares []string  `yaml:"middlewares,omitempty"`
	Service     string    `yaml:"service"`
	TLS         *struct{} `yaml:"tls,omitempty"`
}

type traefikRedirectScheme struct {
	Scheme    string `yaml:"scheme"`
	Permanent bool   `yaml:"permanent"`
}

type traefikMiddleware struct {
	RedirectScheme traefikRedirectScheme `yaml:"redirectScheme"`
}

type traefikServer struct {
	URL string `yaml:"url"`
}

type traefikService struct {
	LoadBalancer struct {
		Servers []traefikServer `yaml:"servers"`
	} `yaml:"loadBalancer"`
}

type traefikTLS struct {
	Certificates []traefikCertificate `yaml:"certificates"`
}

type traefikCertificate struct {
	CertFile string `yaml:"certFile"`
	KeyFile  string `yaml:"keyFile"`
}

// renderTraefikSite renders the snippet: first-line meta comment + dynamic config YAML.
// router/service/middleware are named cockpit-<site> — the collision domain is Traefik's global
// namespace; the prefix avoids clashing with user dynamic files. The websocket field is a no-op
// (Traefik passes WS through natively; the field is kept for panel compatibility).
func renderTraefikSite(s *ProxySite) []byte {
	meta, _ := json.Marshal(s)
	hostRule := fmt.Sprintf("Host(`%s`)", s.ServerNames[0])
	for _, d := range s.ServerNames[1:] {
		hostRule += fmt.Sprintf(" || Host(`%s`)", d)
	}

	cfg := traefikDynamicConfig{HTTP: &traefikHTTP{
		Routers:  map[string]traefikRouter{},
		Services: map[string]traefikService{},
	}}
	svc := cfg.HTTP.Services["cockpit-"+s.Name]
	svc.LoadBalancer.Servers = []traefikServer{{URL: "http://" + s.Upstream}}
	cfg.HTTP.Services["cockpit-"+s.Name] = svc

	if s.Scheme == "https" {
		// 80 router: same rule with a redirectScheme permanent redirect attached (static config untouched)
		cfg.HTTP.Routers["cockpit-"+s.Name+"-web"] = traefikRouter{
			Rule:        hostRule,
			EntryPoints: []string{"web"},
			Middlewares: []string{"cockpit-" + s.Name + "-redirect"},
			Service:     "cockpit-" + s.Name,
		}
		cfg.HTTP.Middlewares = map[string]traefikMiddleware{
			"cockpit-" + s.Name + "-redirect": {
				RedirectScheme: traefikRedirectScheme{Scheme: "https", Permanent: true},
			},
		}
		// 443 router: tls on; the certificate file references are declared in the same file's top-level tls section
		cfg.HTTP.Routers["cockpit-"+s.Name+"-websecure"] = traefikRouter{
			Rule:        hostRule,
			EntryPoints: []string{"websecure"},
			Service:     "cockpit-" + s.Name,
			TLS:         &struct{}{},
		}
		cfg.TLS = &traefikTLS{Certificates: []traefikCertificate{
			{CertFile: s.TLSCert, KeyFile: s.TLSKey},
		}}
	} else {
		cfg.HTTP.Routers["cockpit-"+s.Name] = traefikRouter{
			Rule:        hostRule,
			EntryPoints: []string{"web"},
			Service:     "cockpit-" + s.Name,
		}
	}

	// yaml.Marshal always succeeds on a pure struct
	b, _ := yaml.Marshal(&cfg)
	return append([]byte(nginxMetaPrefix+string(meta)+"\n"), b...)
}

// traefikSelfCheck is injectable (tests cover the post-render self-check failure defensive branch)
var traefikSelfCheck = checkTraefikYAML

// checkTraefikYAML self-check (D13): after stripping the meta line it must parse as a valid dynamic config,
// and every router's referenced service must exist
func checkTraefikYAML(content []byte) error {
	text := string(content)
	if idx := strings.Index(text, "\n"); idx >= 0 {
		text = text[idx+1:]
	}
	var cfg traefikDynamicConfig
	if err := yaml.Unmarshal([]byte(text), &cfg); err != nil {
		return err
	}
	if cfg.HTTP == nil {
		return fmt.Errorf("no http section")
	}
	if len(cfg.HTTP.Routers) == 0 || len(cfg.HTTP.Services) == 0 {
		return fmt.Errorf("no routers or services")
	}
	for name, r := range cfg.HTTP.Routers {
		if _, ok := cfg.HTTP.Services[r.Service]; !ok {
			return fmt.Errorf("router %s references missing service %s", name, r.Service)
		}
	}
	return nil
}

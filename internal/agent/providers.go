package agent

import (
	"encoding/json"
	"log"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/cuihairu/cockpit/internal/agent/detector"
	"github.com/cuihairu/cockpit/internal/agent/rpc"
	"github.com/cuihairu/cockpit/internal/docker"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/proxy"
)

// setupProviders registers RPC Providers based on detected capabilities.
//
// Registration rules:
//   - SystemProvider: always registered (built-in basic capability)
//   - DockerProvider: registered when "docker-api" capability is detected; host from Capability.Endpoint
//   - StackProvider: follows the docker-api capability, additionally requires linux/darwin + docker compose CLI available
//   - PVEProvider: registered when "pve-api" capability is detected and env vars PVE_TOKEN_ID / PVE_TOKEN_SECRET both exist
//   - OpenWrtProvider: registered when "openwrt" capability is detected and OPENWRT_HOST/OPENWRT_USER/OPENWRT_PASS exist
//   - NginxProvider: registered when "nginx-proxy" capability is detected (nginx executable present)
//   - TraefikProvider: registered when "traefik-proxy" capability is detected (dynamic directory present)
//   - LogsProvider: registered when "logs" capability is detected (at least one of journalctl/docker present)
//   - DriftProvider: registered when "drift" capability is detected (any of nginx/cron/stack present),
//     and injects the same baseline hook into all three
//
// A single provider failing to initialize only logs, without affecting the Agent's basic heartbeat.
func (a *Agent) setupProviders() {
	if a.rpc == nil {
		return
	}

	// drift baseline store: nginx/cron/stack write-path hooks share one instance (see drift-design.md)
	baseline := rpc.NewDriftBaseline("")

	// 1. SystemProvider always registered
	a.rpc.RegisterProvider(rpc.NewSystemProvider())

	// 1.5 Backup Provider: Linux file packing, zero external dependencies, unconditionally registered (same as
	// detectCapabilities's condition for appending the backup capability)
	if runtime.GOOS == "linux" {
		a.rpc.RegisterProvider(rpc.NewBackupProvider(rpc.BackupConfig{}))
	}

	// 1.6 File Provider: remote file management, Go standard-library implementation, available on all platforms,
	// unconditionally registered (same as detectCapabilities's condition for appending the file capability)
	a.rpc.RegisterProvider(rpc.NewFileProvider())

	// 1.7 SSH Provider: remote SSH key management (for guacd key auth)
	a.rpc.RegisterProvider(rpc.NewSSHProvider(a.config.SSHKeys))

	// 1.8 Job Provider: unified execution channel (jobs-design.md), exec is platform-independent, unconditionally registered
	a.rpc.RegisterProvider(rpc.NewJobProvider())

	// 1.9 OOB Provider: out-of-band fallback actions (WOL wake + three-source probe, UDP egress, zero external
	// dependencies, unconditionally registered, consistent with the oob capability; see oob-openwrt-bootstrap.md slice A/slice B)
	a.rpc.RegisterProvider(rpc.NewOobProvider(nil, nil, nil))

	// 2. register by detected capability
	for _, cap := range a.capabilities {
		switch cap.Type {
		case "docker-api":
			a.registerDockerProvider(cap)
			a.registerStackProvider(cap, baseline)
		case "pve-api":
			a.registerPVEProvider(cap)
		case "openwrt":
			a.registerOpenWrtProvider(cap)
		case "nginx-proxy":
			// Nginx reverse-proxy management (see docs/guide/proxy-design.md)
			np := rpc.NewNginxProvider(rpc.NginxConfig{})
			np.SetBaseline(baseline)
			a.rpc.RegisterProvider(np)
		case "traefik-proxy":
			// Traefik reverse-proxy management (see docs/guide/proxy-design.md M2);
			// the dynamic directory comes from the capability metadata written during the probe phase
			dir, _ := cap.Metadata["dynamicDir"].(string)
			tp := rpc.NewTraefikProvider(dir, nil)
			tp.SetBaseline(baseline)
			a.rpc.RegisterProvider(tp)
		case "cron":
			// Crontab task management (see docs/guide/cron-design.md)
			cp := rpc.NewCronProvider(nil)
			cp.SetBaseline(baseline)
			a.rpc.RegisterProvider(cp)
		case "logs":
			// remote log querying (see docs/guide/logs-design.md); M2 live tailing via
			// the proxy channel (proxyId="logs:<followId>", same shape as the terminal prefix)
			lp := rpc.NewLogsProvider(nil)
			lp.SetSender(func(proxyID string, data []byte) {
				a.proxyHandler.SendMessage(protocol.NewMessage(protocol.MessageTypeProxyData, map[string]interface{}{
					"proxyId": proxyID,
					"connId":  proxyID, // follow has no peer connection; server dispatches by proxyId prefix only
					"data":    data,
				}))
			})
			lp.SetCloser(func(proxyID, reason string) {
				a.proxyHandler.SendClose(proxyID, proxyID, reason)
			})
			a.rpc.RegisterProvider(lp)
		case "drift":
			// drift detection (see docs/guide/drift-design.md); the cron-section check
			// needs the crontab command, reuses the cron capability probe result
			dp := rpc.NewDriftProvider(baseline, rpc.DriftConfig{})
			if a.hasCapability("cron") {
				dp.SetCronRunner()
			}
			a.rpc.RegisterProvider(dp)
		case "overlay":
			// overlay tool observability + M3 write management (see docs/guide/overlay-design.md);
			// after join/leave succeeds, refresh identity via the response payload (M3 D26)
			op := rpc.NewOverlayProvider(nil)
			op.SetOverlayIdentityFn(detector.OverlayIdentity)
			a.rpc.RegisterProvider(op)
		case "hardware-monitor":
			// SMART disk health observability (see docs/guide/disk-health-design.md);
			// a host without smartctl has the provider return available=false, no error
			a.rpc.RegisterProvider(rpc.NewSmartProvider(nil))
		case "firewall":
			// firewall rule-set read-only observability (see docs/guide/firewall-design.md);
			// a host without nft/iptables has the provider return available=false, no error
			a.rpc.RegisterProvider(rpc.NewFirewallProvider(nil))
		case "ddns":
			// public egress IP probing (see docs/guide/ddns-design.md D4)
			a.rpc.RegisterProvider(rpc.NewDDNSProvider(nil))
		case "service":
			// service management (see docs/guide/service-design.md D9/D10): by backend
			// distinguishes systemd / Windows SCM / macOS launchd
			switch cap.Metadata["backend"] {
			case "windows-scm":
				a.rpc.RegisterProvider(rpc.NewWindowsServiceProvider())
			case "launchd":
				a.rpc.RegisterProvider(rpc.NewLaunchdServiceProvider())
			default:
				a.rpc.RegisterProvider(rpc.NewServiceProvider(nil))
			}
		case "nas":
			// NAS storage observability (see docs/guide/nas-design.md)
			a.rpc.RegisterProvider(rpc.NewNasProvider(nil))
		case "virt-libvirt":
			// local libvirt read-only surface (H-B7 slice A): virsh present is only an entry condition;
			// daemon/driver verified by live virt.capabilities connection; no guessing hypervisor/LXC.
			if !rpc.LibvirtAvailable() {
				continue
			}
			a.rpc.RegisterProvider(rpc.NewLibvirtProvider("", nil))
		}
	}
}

// hasCapability whether the given capability is detected
func (a *Agent) hasCapability(t string) bool {
	for _, c := range a.capabilities {
		if c.Type == t {
			return true
		}
	}
	return false
}

// registerDockerProvider registers a Docker Provider
func (a *Agent) registerDockerProvider(cap protocol.Capability) {
	host := cap.Endpoint
	if host == "" {
		host = os.Getenv("DOCKER_HOST")
	}
	if host == "" {
		log.Printf("Skip docker provider: no endpoint detected")
		return
	}

	p, err := rpc.NewDockerProvider(host)
	if err != nil {
		log.Printf("Failed to create docker provider: %v", err)
		return
	}
	a.rpc.RegisterProvider(p)
}

// registerStackProvider registers a Compose Stack Provider.
//
// Additional conditions: docker-api capability carries an explicit endpoint (same as the docker provider
// discipline — no fallback to the default socket when endpoint is missing) + linux/darwin +
// docker compose CLI available + Docker daemon reachable. If any is unmet, skip,
// without affecting container management (design: docs/guide/stack-deploy-design.md).
// the stacks root can be overridden with COCKPIT_STACKS_DIR, default /var/lib/cockpit/stacks.
func (a *Agent) registerStackProvider(cap protocol.Capability, baseline rpc.BaselineRecorder) {
	host := cap.Endpoint
	if host == "" {
		host = os.Getenv("DOCKER_HOST")
	}
	if host == "" {
		log.Printf("Skip stack provider: no endpoint detected")
		return
	}
	// goos: platform snapshot (see agent.go comment), default runtime.GOOS, test-injectable
	// non-linux/darwin platforms override this skip branch
	if g := injectRead(&goos); g != "linux" && g != "darwin" {
		log.Printf("Skip stack provider: unsupported OS %s", runtime.GOOS)
		return
	}
	if !rpc.ComposeAvailable() {
		log.Printf("Skip stack provider: docker compose CLI not available")
		return
	}

	dockerClient, err := docker.NewClient(docker.Config{Host: host, Timeout: 30 * time.Second})
	if err != nil {
		log.Printf("Skip stack provider: connect docker daemon: %v", err)
		return
	}

	sp := rpc.NewStackProvider(rpc.StackConfig{
		Dir:    os.Getenv("COCKPIT_STACKS_DIR"),
		Docker: dockerClient,
	})
	sp.SetBaseline(baseline)
	// task log streaming (P2 ②): reuses the same proxy_data channel as log tailing,
	// proxyId="stacktask:<followId>", server dispatches by prefix (follow has no peer connection)
	sp.SetSender(stackTaskFollowSender(a.proxyHandler))
	sp.SetCloser(stackTaskFollowCloser(a.proxyHandler))
	a.rpc.RegisterProvider(sp)
}

// stackTaskFollowSender / stackTaskFollowCloser data-plane exit for task log follow:
// follow has no peer connection; proxy_data/proxy_close connId equals proxyId,
// server dispatches by the "stacktask:" prefix only (separate named function; wiring is unit-testable).
func stackTaskFollowSender(h *proxy.Handler) func(string, []byte) {
	return func(proxyID string, data []byte) {
		_ = h.SendMessage(protocol.NewMessage(protocol.MessageTypeProxyData, map[string]interface{}{
			"proxyId": proxyID,
			"connId":  proxyID,
			"data":    data,
		}))
	}
}

func stackTaskFollowCloser(h *proxy.Handler) func(string, string) {
	return func(proxyID, reason string) {
		h.SendClose(proxyID, proxyID, reason)
	}
}

// registerPVEProvider registers a PVE Provider
//
// PVE API needs token auth; endpoint is in the capability, but the token must be read from environment variables
// (the capability payload should not contain sensitive credentials).
func (a *Agent) registerPVEProvider(cap protocol.Capability) {
	endpoint := cap.Endpoint
	if endpoint == "" {
		endpoint = os.Getenv("PVE_URL")
	}
	tokenID := os.Getenv("PVE_TOKEN_ID")
	tokenSecret := os.Getenv("PVE_TOKEN_SECRET")

	if endpoint == "" || tokenID == "" || tokenSecret == "" {
		log.Printf("Skip pve provider: missing endpoint or token (PVE_URL/PVE_TOKEN_ID/PVE_TOKEN_SECRET)")
		return
	}

	a.rpc.RegisterProvider(rpc.NewPVEProvider(endpoint, tokenID, tokenSecret))
}

// registerOpenWrtProvider registers an OpenWrt Provider
//
// OpenWrt detector only detects local traits, but HTTP API access needs credentials.
// Credential source: OPENWRT_HOST / OPENWRT_PORT / OPENWRT_USER / OPENWRT_PASS environment variables.
func (a *Agent) registerOpenWrtProvider(cap protocol.Capability) {
	host := os.Getenv("OPENWRT_HOST")
	user := os.Getenv("OPENWRT_USER")
	pass := os.Getenv("OPENWRT_PASS")
	if host == "" || user == "" || pass == "" {
		log.Printf("Skip openwrt provider: missing OPENWRT_HOST/OPENWRT_USER/OPENWRT_PASS")
		return
	}

	port := 443
	if pStr := os.Getenv("OPENWRT_PORT"); pStr != "" {
		if p, err := strconv.Atoi(pStr); err == nil && p > 0 {
			port = p
		}
	}

	a.rpc.RegisterProvider(rpc.NewOpenWrtProvider(host, port, user, pass))
}

// applyVaultNasTargets registration-response bootstrap (vault-design.md V6): the server sends vault nas/
// entries with the registration response (nothing sent when there are none). When a nas provider already exists,
// hot-update targets (vault overrides the env-guided values); otherwise register one — a pure-vault deployment needs no env placeholder.
// the payload is parsed only via JSON shape (parseNasTargets validates); credentials never hit the logs.
func (a *Agent) applyVaultNasTargets(payload map[string]any) {
	raw, ok := payload["nasTargets"]
	if !ok || raw == nil {
		return
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return
	}
	ts := rpc.ParseNasTargetsJSON(string(b))
	if len(ts) == 0 {
		return
	}
	if p := a.rpc.Provider("nas"); p != nil {
		if np, npOK := p.(*rpc.NasProvider); npOK {
			np.SetTargets(ts)
			return
		}
	}
	a.rpc.RegisterProvider(rpc.NewNasProviderWithTargets(nil, ts))
}

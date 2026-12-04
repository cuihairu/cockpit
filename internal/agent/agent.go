package agent

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuihairu/cockpit/core/backoff"
	"github.com/cuihairu/cockpit/core/execlog"
	"github.com/cuihairu/cockpit/core/heartbeat"
	"github.com/cuihairu/cockpit/core/metrics"
	"github.com/cuihairu/cockpit/core/platform"
	"github.com/cuihairu/cockpit/core/register"
	"github.com/cuihairu/cockpit/core/report"
	"github.com/cuihairu/cockpit/internal/agent/detector"
	"github.com/cuihairu/cockpit/internal/agent/rpc"
	"github.com/cuihairu/cockpit/internal/oob/liveness"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/proxy"
	"github.com/gorilla/websocket"
)

// Agent Cockpit Agent
type Agent struct {
	serverURL    string
	conn         *websocket.Conn
	codec        *protocol.Codec
	rpc          *rpc.Handler
	collector    *metrics.Collector // system info collector (core/metrics)
	proxyHandler *proxy.Handler     // proxy handler
	sched        *Scheduler         // RPC admission scheduling (P0 second slice: concurrency cap / priority / admission timeout)
	outbound     chan *protocol.Message
	upstream     *report.Upstream    // unified upstream (core/report: queue consumption / admission gate / serial write-out)
	registrar    *register.Registrar // registration (core/register: ID derivation / message / handshake)
	heartbeats   *heartbeat.Loop     // heartbeat and liveness (core/heartbeat: periodic packet uplink)
	execRecorder *execlog.Recorder   // execution audit (core/execlog: ring + batched uplink, P5b)

	// registration info
	agentID      string
	location     protocol.Location
	capabilities []protocol.Capability

	// startedAt process start time. Reported with heartbeat; Server uses it to compute this run's duration
	startedAt time.Time

	// services local open service surface cache (SSH/RDP/VNC…). Refreshed periodically in background,
	// carried in heartbeat; a stopped service syncs to Server within at most one interval
	servicesMu   sync.RWMutex
	services     []protocol.RemoteServicePayload
	servicesOnce sync.Once

	// state
	mu        sync.RWMutex
	writeMu   sync.Mutex
	connected bool
	// connGen connection generation: incremented on connect success. Snapshotted when messageLoop starts,
	// a stale loop (generation mismatch) exits before reading further or triggering reconnect, avoiding after reconnect
	// tearing down the new connection or concurrent double-read (G1).
	connGen      uint64
	registered   atomic.Bool
	reconnecting atomic.Bool // prevent concurrent reconnect
	ctx          context.Context
	cancel       context.CancelFunc

	// config
	config *Config

	// liveness out-of-band liveness scheduling (OpenWrt bootstrap node slice B): assembled only when a target list is configured
	liveness *liveness.Scheduler
}

// Agent timing parameters. Made package-level variables only so tests can inject them (cov_* tests shorten the wait),
// default values are the production values, behavior unchanged.
var (
	heartbeatInterval   = 30 * time.Second
	reconnectDelay      = 5 * time.Second
	reconnectRetryDelay = 10 * time.Second
	// servicesRefreshInterval service surface refresh period. Detection includes SSH auth method handshake
	// (worst 3s), should not be too frequent; opening/closing SSH/RDP/VNC syncs within at most one interval.
	// heartbeat (30s) only carries the cached value; detection is off the critical path.
	servicesRefreshInterval = 5 * time.Minute
	// execlogFlushInterval execution-audit batched uplink period (core/execlog): the execution surface
	// is a low-frequency event (manual operation / task-triggered), 30s batching is enough; there is also a final Flush on shutdown.
	execlogFlushInterval = 30 * time.Second
)

// goos runtime platform snapshot, defaults to runtime.GOOS; production behavior identical to reading runtime.GOOS
// directly. Making it a var is a minimal-coverage surgery: detectCapabilities's windows/darwin
// branch and registerStackProvider's non-linux/darwin skip branch are fixed at compile time by GOOS
// and are never reachable on Linux CI; making it an unexported package-level var lets same-package tests inject
// platform values covering these branches. Risk assessment: at runtime only tests write; readers detectCapabilities
// (Start) and registerStackProvider (register——running on the reconnect background
// goroutine, not only test goroutine sync calls), so reads/writes go through injectRead/
// injectSwap (see inject.go; the original assessment “background never reads, no data race” was disproved by CI race
// in practice).
var goos = runtime.GOOS

// machineIDFn machine id read (the indirect layer after core/platform's compile-time assembly; package-level
// var for existing tests to inject, same precedent as machineIDPath/goos)
var machineIDFn = func() string {
	return platformMachineID(platform.Current())
}

// platformMachineID platform implementation default (not assembled) returns empty string, caller falls back
// hostname+random (same as machineID empty-string semantics). Splitting into its own function makes the nil branch directly testable
// ——after select_<goos>.go is assembled at compile time, Current() is always non-nil in production and test binaries.
func platformMachineID(h platform.Host) string {
	if h == nil {
		return ""
	}
	return h.MachineID()
}

// Config Agent configuration
type Config struct {
	ServerURL string                 `json:"server_url"`
	AgentID   string                 `json:"agent_id,omitempty"`
	Secret    string                 `json:"secret,omitempty"` // Agent auth secret
	Region    string                 `json:"region,omitempty"`
	Zone      string                 `json:"zone,omitempty"`
	Labels    map[string]interface{} `json:"labels,omitempty"`
	Bias      int                    `json:"bias,omitempty"`     // multi-agent offset on the same machine, default 0
	Metadata  map[string]interface{} `json:"metadata,omitempty"` // custom metadata key-value
	SSHKeys   string                 `json:"ssh_keys,omitempty"` // SSH key directory, default ~/.ssh/
	// Version binary version (injected by cmd/cockpit-agent's version),
	// reported with registration; shown in the Server-side host list
	Version string `json:"version,omitempty"`
	// LivenessTargets out-of-band liveness targets (OpenWrt bootstrap node slice B): after configuration, the agent
	// periodically runs ARP/ICMP/TCP three-source detection against the targets and pushes liveness_report
	LivenessTargets []liveness.Target `json:"liveness_targets,omitempty"`
	// LivenessPorts global TCP probe port list, backfilled into targets that do not declare their own ports
	LivenessPorts []int `json:"liveness_ports,omitempty"`
	// LivenessIntervalSeconds liveness period (seconds), <=0 uses liveness.DefaultInterval
	LivenessIntervalSeconds int `json:"liveness_interval_seconds,omitempty"`
	// RPC scheduling resource isolation (P0 second slice, see docs/design/agent-scheduling-isolation.md):
	// concurrency cap and admission wait budget (seconds). <=0 uses defaults (scheduler.go Default*).
	RPCMaxConcurrent         int `json:"rpc_max_concurrent,omitempty"`
	RPCMaxHighConcurrent     int `json:"rpc_max_high_concurrent,omitempty"`
	RPCAdmissionTimeoutS     int `json:"rpc_admission_timeout_s,omitempty"`
	RPCHighAdmissionTimeoutS int `json:"rpc_high_admission_timeout_s,omitempty"`
}

// NewAgent create a new Agent
func NewAgent(cfg Config) *Agent {
	ctx, cancel := context.WithCancel(context.Background())

	a := &Agent{
		serverURL:    cfg.ServerURL,
		codec:        protocol.NewCodec(),
		rpc:          rpc.NewHandler(),
		collector:    metrics.NewCollector(),
		proxyHandler: proxy.NewHandler(),
		sched: NewScheduler(cfg.RPCMaxConcurrent, cfg.RPCMaxHighConcurrent,
			time.Duration(cfg.RPCAdmissionTimeoutS)*time.Second,
			time.Duration(cfg.RPCHighAdmissionTimeoutS)*time.Second),
		outbound:     make(chan *protocol.Message, 1024),
		capabilities: []protocol.Capability{},
		startedAt:    time.Now(),
		ctx:          ctx,
		cancel:       cancel,
		config:       &cfg,
	}
	// unified upstream assembly (core/report): the queue is still owned by Agent (observable in tests),
	// connection facts / registration gate / write-failure handling injected
	a.upstream = report.New(ctx, a.outbound, a.codec,
		func() *websocket.Conn {
			a.mu.RLock()
			defer a.mu.RUnlock()
			return a.conn
		},
		&a.writeMu,
		func() bool { return a.registered.Load() },
		func() {
			a.registered.Store(false)
			go a.reconnect()
		})
	// registration assembly (core/register): platform facts (machine-id/IP/virtualization)
	// and transport injected; ID derivation / message / handshake in core
	a.registrar = register.New(
		register.Config{
			AgentID:  cfg.AgentID,
			Bias:     cfg.Bias,
			Secret:   cfg.Secret,
			Region:   cfg.Region,
			Zone:     cfg.Zone,
			Labels:   cfg.Labels,
			Metadata: cfg.Metadata,
			Version:  cfg.Version,
		},
		register.Facts{
			MachineID:      func() string { return injectRead(&machineIDFn)() },
			PublicIP:       func() string { return publicIP() },
			LocalIPs:       func() []string { return localIPs() },
			Virtualization: func() interface{} { return DetectVirtualization() },
		},
		func(m *protocol.Message) error { return a.upstream.WriteNow(m) },
		func() (*protocol.Message, error) {
			// snapshot conn under lock: Stop/reconnect can concurrently set it to nil,
			// a bare read would pass nil into ReadMessage causing a null-pointer panic (observed by CI race)
			a.mu.RLock()
			conn := a.conn
			a.mu.RUnlock()
			if conn == nil {
				return nil, fmt.Errorf("agent not connected")
			}
			return a.codec.ReadMessage(conn)
		},
		func() { a.registered.Store(true) },
		// registration response payload: server delivers vault NAS target guidance with the response (vault-design.md V6)
		a.applyVaultNasTargets)
	// heartbeat assembly (core/heartbeat): snapshot facts injected, interval read from the package-level
	// var at Run time (test injection convention unchanged)
	a.heartbeats = heartbeat.New(ctx, heartbeat.Options{
		AgentID:   func() string { return a.agentID },
		StartedAt: a.startedAtOrNow,
		Services:  a.cachedServices,
		SystemInfo: func() interface{} {
			if a.collector == nil {
				return nil
			}
			return a.collector.CollectBasic()
		},
		Registered: func() bool { return a.registered.Load() },
		Send:       a.upstream.Enqueue,
		OnSendFail: func() { go a.reconnect() },
	})
	// execution-audit assembly (core/execlog): single instrumentation point in router Handle, batched through the unified upstream
	a.execRecorder = execlog.New(execlog.DefaultCapacity, a.upstream.Enqueue)
	// out-of-band liveness scheduling (OpenWrt bootstrap node slice B): assembled only when a target list is configured,
	// pushed through the upstream queue (dropped per queue policy when unregistered/full, does not affect heartbeat)
	a.liveness = newLivenessScheduler(cfg, a.sendMessage)
	a.rpc.SetExecLogger(a.execRecorder)
	return a
}

// startedAtOrNow process start time (zero-value fallback to now, for test constructs that do not go through NewAgent)
func (a *Agent) startedAtOrNow() time.Time {
	if a.startedAt.IsZero() {
		return time.Now()
	}
	return a.startedAt
}

// cachedServices service surface cache snapshot
func (a *Agent) cachedServices() []protocol.RemoteServicePayload {
	a.servicesMu.RLock()
	defer a.servicesMu.RUnlock()
	out := make([]protocol.RemoteServicePayload, len(a.services))
	copy(out, a.services)
	return out
}

// setServices write into the service surface cache
func (a *Agent) setServices(services []protocol.RemoteServicePayload) {
	a.servicesMu.Lock()
	a.services = services
	a.servicesMu.Unlock()
}

// detectServicesFn service surface detection (package-level var for test injection, same precedent as goos/machineIDFn
// precedent: real detection has second-level SSH handshake latency, test injection uses instant stubs for determinism)
var detectServicesFn = func() []protocol.RemoteServicePayload {
	return detector.NewRemoteServiceDetector().DetectServices()
}

// refreshServices re-detect the local service surface and update the cache. Detection takes seconds (SSH auth
// method handshake), so it runs in a background loop and does not block heartbeat.
func (a *Agent) refreshServices() {
	services := injectRead(&detectServicesFn)()
	a.setServices(services)
	log.Printf("Remote services refreshed: %d protocol(s) open", len(services))
}

// servicesRefreshLoop periodically re-detect the service surface
func (a *Agent) servicesRefreshLoop() {
	ticker := time.NewTicker(injectRead(&servicesRefreshInterval))
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			a.refreshServices()
		case <-a.ctx.Done():
			return
		}
	}
}

// Start start the Agent
func (a *Agent) Start() error {
	log.Printf("Starting Cockpit Agent...")

	// 0. ensure SSH keys exist (generate automatically if missing)
	if keyPath, err := proxy.EnsureSSHKeys(a.config.SSHKeys); err != nil {
		log.Printf("SSH key setup warning: %v", err)
	} else {
		log.Printf("SSH key ready: %s", keyPath)
	}

	// 1. run capability detection
	log.Printf("Running capability detection...")
	a.capabilities = a.detectCapabilities()
	log.Printf("Detected %d capabilities", len(a.capabilities))
	for _, cap := range a.capabilities {
		log.Printf("  - %s: %s", cap.Type, cap.Endpoint)
	}

	// 1.5 register RPC Providers by capability
	a.setupProviders()

	// 1.6 service surface initial value: carry a baseline in the registration message (detection includes SSH handshake,
	// done before connect, so registration carries real results), background loop keeps refreshing
	a.servicesOnce.Do(a.refreshServices)

	// 2. connect to Server
	if err := a.connect(); err != nil {
		// when SIGTERM lands during the connect/register window Stop has already cancelled ctx: a failure at this point
		// is part of the shutdown process, not an error (otherwise systemd stop occasionally records failed)
		if a.ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("connect failed: %w", err)
	}

	// 3. register
	if err := a.register(); err != nil {
		if a.ctx.Err() != nil {
			return nil
		}
		a.closeCurrentConn()
		return fmt.Errorf("register failed: %w", err)
	}

	// 4. start the unified send loop and heartbeat
	go a.writeLoop()
	go a.heartbeatLoop()
	go a.servicesRefreshLoop()
	go a.execRecorder.Run(a.ctx, execlogFlushInterval)
	go a.livenessLoop()

	// 5. start the message loop
	go a.messageLoop()

	log.Printf("Agent started successfully")

	// wait for exit
	<-a.ctx.Done()
	return nil
}

// Stop stop the Agent
func (a *Agent) Stop() {
	a.cancel()
	if a.proxyHandler != nil {
		a.proxyHandler.Stop()
	}
	a.closeCurrentConn()
}

// connect connect to the Server
func (a *Agent) connect() error {
	log.Printf("Connecting to %s...", a.serverURL)

	dialer := *websocket.DefaultDialer // value copy; the global singleton must not be modified (concurrent Dial data race)
	dialer.HandshakeTimeout = 10 * time.Second

	// WebSocket relies on the HTTP/1.1 Upgrade mechanism; when wss:// negotiates to
	// HTTP/2 via ALPN, a reverse proxy (such as nginx) strips the Connection/Upgrade headers,
	// causing the handshake to fail (400 Bad Request). Force TLS to negotiate only HTTP/1.1.
	if dialer.TLSClientConfig == nil {
		dialer.TLSClientConfig = &tls.Config{}
	}
	dialer.TLSClientConfig.NextProtos = []string{"http/1.1"}

	conn, _, err := dialer.Dial(a.serverURL, nil)
	if err != nil {
		return err
	}

	a.mu.Lock()
	a.conn = conn
	a.connected = true
	a.connGen++
	a.registered.Store(false)
	a.mu.Unlock()

	// start the proxy handler
	a.proxyHandler.SetSendFunc(a.sendMessage)
	a.proxyHandler.SetKeyDir(a.config.SSHKeys)
	a.proxyHandler.Start(conn)

	log.Printf("Connected to server")
	return nil
}

func (a *Agent) closeCurrentConn() {
	a.mu.Lock()
	conn := a.conn
	a.conn = nil
	a.connected = false
	a.registered.Store(false)
	a.mu.Unlock()

	if conn != nil {
		_ = conn.Close()
	}
}

// sendMessage put business messages into the unified send queue (core/report).
// Gorilla WebSocket does not allow concurrent writers on the same connection, so all Agent sub-module writes must go through writeLoop.
func (a *Agent) sendMessage(msg *protocol.Message) error {
	return a.upstream.Enqueue(msg)
}

// writeToConn write directly without the queue (first registration packet), core/report serializes it
func (a *Agent) writeToConn(msg *protocol.Message) error {
	return a.upstream.WriteNow(msg)
}

// writeLoop unified upstream consumption loop (core/report: admission gate + serial write-out + write-failure reconnect)
func (a *Agent) writeLoop() {
	a.upstream.Run()
}

// waitRegistered registration admission gate (core/report 100ms polling)
func (a *Agent) waitRegistered() error {
	return report.WaitRegistered(a.ctx, func() bool { return a.registered.Load() })
}

// detectCapabilities detect capabilities
func (a *Agent) detectCapabilities() []protocol.Capability {
	var capabilities []protocol.Capability

	detectors := detector.All()
	log.Printf("Running %d detectors...", len(detectors))

	// sort by priority
	sort.Slice(detectors, func(i, j int) bool {
		return detectors[i].Priority() < detectors[j].Priority()
	})

	for _, d := range detectors {
		log.Printf("Running detector: %s (priority: %d)", d.Name(), d.Priority())
		cap, err := d.Detect()
		if err != nil {
			log.Printf("  Detector %s failed: %v", d.Name(), err)
		} else if cap != nil {
			log.Printf("  Detected: %s", cap.Type)
			capabilities = append(capabilities, *cap)
		} else {
			log.Printf("  Not detected: %s", d.Name())
		}
	}

	// backup capability: Linux file packaging has zero external dependencies, no dedicated detector needed;
	// metadata carries rclone availability (M2 D23: a prerequisite for remote push execution)
	if runtime.GOOS == "linux" {
		capabilities = append(capabilities, protocol.Capability{
			Type:    "backup",
			Version: "1",
			Metadata: map[string]interface{}{
				"maxTasks": rpc.BackupMaxTasks,
				"rclone":   rpc.RcloneAvailable(),
			},
		})
	}

	// file capability: remote file management, standard-library implementation available on all platforms, no detector needed
	capabilities = append(capabilities, protocol.Capability{
		Type:    "file",
		Version: "1",
		Metadata: map[string]interface{}{
			"maxReadChunk":  rpc.FileReadChunkLimit(),
			"maxWriteChunk": rpc.FileWriteChunkLimit(),
		},
	})

	// nginx-proxy capability: detect the nginx executable and version (see proxy-design.md D8)
	if version, ok := rpc.DetectNginx(); ok {
		capabilities = append(capabilities, protocol.Capability{
			Type:     "nginx-proxy",
			Version:  "1",
			Metadata: map[string]interface{}{"version": version},
		})
	}

	// traefik-proxy capability: detect Traefik file provider dynamic directory
	// (see proxy-design.md M2 D12; does not depend on the traefik binary, containerized hosts
	// where the directory is the source of truth), directory goes into metadata for provider initialization
	if dir, ok := rpc.DetectTraefik(); ok {
		capabilities = append(capabilities, protocol.Capability{
			Type:     "traefik-proxy",
			Version:  "1",
			Metadata: map[string]interface{}{"dynamicDir": dir},
		})
	}

	// cron capability: detect the crontab command (see cron-design.md D7)
	if rpc.DetectCron() {
		capabilities = append(capabilities, protocol.Capability{
			Type:    "cron",
			Version: "1",
		})
	}

	// logs capability: at least one of journalctl or docker available (see logs-design.md D3)
	if rpc.LogsAvailable() {
		capabilities = append(capabilities, protocol.Capability{
			Type:    "logs",
			Version: "1",
		})
	}

	// drift capability: nginx-proxy / traefik-proxy / cron / docker-api
	// (stack) any present, only then is drift detection on a hookable management write path meaningful
	// (see drift-design.md D9)
	for _, c := range capabilities {
		if c.Type == "nginx-proxy" || c.Type == "traefik-proxy" || c.Type == "cron" || c.Type == "docker-api" {
			capabilities = append(capabilities, protocol.Capability{
				Type:    "drift",
				Version: "1",
			})
			break
		}
	}

	// ddns capability: public egress IP detection, standard-library outbound HTTP implementation on all platforms
	// available, no detector needed (same precedent as file capability, see ddns-design.md D4)
	capabilities = append(capabilities, protocol.Capability{
		Type:    "ddns",
		Version: "1",
	})

	// service capability: Windows SCM and macOS launchd are always available (D9/D10);
	// other platforms use systemd detection (systemctl + /run/systemd/system, see
	// service-design.md D2), containers and non-systemd platforms auto-skip
	switch {
	case goos == "windows": // goos: platform snapshot (see its comment), default runtime.GOOS
		capabilities = append(capabilities, protocol.Capability{
			Type:    "service",
			Version: "2",
			Metadata: map[string]interface{}{
				"backend": "windows-scm",
			},
		})
	case injectRead(&goos) == "darwin":
		capabilities = append(capabilities, protocol.Capability{
			Type:    "service",
			Version: "2",
			Metadata: map[string]interface{}{
				"backend": "launchd",
			},
		})
	case rpc.DetectSystemd():
		capabilities = append(capabilities, protocol.Capability{
			Type:    "service",
			Version: "2",
			Metadata: map[string]interface{}{
				"backend": "systemd",
			},
		})
	}

	// nas capability: software RAID (/proc/mdstat) or any storage tool present
	// (see nas-design.md D4), pure-container minimal systems auto-skip
	if rpc.DetectNas() {
		capabilities = append(capabilities, protocol.Capability{
			Type:    "nas",
			Version: "1",
		})
	}

	// oob capability: out-of-band fallback action surface (WOL magic packet send, UDP egress with zero external dependencies,
	// available on all platforms, no detector needed; see oob-openwrt-bootstrap.md slice A)
	capabilities = append(capabilities, protocol.Capability{
		Type:    "oob",
		Version: "1",
	})

	// virt-libvirt capability: first slice of the local libvirt read-only surface. Only declares the presence of virsh
	// entrypoint, does not guess daemon/driver from it; real hypervisor/LXC detection is done by
	// the virt.capabilities RPC against the daemon connection.
	//
	// access-state contract (P0 Agent first slice, 2026-11-21): this slice is read-only → Access=readonly
	// (read_only metadata kept for backward compat, authoritative field is Access). The libvirt write slice
	// must move virt-libvirt into the write surface and set writable explicitly here.
	if rpc.LibvirtAvailable() {
		capabilities = append(capabilities, protocol.Capability{
			Type:    "virt-libvirt",
			Version: "1",
			Access:  protocol.CapabilityReadonly,
			Metadata: map[string]interface{}{
				"read_only": true,
			},
		})
	}

	// access-state contract closeout: fill in default Access by capability type (explicitly declared entries keep
	// their original value); uncategorized/unknown capabilities default to readonly (fail-closed).
	return withCapabilityAccess(capabilities)
}

// register register to Server (core/register: ID derivation / message / handshake; ID and location
// fall back to Agent fields for heartbeat reuse——heartbeat is gated by registered, read only on success)
func (a *Agent) register() error {
	id, loc, err := a.registrar.Register(a.startedAtOrNow(), a.capabilities, a.cachedServices())
	// ID/location are already derived and set even on failure (original semantics: assigned before the first packet is written, still readable after failure)
	a.agentID = id
	a.location = loc
	return err
}

// heartbeatLoop heartbeat loop (core/heartbeat: interval read from the package-level var at Run time)
func (a *Agent) heartbeatLoop() {
	a.heartbeats.Run(injectRead(&heartbeatInterval))
}

// livenessLoop out-of-band liveness scheduling loop (OpenWrt bootstrap node slice B): no-op when no target list is configured
// when configured, periodically detect and push, exit on agent ctx cancel.
func (a *Agent) livenessLoop() {
	if a.liveness == nil {
		return
	}
	a.liveness.Run(a.ctx)
}

// sendHeartbeat send heartbeat (core/heartbeat: silently skip when unregistered, failure triggers reconnect)
func (a *Agent) sendHeartbeat() {
	a.heartbeats.Beat()
}

// messageLoop message loop
func (a *Agent) messageLoop() {
	a.mu.RLock()
	gen := a.connGen
	a.mu.RUnlock()

	for {
		select {
		case <-a.ctx.Done():
			return
		default:
		}

		a.mu.RLock()
		conn := a.conn
		curGen := a.connGen
		a.mu.RUnlock()

		if conn == nil {
			time.Sleep(1 * time.Second)
			continue
		}

		// connection generation mismatch: reconnect has already established a new connection (or this loop had not
		// started yet), this loop is a stale generation and must exit, not read the new connection again (otherwise
		// concurrent double-read with the new-generation messageLoop), nor trigger reconnect.
		if gen != curGen {
			return
		}

		msg, err := a.codec.ReadMessage(conn)
		if err != nil {
			a.mu.RLock()
			curGen = a.connGen
			a.mu.RUnlock()
			if gen != curGen {
				// the read failure originates from the replaced old connection; the new connection is managed by the new-generation loop.
				return
			}
			log.Printf("Read message failed: %v", err)
			go a.reconnect()
			return
		}

		// re-check the generation after a successful read: reconnect may have switched generations during the read
		// (closeCurrentConn→connect), at which point this frame must not be handed to a possibly
		// already-stale handler state, and double-read avoided.
		a.mu.RLock()
		curGen = a.connGen
		a.mu.RUnlock()
		if gen != curGen {
			return
		}

		a.handleMessage(msg)
	}
}

// handleMessage handle the message
func (a *Agent) handleMessage(msg *protocol.Message) {
	log.Printf("Received message: %s", msg.Type)

	switch msg.Type {
	case protocol.MessageTypePing:
		a.handlePing(msg)
	case protocol.MessageTypeRPCRequest:
		// concurrent dispatch (M2c C2): messageLoop's single goroutine runs serially——while job.exec blocks
		// (up to 300s) no subsequent frame (including job.cancel) can be read. RPC responses are keyed by message ID
		// (pending response maps do not interfere), sendMessage→upstream.Enqueue
		// is already goroutine-safe (writeLoop serializes writes), concurrent dispatch does not break the existing contract.
		go a.handleRPCRequest(msg)
	case protocol.MessageTypeHeartbeat:
		// heartbeat response
		log.Printf("Heartbeat acknowledged")
	case protocol.MessageTypeProxyNew:
		a.proxyHandler.HandleProxyNew(msg)
	case protocol.MessageTypeProxyData:
		a.proxyHandler.HandleProxyData(msg)
	case protocol.MessageTypeProxyClose:
		a.proxyHandler.HandleProxyClose(msg)
	default:
		log.Printf("Unknown message type: %s", msg.Type)
	}
}

// handlePing handle Ping
func (a *Agent) handlePing(msg *protocol.Message) {
	resp := protocol.NewMessage(protocol.MessageTypeHeartbeat, map[string]any{
		"status":     "pong",
		"serverTime": time.Now().Unix(),
	})
	resp.ID = msg.ID

	if err := a.sendMessage(resp); err != nil {
		log.Printf("Send ping response failed: %v", err)
	}
}

// handleRPCRequest handle RPC request
func (a *Agent) handleRPCRequest(msg *protocol.Message) {
	log.Printf("RPC request: %v", msg.Payload)

	// admission scheduling (P0 second slice, see docs/design/agent-scheduling-isolation.md):
	// concurrency cap + priority lane + admission timeout budget. Admission failure is that request's business error
	// (error response), it does not disconnect, does not affect other requests or later RPCs.
	method, _ := msg.Payload["method"].(string)
	release, err := a.sched.Acquire(a.ctx, method)
	if err != nil {
		log.Printf("RPC admission rejected (%s): %v", method, err)
		a.sendRPCError(msg, err)
		return
	}
	defer release()

	// use the RPC handler
	resp, err := a.rpc.Handle(msg)
	if err != nil {
		log.Printf("RPC error: %v", err)
		a.sendRPCError(msg, err)
		return
	}

	if err := a.sendMessage(resp); err != nil {
		log.Printf("Send RPC response failed: %v", err)
	}
}

// sendRPCError send an RPC-layer error response (status=error, linked to the request ID).
// an RPC-layer error is not a protocol error; a send failure only logs (the peer connection may already be closed).
func (a *Agent) sendRPCError(msg *protocol.Message, rpcErr error) {
	resp := protocol.NewMessage(protocol.MessageTypeRPCResponse, map[string]any{
		"status": "error",
		"error":  rpcErr.Error(),
	})
	resp.ID = msg.ID
	if err := a.sendMessage(resp); err != nil {
		log.Printf("Send RPC response failed: %v", err)
	}
}

// reconnect reconnect
// use atomic CAS to prevent heartbeat/messageLoop from concurrently triggering multiple reconnect loops
func (a *Agent) reconnect() {
	if !a.reconnecting.CompareAndSwap(false, true) {
		log.Printf("Reconnect already in progress, skipping")
		return
	}
	defer a.reconnecting.Store(false)

	log.Printf("Attempting to reconnect...")

	a.closeCurrentConn()

	// reconnect after waiting: wait reconnectDelay first, on failure always retry with reconnectRetryDelay
	// (core/backoff unified knob, Initial/Max mapped with same semantics——the sequence
	// 5s,10s,10s… matches the original two-phase fixed timing); the wait is interruptible by ctx
	it := backoff.Start(backoff.Policy{Initial: reconnectDelay, Max: reconnectRetryDelay})
	for {
		if !backoff.Wait(a.ctx, it.Next()) {
			return
		}

		if err := a.connect(); err != nil {
			log.Printf("Reconnect failed: %v", err)
			continue
		}

		if err := a.register(); err != nil {
			log.Printf("Re-register failed: %v", err)
			a.closeCurrentConn()
			continue
		}

		log.Printf("Reconnected successfully")
		go a.messageLoop()
		return
	}
}

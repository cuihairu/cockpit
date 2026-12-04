package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/cloud"
	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/dns"
	"github.com/cuihairu/cockpit/internal/notification"
	"github.com/cuihairu/cockpit/internal/oob"
	"github.com/cuihairu/cockpit/internal/overlay"
	"github.com/cuihairu/cockpit/internal/probe"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/proxy/mgr"
	"github.com/cuihairu/cockpit/internal/storage"
	inventorysync "github.com/cuihairu/cockpit/internal/sync"
	"github.com/cuihairu/cockpit/internal/vault"
	"github.com/gorilla/websocket"
)

// CallAgent timeout parameters. The package-level variables exist only for test injection (cov_* tests shorten the waits);
// the defaults are the production values, behavior unchanged.
var (
	callAgentSendTimeout = 5 * time.Second
	callAgentTimeout     = 30 * time.Second
)

// Server WebSocket server
type Server struct {
	addr           string
	registry       *Registry
	codec          *protocol.Codec
	db             *storage.DB
	auth           *auth.Service
	audit          *audit.Logger
	proxyMgr       *mgr.Manager
	notifier       *notification.Service
	remoteSessions *RemoteSessionManager
	ticketMgr      *TicketManager
	loginLimiter   *loginAttemptLimiter
	inventorySync  *inventorysync.Manager
	probeRunner    *probe.Runner
	dns            dns.Provider
	acme           AcmeIssuer
	acmeDNSConfig  func() AcmeDNSConfig
	overlayZT      *overlay.ZeroTierClient
	overlayTS      *overlay.TailscaleClient
	cloudProviders *cloud.Registry
	cfg            *config.Config
	upgrader       websocket.Upgrader
	// cloudSyncTTL TTL cache for discovery sync on the read path (review finding :261: GET instances
	// called the vendor synchronously on every read, amplifying the read path into network writes). Tests can inject a smaller TTL.
	cloudSyncTTL *cloudSyncTTLCache
	// cloudProviderFn test injection point: replaces the real adapter construction (production uses cloudProvider).
	cloudProviderFn func(account *storage.CloudAccount) (cloud.Provider, error)

	mu     sync.RWMutex
	ctx    context.Context
	cancel context.CancelFunc

	// bgWG tracks the background sweep loops and in-flight background tasks (started via goBg); Shutdown,
	// after cancel, first waits for all of them to exit before closing the DB: a loop only exits in the
	// ctx.Done branch of its own select; when canceled mid-sweep it keeps running to the end of that round, and without waiting
	// it would hit the already-closed DB ("database is closed"), and tests would also race with
	// t.TempDir's RemoveAll (journal/subdirectories written by the sweep appearing mid-deletion
	// -> "directory not empty").
	// bgMu protects bgWG.Add and bgClosed: after closing has started, new tasks are no longer counted
	// (avoiding Add racing with Wait and panicking); tasks still run but do not block teardown.
	bgWG     sync.WaitGroup
	bgMu     sync.Mutex
	bgClosed bool

	// backupTrackWG tracks in-flight backup-task tracking goroutines (tests wait for them to exit
	// before injecting backupTrackInterval, ensuring restoring the default value is not a data race)
	backupTrackWG sync.WaitGroup

	// vaultProvider credential-vault provider (vault-design.md V7; NAS/external endpoint
	// credential entry points will gradually be migrated to this instance)
	vaultProvider vault.Provider

	// livenessStore latest in-memory state of out-of-band liveness (oob-openwrt-bootstrap.md piece B:
	// agents push liveness_report; queries go through GET /api/oob/liveness)
	livenessStore *livenessStore
	oobProviders  *oob.Registry
}

// logFatalf injection point: NewServer startup defenses (bad DB path/weak password/production key check) terminate the
// process with log.Fatal; tests intercept with a panic sentinel and assert via recover.
var logFatalf = log.Fatalf

// storageValidateKey injection point: the production key check depends on the environment; tests control its failure.
var storageValidateKey = storage.ValidateKey

// goBg starts a background task inside bgWG. The shutdown flow (Shutdown) waits for all of them to exit before
// closing the DB, so every in-flight task that writes the DB/files starts from here. After shutdown has started tasks
// still run but are no longer counted (bgClosed), neither panicking nor holding up teardown.
func (s *Server) goBg(fn func()) {
	s.bgMu.Lock()
	track := !s.bgClosed
	if track {
		s.bgWG.Add(1)
	}
	s.bgMu.Unlock()
	go func() {
		if track {
			defer s.bgWG.Done()
		}
		fn()
	}()
}

// NewServer creates a new server
func NewServer(cfg *config.Config) *Server {
	cfg = config.Normalize(cfg)
	applyAgentExpireEnv(cfg)
	ctx, cancel := context.WithCancel(context.Background())

	// open the database (config.Normalize already guarantees Path is non-empty)
	db, err := storage.Open(storage.Config{Path: cfg.Database.Path})
	if err != nil {
		logFatalf("Failed to open database: %v", err)
	}

	// auditor (the vault provider hook and Server share the same instance)
	auditLogger := audit.NewLogger(db)

	// credential-vault provider (vault-design.md V4/V7): defaults to local; an unknown provider fails at startup
	vaultProvider, err := initVault(cfg.Vault, db, auditLogger)
	if err != nil {
		logFatalf("Failed to init vault: %v", err)
	}

	// vault secret reference resolution (vault-design.md V6 second wave): vault:<path> entries in the
	// yaml are swapped for plaintext in one pass (only into the in-memory config); on failure startup terminates immediately
	if err := applyVaultSecretRefs(cfg, vaultProvider); err != nil {
		logFatalf("Failed to resolve vault secret refs: %v", err)
	}

	authService := auth.NewService(db, auth.Options{
		Secret:     cfg.JWT.Secret,
		Expiration: cfg.JWT.Expiration,
	})

	// initialize the multi-channel notification service (herald/ntfy/webhook/telegram; an empty implementation when not enabled)
	notifier := notification.NewService(cfg.Notification)

	// check the TOTP encryption key
	if storage.IsUsingDefaultKey() {
		log.Println("WARNING: Using default TOTP encryption key. This is insecure for production!")
		log.Println("Please set TOTP_ENCRYPTION_KEY environment variable with a strong random key.")
	}
	// enforce key validation in production mode (can be enabled via the PRODUCTION=true environment variable)
	if os.Getenv("PRODUCTION") == "true" {
		if err := storageValidateKey(); err != nil {
			logFatalf("SECURITY ERROR: %v", err)
		}
	}

	// build the server address
	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)

	return &Server{
		addr:           addr,
		registry:       NewRegistry(),
		codec:          protocol.NewCodec(),
		db:             db,
		auth:           authService,
		audit:          auditLogger,
		vaultProvider:  vaultProvider,
		proxyMgr:       mgr.NewManager(nil, db), // ServerInterface will be set in Start
		notifier:       notifier,
		remoteSessions: NewRemoteSessionManager(),
		ticketMgr:      NewTicketManager(),
		loginLimiter:   newLoginAttemptLimiter(),
		livenessStore:  newLivenessStore(),
		oobProviders:   newOOBRegistry(),
		cloudProviders: cloud.NewRegistry(),
		cloudSyncTTL:   newCloudSyncTTLCache(30 * time.Second),
		cfg:            cfg,
		upgrader: websocket.Upgrader{
			CheckOrigin:     isOriginAllowed,
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
		},
		ctx:    ctx,
		cancel: cancel,
	}
}

// Start starts the server
func (s *Server) Start() error {
	// set up the email configuration
	auth.SetEmailConfig(s.cfg.Email)

	// initialize the admin user
	adminUser := getEnv("ADMIN_USERNAME", "admin")
	adminPass := os.Getenv("ADMIN_PASSWORD")

	// require a password to be set
	if adminPass == "" {
		logFatalf("%s", "SECURITY ERROR: ADMIN_PASSWORD environment variable is required for production use. Please set a strong password and restart.")
	}

	// validate password strength
	if len(adminPass) < 8 {
		logFatalf("%s", "SECURITY ERROR: ADMIN_PASSWORD must be at least 8 characters long")
	}

	// check against common weak passwords
	weakPasswords := []string{"password", "12345678", "admin123", "qwerty123", "abcdef12"}
	for _, weak := range weakPasswords {
		if adminPass == weak {
			logFatalf("SECURITY ERROR: ADMIN_PASSWORD is too weak (cannot use common password '%s')", weak)
		}
	}

	if err := auth.InitAdmin(s.db, adminUser, adminPass); err != nil {
		log.Printf("Warning: Failed to init admin user: %v", err)
	} else {
		log.Printf("Admin user initialized: %s", adminUser)
	}

	mux := http.NewServeMux()

	// set the proxy manager's ServerInterface
	s.proxyMgr = mgr.NewManager(s, s.db)

	// start the proxy manager (starts the enabled proxies)
	if err := s.proxyMgr.Start(); err != nil {
		log.Printf("Failed to start proxy manager: %v", err)
	}

	if err := s.startInventorySync(); err != nil {
		return fmt.Errorf("start inventory sync: %w", err)
	}

	// start automatic health probes (5-minute interval)
	s.startProbeRunner()

	// DNS management client (nil when credentials are unconfigured; the API uniformly guides with 503; providers are
	// dispatched by dns.provider, sharing the same key set as ACME, see dns-design.md D11)
	s.dns = dns.New(s.cfg.DNS.Provider,
		s.cfg.DNS.Cloudflare.APIToken, s.cfg.DNS.DNSPod.LoginToken,
		s.cfg.DNS.AliDNS.AccessKey, s.cfg.DNS.AliDNS.SecretKey)
	if s.dns != nil {
		log.Print("DNS provider enabled: ", s.dnsProviderName())
	}

	// ACME issuer (lego DNS-01, provider dispatched by dns.provider, see acme-design.md D4/D13)
	s.acmeDNSConfig = func() AcmeDNSConfig { return newAcmeDNSConfig(s.cfg) }
	s.acme = NewLegoIssuer(s.db, s.acmeDNSConfig)

	// overlay cloud management-plane client (nil when credentials are unconfigured; the API uniformly guides with 503, D11/D12)
	if s.cfg.Overlay != nil {
		if s.cfg.Overlay.ZeroTier != nil && s.cfg.Overlay.ZeroTier.APIToken != "" {
			s.overlayZT = overlay.NewZeroTier(s.cfg.Overlay.ZeroTier.APIToken)
			log.Print("Overlay cloud management enabled: zerotier")
		}
		if s.cfg.Overlay.Tailscale != nil && s.cfg.Overlay.Tailscale.APIToken != "" {
			s.overlayTS = overlay.NewTailscale(s.cfg.Overlay.Tailscale.APIToken, s.cfg.Overlay.Tailscale.Tailnet)
			log.Print("Overlay cloud management enabled: tailscale")
		}
	}

	// register all routes
	s.registerRoutes(mux)

	// Preflight requests must be handled before authentication, otherwise cross-origin OPTIONS would be rejected by the JWT middleware.
	// RBAC sits inside Audit: 403s also enter the audit chain (rbac-design.md note 2)
	// bodyLimit is the innermost layer (the last stop before mux): every handler receives an already-truncated body
	handler := s.CORSMiddleware(s.AuditMiddleware(s.RBACMiddleware(s.bodyLimitMiddleware(mux))))

	server := &http.Server{
		Addr:    s.addr,
		Handler: handler,
	}

	log.Printf("Server starting on %s", s.addr)
	log.Printf("Web UI: http://%s", s.addr)

	// start the cleanup goroutine
	s.goBg(s.cleanupLoop)

	// start the alert-check goroutine
	s.goBg(s.alertCheckLoop)
	s.goBg(s.driftScanLoop)         // drift scheduled scan (see drift-design.md M2)
	s.goBg(s.smartScanLoop)         // SMART disk health scan (see disk-health-design.md D8)
	s.goBg(s.ddnsScanLoop)          // DDNS scheduled sync (see ddns-design.md D6)
	s.goBg(s.acmeScanLoop)          // ACME certificate auto-renewal scan (see acme-design.md D7)
	s.goBg(s.serviceHealthScanLoop) // service health probe collection (see service-health-design.md D8)
	s.goBg(s.nasScanLoop)           // NAS storage scan (see nas-design.md D5)
	// start the system metrics cleanup goroutine
	s.goBg(s.metricsCleanupLoop)
	// server restart orphan sweep: pending/running Jobs with no driver and running runs converge to
	// failed (before HTTP traffic is accepted, see orphan_run.go)
	s.recoverOrphanRuns()
	// start the backup scheduling loop
	s.startBackupLoop()
	// start the server's own database backup loop (see server-backup-design.md)
	s.goBg(s.serverBackupLoop)
	// start the agent upgrade intent reconcile loop (agent-upgrade-rollback.md §3.2 state machine advancement)
	s.goBg(s.upgradeReconcileLoop)

	return server.ListenAndServe()
}

// registerRoutes registers all HTTP routes
func (s *Server) registerRoutes(mux *http.ServeMux) {
	// register the audit log API
	s.registerAuditAPI(mux)

	// register the proxy API
	s.registerProxyAPI(mux)

	// register the system metrics API
	s.registerMetricsAPI(mux)
	s.registerDockerAPI(mux)

	// register the Compose Stack API
	s.registerStacksAPI(mux)

	// register the probe and notification APIs
	s.registerProbeAPI(mux)

	// register the backup management API
	s.registerBackupsAPI(mux)

	// register the out-of-band fallback action API (see api_oob.go, oob-openwrt-bootstrap.md piece A)
	s.registerOobAPI(mux)

	// register the remote connection API
	s.registerRemoteAPI(mux)

	// register the remote-control credential vault API (see api_vault.go)
	s.registerVaultAPI(mux)

	// register the multi-cloud account API (see api_cloud.go, cloud-provider.md piece 2)
	s.registerCloudAPI(mux)

	// register the Guacamole desktop tunnel API (guacd + guacamole-common-js route,
	// see docs/remote-desktop-guacamole-design.md)
	s.registerGuacamoleAPI(mux)

	// public routes
	mux.HandleFunc("/ws", s.handleWebSocket)
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/api/auth/login", s.handleLoginWithAudit)
	mux.HandleFunc("/api/auth/refresh", s.authService().HandleRefresh)
	mux.HandleFunc("/api/auth/totp/verify", s.handleTOTPVerify) // TOTP verification does not require JWT (uses a temporary token)
	mux.HandleFunc("/api/auth/forgot-password", s.handleForgotPassword)
	mux.HandleFunc("/api/auth/reset-password", s.handleResetPassword)
	mux.HandleFunc("/api/auth/verify-reset-code", s.handleVerifyResetCode)

	// API routes requiring authentication
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		// Login-related endpoints do not require authentication; TOTP settings routes require authentication (they were once
		// unreachable because they sat after the /api/auth/ prefix guard's return, now merged into the same switch)
		if strings.HasPrefix(r.URL.Path, "/api/auth/") {
			switch r.URL.Path {
			case "/api/auth/login":
				s.handleLoginWithAudit(w, r)
			case "/api/auth/refresh":
				s.authService().HandleRefresh(w, r)
			case "/api/auth/totp/verify":
				s.handleTOTPVerify(w, r)
			case "/api/auth/totp/generate":
				s.authService().Middleware(s.handleTOTPGenerate)(w, r)
			case "/api/auth/totp/enable":
				s.authService().Middleware(s.handleTOTPEnable)(w, r)
			case "/api/auth/totp/disable":
				s.authService().Middleware(s.handleTOTPDisable)(w, r)
			}
			return
		}
		// all other APIs require authentication
		s.authService().Middleware(s.serveAPI)(w, r)
	})

	// Web UI (SPA) - must be placed last as the fallback
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.spaHandler().ServeHTTP(w, r)
	})
}

func (s *Server) authService() *auth.Service {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.auth != nil {
		return s.auth
	}
	s.auth = auth.NewService(s.db, auth.Options{Secret: "test-secret", Expiration: 24 * time.Hour})
	return s.auth
}

// Shutdown closes the server. It cancels first, then waits for all background sweep loops and in-flight background tasks to
// exit, and only then closes the DB (stop sweeps before closing the library): loops only exit in their own select's ctx.Done
// branch; without waiting, a mid-sweep would hit the closed DB, and tests would also race with
// TempDir RemoveAll (CI once saw "Agent expiry sweep failed: sql:
// database is closed" and "directory not empty").
func (s *Server) Shutdown() {
	if s.cancel != nil {
		s.cancel()
	}
	// closing has started: from now on, newly started background tasks still run but are not counted (do not hold up teardown)
	s.bgMu.Lock()
	s.bgClosed = true
	s.bgMu.Unlock()
	s.bgWG.Wait()
	s.backupTrackWG.Wait()
	if s.inventorySync != nil {
		s.inventorySync.Stop()
	}
	if s.probeRunner != nil {
		s.probeRunner.Stop()
	}
	if s.proxyMgr != nil {
		s.proxyMgr.Stop()
	}
	if s.notifier != nil {
		s.notifier.Close()
	}
	if s.db != nil {
		s.db.Close()
	}
}

func (s *Server) startInventorySync() error {
	if s.cfg == nil || s.cfg.Inventory == nil || !s.cfg.Inventory.Watch {
		return nil
	}
	if s.cfg.Inventory.Path == "" {
		err := fmt.Errorf("inventory.watch enabled but inventory.path is empty")
		if s.cfg.Inventory.Strict {
			return err
		}
		log.Printf("Inventory sync disabled: %v", err)
		return nil
	}

	manager, err := inventorysync.NewManagerWithConfig(inventorysync.Config{
		InventoryPath: s.cfg.Inventory.Path,
		DB:            s.db,
		Strict:        s.cfg.Inventory.Strict,
	})
	if err != nil {
		if !s.cfg.Inventory.Strict {
			log.Printf("Inventory sync disabled: %v", err)
			return nil
		}
		return err
	}
	if err := manager.Start(); err != nil {
		if !s.cfg.Inventory.Strict {
			log.Printf("Inventory initial sync failed; watcher not started: %v", err)
			return nil
		}
		return err
	}
	s.inventorySync = manager
	return nil
}

// startProbeRunner starts automatic health probes. Interval precedence: the UI-saved value in the DB >
// config file probe.interval > built-in default 5m (probe.DefaultInterval).
func (s *Server) startProbeRunner() {
	interval := probe.DefaultInterval
	if s.cfg != nil && s.cfg.Probe != nil && s.cfg.Probe.Interval > 0 {
		interval = s.cfg.Probe.Interval
	}
	if v, err := s.db.GetSetting(probe.IntervalSettingKey); err == nil && v != "" {
		if secs, convErr := strconv.Atoi(v); convErr == nil &&
			secs >= probe.MinIntervalSeconds && secs <= probe.MaxIntervalSeconds {
			interval = time.Duration(secs) * time.Second
		}
	}
	s.probeRunner = probe.NewRunner(s.db, interval, s.notifier)
	s.probeRunner.LoadFailThreshold()
	s.probeRunner.Start()
	log.Printf("Probe runner started (interval: %s)", interval)
}

// handleHealth health check
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "ok",
		"agents": len(s.registry.List()),
	})
}

// CallAgent calls an Agent (RPC)
func (s *Server) CallAgent(agentID, method string, params map[string]interface{}) (*protocol.Message, error) {
	agent, exists := s.registry.Get(agentID)
	if !exists {
		return nil, ErrAgentNotFound
	}

	// create the response channel
	respCh := make(chan *protocol.Message, 1)
	msgID := protocol.GenerateID()
	s.registry.RegisterPendingResponse(msgID, respCh)
	defer s.registry.UnregisterPendingResponse(msgID)

	// send the request
	req := protocol.NewMessage(protocol.MessageTypeRPCRequest, map[string]interface{}{
		"method": method,
		"params": params,
	})
	req.ID = msgID

	// send the request (concurrency-safe with agent.Close; retries until timeout when the channel is full)
	if err := agent.SendWithTimeout(req, callAgentSendTimeout); err != nil {
		return nil, err
	}

	// wait for the response
	select {
	case resp := <-respCh:
		return resp, nil
	case <-time.After(callAgentTimeout):
		return nil, fmt.Errorf("response timeout")
	}
}

// locationOrUnknown region semantics for registration persistence (decided 2026-10-08, todo Phase 2.2
// region/zone validation item): empty is allowed -- registration is not rejected; empty regions are uniformly marked "unknown"
// (the agent-side detectLocation already defaults to unknown; this is the fallback for third parties explicitly passing empty; semantics in
// docs/guide/inventory.md "Inventory file" and the decision-log).
func locationOrUnknown(v string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return "unknown"
}

// toStorageAgent converts an Agent to the storage model
func toStorageAgent(agent *Agent) *storage.Agent {
	capabilities := make([]storage.Capability, len(agent.Capabilities))
	for i, cap := range agent.Capabilities {
		// Endpoint/Metadata mapped directly (aligning protocol.Capability with the web types,
		// and the REST response's metadata/endpoint fields -- P0 frontend-backend protocol consistency).
		// Previously flattening them into Config broke all of the web's cap.metadata.
		capabilities[i] = storage.Capability{
			Type:     cap.Type,
			Version:  cap.Version,
			Endpoint: cap.Endpoint,
			Metadata: cap.Metadata,
			Access:   string(cap.Access),
		}
	}

	storageAgent := &storage.Agent{
		ID:           agent.ID,
		Hostname:     agent.Hostname,
		IP:           agent.IP,
		LocalIPs:     agent.LocalIPs,
		Region:       locationOrUnknown(agent.Location.Region),
		Zone:         locationOrUnknown(agent.Location.Zone),
		Version:      agent.Version,
		Capabilities: capabilities,
		Status:       "online",
		LastSeen:     agent.LastSeen,
		StartedAt:    agent.StartedAt,
		Services:     agent.Services,
		Labels:       agent.Labels,
		Metadata:     agent.Metadata,
	}

	// add virtualization info
	if agent.Virtualization != nil {
		storageAgent.VirtType = agent.Virtualization.Type
		storageAgent.VirtRole = agent.Virtualization.Role
	}

	return storageAgent
}

// handleLoginWithAudit handles login and writes an audit log
func (s *Server) handleLoginWithAudit(w http.ResponseWriter, r *http.Request) {
	// read the username for auditing before consuming the body
	var username string

	// read the body for parsing (1MB cap: a login request carries only username and password, guarding against unauthenticated
	// giant request bodies; the 8MB cap across the whole API surface is in bodyLimitMiddleware)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err == nil {
		// create a new reader for subsequent use
		r.Body = io.NopCloser(bytes.NewBuffer(body))

		// try to parse the username
		var loginReq auth.LoginRequest
		if json.Unmarshal(body, &loginReq) == nil {
			username = loginReq.Username
		}
	}

	// create a ResponseRecorder to capture the response status code
	recorder := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
	limiter := s.getLoginLimiter()
	ip := remoteAddrIP(r.RemoteAddr)
	if retryAfter := limiter.blocked(ip, username, time.Now()); retryAfter > 0 {
		recorder.Header().Set("Retry-After", strconv.Itoa(int((retryAfter+time.Second-1)/time.Second)))
		recorder.Header().Set("Content-Type", "application/json")
		recorder.WriteHeader(http.StatusTooManyRequests)
		_, _ = recorder.Write([]byte(`{"error":"Too many login attempts; try again later"}`))
	} else {
		// call the original login handler
		s.authService().HandleLogin(recorder, r)
		if recorder.statusCode == http.StatusUnauthorized {
			limiter.failed(ip, username, time.Now())
		} else if recorder.statusCode == http.StatusOK {
			limiter.succeeded(ip, username)
		}
	}

	// write the audit log according to the response status code
	if username == "" {
		username = "unknown"
	}

	success := recorder.statusCode == http.StatusOK
	s.audit.LogLogin(
		username,
		success,
		s.getClientIP(r),
		r.UserAgent(),
	)
}

func (s *Server) getLoginLimiter() *loginAttemptLimiter {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loginLimiter == nil {
		s.loginLimiter = newLoginAttemptLimiter()
	}
	return s.loginLimiter
}

// ========== proxy management methods ==========

// SendToAgent sends a message to the specified Agent
func (s *Server) SendToAgent(agentID string, msg *protocol.Message) error {
	agent, exists := s.registry.Get(agentID)
	if !exists {
		return fmt.Errorf("agent %s not found", agentID)
	}
	return agent.SendMessage(msg)
}

// GetAgentConn gets the Agent connection
func (s *Server) GetAgentConn(agentID string) (mgr.AgentConn, bool) {
	agent, exists := s.registry.Get(agentID)
	if !exists {
		return nil, false
	}
	return agent, true
}

// handleProxyData handles proxy data messages
func (s *Server) handleProxyData(agent *Agent, msg *protocol.Message) {
	p, err := protocol.DecodeProxyData(msg)
	if err != nil {
		log.Printf("decode proxy data from agent %s: %v", agent.ID, err)
		return
	}

	// live log tailing: proxyId has the "logs:" prefix (no proxyMgr dependency, see api_logs_follow.go)
	if hasPrefix(p.ProxyID, "logs:") {
		s.HandleLogsFollowData(p.ProxyID, p.Data)
		return
	}

	// stack deploy task log streaming: proxyId has the "stacktask:" prefix (P2 ②, api_stack_task_follow.go)
	if hasPrefix(p.ProxyID, "stacktask:") {
		s.HandleStackTaskFollowData(p.ProxyID, p.Data)
		return
	}

	// Guacamole target forwarding: proxyId has the "guac:" prefix (no proxyMgr dependency, see guac_relay.go)
	if hasPrefix(p.ProxyID, guacRelayPrefix) {
		if err := guacRelayDeliver(p.ProxyID, p.ConnID, p.Data); err != nil {
			log.Printf("Guacamole relay deliver: %v", err)
		}
		return
	}

	if s.proxyMgr == nil {
		return
	}

	// terminal connection: explicit flag or proxyId has the "terminal" prefix
	if p.Terminal || hasPrefix(p.ProxyID, "terminal") {
		if err := s.HandleTerminalData(p.ConnID, p.Data); err != nil {
			log.Printf("HandleTerminalData error: %v", err)
		}
		return
	}

	if err := s.proxyMgr.HandleProxyData(p.ProxyID, p.ConnID, p.Data); err != nil {
		log.Printf("HandleProxyData error: %v", err)
	}
}

// hasPrefix safe string prefix check (avoids repeating the len+slice pattern in many places)
func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// handleProxyClose handles proxy close messages
func (s *Server) handleProxyClose(agent *Agent, msg *protocol.Message) {
	p, err := protocol.DecodeProxyClose(msg)
	if err != nil {
		log.Printf("decode proxy close from agent %s: %v", agent.ID, err)
		return
	}

	// live log tailing termination: converts to an eof frame to finish (no proxyMgr dependency)
	if hasPrefix(p.ProxyID, "logs:") {
		s.HandleLogsFollowClose(p.ProxyID, p.Reason)
		return
	}

	// stack deploy task log stream termination: converts to an eof frame to finish (P2 ②)
	if hasPrefix(p.ProxyID, "stacktask:") {
		s.HandleStackTaskFollowClose(p.ProxyID, p.Reason)
		return
	}

	// Guacamole target forwarding: agent-side target disconnected -> close the guacd-side connection
	if hasPrefix(p.ProxyID, guacRelayPrefix) {
		guacRelayHandleClose(p.ProxyID, p.ConnID, p.Reason)
		return
	}

	if s.proxyMgr == nil {
		return
	}

	// check whether it is a terminal connection
	if p.Terminal || hasPrefix(p.ProxyID, "terminal") {
		s.HandleTerminalClose(p.ConnID, p.Reason)
		return
	}

	s.proxyMgr.HandleProxyClose(p.ProxyID, p.ConnID, p.Reason)
}

// handleProxyError handles proxy error messages
func (s *Server) handleProxyError(agent *Agent, msg *protocol.Message) {
	p, err := protocol.DecodeProxyError(msg)
	if err != nil {
		log.Printf("decode proxy error from agent %s: %v", agent.ID, err)
		return
	}
	log.Printf("Proxy error from agent %s, proxy %s: %s", agent.ID, p.ProxyID, p.Error)

	// Guacamole target forwarding: agent failed to dial the target -> close the guacd-side connection, connect fails immediately
	if hasPrefix(p.ProxyID, guacRelayPrefix) {
		guacRelayHandleError(p.ProxyID, p.ConnID, p.Error)
		return
	}

	// terminal connection error: forward to the browser for display
	if hasPrefix(p.ProxyID, "terminal") {
		connID := strings.TrimPrefix(p.ProxyID, "terminal-")
		terminalSessionsMu.Lock()
		session, exists := terminalByConn[connID]
		terminalSessionsMu.Unlock()
		if exists {
			session.writeWS(map[string]interface{}{
				"type":    "error",
				"message": p.Error,
			})
		}
	}
}

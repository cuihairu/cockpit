package server

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
	"github.com/gorilla/websocket"
)

type registrationRejection struct {
	code    string
	message string
}

// hashAgentSecretForRegistration injection point for the hash of the on-disk secret at registration (tests can swap
// the implementation to cover the hash-failure branch; bcrypt never fails on valid input, that error branch is for test coverage only).
var hashAgentSecretForRegistration = storage.HashAgentSecret

// wsReadLimit a uniform single-frame cap before and after registration: prevents unauthenticated clients from sending
// giant frames to exhaust memory. The largest legal inbound frame = base64 of a 1MB file/backup chunk (~1.37MB) + JSON
// wrapper, 4MB leaves headroom (matching the "agent limit 1MB" wording in api_files.go/api_backups.go).
const wsReadLimit = 4 << 20

// wsRegisterReadTimeout the wait limit for the first frame (registration frame): prevents unauthenticated clients from
// connecting and sending nothing, pinning goroutines/connections forever (slowloris). Package-level variable only so
// tests can inject; the default value is the production value.
var wsRegisterReadTimeout = 30 * time.Second

// agentRegistrationPolicy nil-safe admission policy read: when a test-built Server has no cfg or a legacy config
// file has no such section, zero values are used (deny by default, see 2026-10-18 audit table 1#1).
func (s *Server) agentRegistrationPolicy() config.AgentRegistrationConfig {
	if s.cfg == nil || s.cfg.Server == nil || s.cfg.Server.AgentRegistration == nil {
		return config.AgentRegistrationConfig{}
	}
	return *s.cfg.Server.AgentRegistration
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// isOriginAllowed checks whether the Origin of a WebSocket upgrade request is in the whitelist
func isOriginAllowed(r *http.Request) bool {
	allowed := os.Getenv("ALLOWED_ORIGINS")
	if allowed == "" {
		// Allow all origins when no whitelist is configured (dev mode)
		log.Println("WARNING: ALLOWED_ORIGINS not set, accepting all WebSocket origins. Configure this in production!")
		return true
	}
	origin := r.Header.Get("Origin")
	// Empty Origin = non-browser client (cockpit-agent etc. do not run in a browser, so it sends no Origin header).
	// The whitelist guards against browser-side cross-site WS; rejecting such clients too would break agent
	// handshakes in production (where ALLOWED_ORIGINS is mandatory) with 403/bad handshake. Browsers always
	// send an Origin, so they still go through the whitelist below.
	if origin == "" {
		return true
	}
	for _, a := range strings.Split(allowed, ",") {
		a = strings.TrimSpace(a)
		if a == "*" || a == origin {
			return true
		}
	}
	return false
}

// handleWebSocket handles a WebSocket connection
func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("WebSocket upgrade failed: %v", err)
		return
	}

	// Right after upgrade, set the single-frame cap and first-frame deadline (unauthenticated side: giant frames/slow connections).
	// The cap applies for the lifetime of the connection: legal agent frames after registration are all <=1.4MB, see wsReadLimit.
	conn.SetReadLimit(wsReadLimit)
	_ = conn.SetReadDeadline(time.Now().Add(wsRegisterReadTimeout))

	// Wait for the registration message
	msg, err := s.codec.ReadMessage(conn)
	if err != nil {
		log.Printf("Read register message failed: %v", err)
		conn.Close()
		return
	}

	if msg.Type != protocol.MessageTypeRegister {
		log.Printf("First message must be register, got: %s", msg.Type)
		conn.Close()
		return
	}

	// Parse the registration info
	reg, err := decodeRegisterForWebSocket(msg)
	if err != nil {
		log.Printf("Parse register payload failed: %v", err)
		conn.Close()
		return
	}

	agent, rejection, err := s.registerAgentConnection(conn, &reg)
	if err != nil {
		log.Printf("Agent %s registration failed: %v", reg.AgentID, err)
		s.sendRegisterError(conn, "registration_failed", "Registration failed")
		conn.Close()
		return
	}
	if rejection != nil {
		log.Printf("Agent %s registration rejected: %s", reg.AgentID, rejection.message)
		s.sendRegisterError(conn, rejection.code, rejection.message)
		conn.Close()
		return
	}

	// Registration passed: clear the first-frame deadline; the long-lived connection relies on heartbeats for liveness, no standing read limit
	_ = conn.SetReadDeadline(time.Time{})

	log.Printf("Agent registered: %s at %s/%s", agent.ID, reg.Location.Region, reg.Location.Zone)

	// Send the registration response
	resp := protocol.NewMessage(protocol.MessageTypeRegister, s.registerRespPayload(agent))
	s.codec.WriteMessage(conn, resp)

	// Start read/write loops
	go s.readLoop(agent)
	go s.writeLoop(agent)

	// Service health probe config top-up (service-health D3): on registration, align the agent with config --
	// configs saved while the agent was offline land on the agent side here
	s.goBg(func() { s.pushServiceHealthConfig(agent.ID) })
}

func decodeRegisterForWebSocket(msg *protocol.Message) (protocol.RegisterPayload, error) {
	if msg.Payload == nil {
		return protocol.RegisterPayload{}, nil
	}
	return protocol.DecodeRegister(msg)
}

// wsRegistryLookup registry active-connection lookup. Package-level variable only so tests can inject:
// a later registrant skipping the Get check deterministically reproduces the TOCTOU second half of
// "absent at check time, already registered first" -- the window is extremely narrow under real concurrency,
// and under high load (CI race
// detection) the latecomer is nearly always caught by Get first as duplicate_connection, making a scheduling gamble flaky.
var wsRegistryLookup = func(r *Registry, agentID string) (*Agent, bool) {
	return r.Get(agentID)
}

func (s *Server) registerAgentConnection(conn *websocket.Conn, reg *protocol.RegisterPayload) (*Agent, *registrationRejection, error) {
	if reg.AgentID == "" {
		reg.AgentID = protocol.GenerateIDWithPrefix("agent")
	}

	existingAgent, rejection, err := s.authenticateAgentRegistration(reg)
	if err != nil {
		return nil, nil, err
	}
	if rejection != nil {
		return nil, rejection, nil
	}

	// Agents in the Registry are all active connections; reject a duplicate when a record already exists.
	if _, exists := wsRegistryLookup(s.registry, reg.AgentID); exists {
		return nil, &registrationRejection{
			code:    "duplicate_connection",
			message: "Agent already connected",
		}, nil
	}

	agent := NewAgent(reg.AgentID, conn)
	agent.Update(reg)

	if err := s.registry.Register(agent); err != nil {
		return nil, &registrationRejection{
			code:    "registration_failed",
			message: err.Error(),
		}, nil
	}

	// Newly registered agent carrying a secret: persist its hash (applies both to enrollment and dev-mode
	// built-in keys; existing records keep their original hash in persistRegisteredAgent).
	enrollSecret := ""
	if existingAgent == nil && reg.Secret != "" {
		enrollSecret = reg.Secret
	}
	if err := s.persistRegisteredAgent(agent, existingAgent, enrollSecret); err != nil {
		log.Printf("Failed to persist agent to database: %v", err)
		s.registry.Unregister(agent.ID)
		return nil, &registrationRejection{
			code:    "registration_failed",
			message: "Agent registration could not be persisted",
		}, nil
	}

	return agent, nil, nil
}

func (s *Server) authenticateAgentRegistration(reg *protocol.RegisterPayload) (*storage.Agent, *registrationRejection, error) {
	policy := s.agentRegistrationPolicy()

	existingAgent, err := s.db.GetAgent(reg.AgentID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			// 2026-10-18 audit table 1#1: unknown agents are rejected by default. Only two explicit
			// paths pass -- allow_unknown (dev environment) or first registration carrying an enrollment_secret
			// (constant-time comparison, timing side-channel resistant).
			if policy.AllowUnknown {
				return nil, nil, nil
			}
			if policy.EnrollmentSecret != "" &&
				subtle.ConstantTimeCompare([]byte(reg.Secret), []byte(policy.EnrollmentSecret)) == 1 {
				return nil, nil, nil
			}
			return nil, &registrationRejection{
				code: "registration_forbidden",
				message: "Unknown agent: configure server.agent_registration.enrollment_secret " +
					"or allow_unknown (dev only) to permit registration",
			}, nil
		}
		return nil, nil, fmt.Errorf("load existing agent %s: %w", reg.AgentID, err)
	}

	if existingAgent.SecretHash == "" {
		// Legacy agents with no secret configured: rejected by default (a spoofable entry point, table 1#1);
		// legacy deployments may use the explicit allow_secretless.
		if policy.AllowSecretless {
			log.Printf("Agent %s has no secret configured; reconnected under allow_secretless", reg.AgentID)
			return existingAgent, nil, nil
		}
		return existingAgent, &registrationRejection{
			code: "authentication_required",
			message: "Agent has no secret configured; provision one via the agent secret API " +
				"or enable allow_secretless explicitly",
		}, nil
	}

	if reg.Secret == "" {
		return existingAgent, &registrationRejection{
			code:    "authentication_required",
			message: "Agent secret is required",
		}, nil
	}
	if !storage.VerifyAgentSecret(existingAgent.SecretHash, reg.Secret) {
		return existingAgent, &registrationRejection{
			code:    "authentication_failed",
			message: "Invalid agent secret",
		}, nil
	}

	return existingAgent, nil, nil
}

func (s *Server) persistRegisteredAgent(agent *Agent, existingAgent *storage.Agent, enrollSecret string) error {
	storageAgent := toStorageAgent(agent)
	switch {
	case existingAgent != nil && existingAgent.SecretHash != "":
		storageAgent.SecretHash = existingAgent.SecretHash
	case enrollSecret != "":
		// New agent admitted via enrollment_secret: persist its hash; reconnection goes through
		// the existing per-agent check (rotating the enrollment passphrase does not affect registered agents).
		hash, err := hashAgentSecretForRegistration(enrollSecret)
		if err != nil {
			return fmt.Errorf("hash enrollment secret for agent %s: %w", agent.ID, err)
		}
		storageAgent.SecretHash = hash
	}
	return s.db.UpsertAgent(storageAgent)
}

// sendRegisterError sends a registration error response
func (s *Server) sendRegisterError(conn *websocket.Conn, code, message string) {
	resp := protocol.NewMessage(protocol.MessageTypeError, map[string]interface{}{
		"code":    code,
		"message": message,
	})
	s.codec.WriteMessage(conn, resp)
}

// readLoop the read loop
func (s *Server) readLoop(agent *Agent) {
	defer func() {
		s.registry.Unregister(agent.ID)
		// Update the database status to offline
		if err := s.db.UpdateAgentStatus(agent.ID, "offline", time.Now()); err != nil {
			log.Printf("Agent %s failed to update offline status: %v", agent.ID, err)
		}
	}()

	for {
		msg, err := s.codec.ReadMessage(agent.Conn)
		if err != nil {
			log.Printf("Agent %s read error: %v", agent.ID, err)
			return
		}

		s.handleMessage(agent, msg)
	}
}

// writeLoop the write loop
func (s *Server) writeLoop(agent *Agent) {
	defer agent.Conn.Close()

	for msg := range agent.Send {
		if err := s.codec.WriteMessage(agent.Conn, msg); err != nil {
			log.Printf("Agent %s write error: %v", agent.ID, err)
			return
		}
	}
}

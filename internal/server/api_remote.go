package server

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// TerminalSession a terminal session
type TerminalSession struct {
	ID         string
	UserID     string
	Username   string
	AgentID    string
	Protocol   protocol.RemoteProtocol
	Host       string
	Port       int
	ClientWS   *websocket.Conn
	ConnID     string
	CreatedAt  time.Time
	LastActive time.Time
	recorder   *castRecorder // output stream recording (recording-design.md; nil = off)
	mu         sync.Mutex
	writeMu    sync.Mutex // gorilla WS single writer (same pattern as GuacamoleSession, see writeWS)
	done       chan struct{}
}

// terminalWriteTimeout browser-side data-plane write timeout (review fix batch P1-4): when the
// browser stalls (TCP zero window), HandleTerminalData's write runs on the agent readLoop
// goroutine, and without a deadline it would wedge every inbound frame of that agent. The
// package-level variable exists only for test injection; the default is the production value.
var terminalWriteTimeout = 30 * time.Second

// writeWS writes WS JSON frames in a thread-safe way. gorilla panics on concurrent writes to
// the same connection ("concurrent write to websocket connection") and that panic has no
// recover on the agent readLoop goroutine -> whole process exits. The four concurrent writers:
// keepalive ping, HandleTerminalData, HandleTerminalClose, handleProxyError, all funnel through here.
// A deadline is set before each write: on browser stall the write fails and each caller takes its close path, so readLoop never wedges.
func (session *TerminalSession) writeWS(v interface{}) error {
	session.writeMu.Lock()
	defer session.writeMu.Unlock()
	_ = session.ClientWS.SetWriteDeadline(time.Now().Add(terminalWriteTimeout))
	return session.ClientWS.WriteJSON(v)
}

var (
	terminalSessions   = make(map[string]*TerminalSession) // sessionID -> session
	terminalByConn     = make(map[string]*TerminalSession) // connID -> session
	terminalSessionsMu sync.Mutex
)

// handleTerminalWebSocket handles the terminal WebSocket connection
func (s *Server) handleTerminalWebSocket(w http.ResponseWriter, r *http.Request) {
	// get the ticket from the Sec-WebSocket-Protocol header
	protocols := r.Header.Values("Sec-WebSocket-Protocol")
	if len(protocols) == 0 {
		http.Error(w, "Missing ticket in Sec-WebSocket-Protocol header", http.StatusBadRequest)
		return
	}
	ticketID := protocols[0]

	// validate the ticket
	ticket, valid := s.ticketMgr.ValidateTicket(ticketID)
	if !valid {
		http.Error(w, "Invalid or expired ticket", http.StatusUnauthorized)
		return
	}

	// get the connection info from ticket parameters
	agentID := ticket.Params["agent_id"]
	host := ticket.Params["host"]
	portStr := ticket.Params["port"]
	protocolStr := ticket.Params["protocol"]

	if agentID == "" || host == "" || portStr == "" || protocolStr == "" {
		http.Error(w, "Invalid ticket parameters", http.StatusBadRequest)
		return
	}

	var port int
	if err := json.Unmarshal([]byte(portStr), &port); err != nil {
		http.Error(w, "Invalid port", http.StatusBadRequest)
		return
	}

	remoteProtocol := protocol.RemoteProtocol(protocolStr)
	if remoteProtocol != protocol.RemoteProtocolSSH &&
		remoteProtocol != protocol.RemoteProtocolTelnet &&
		remoteProtocol != protocol.RemoteProtocolVNC {
		http.Error(w, "Unsupported protocol", http.StatusBadRequest)
		return
	}

	agent, exists := s.registry.Get(agentID)
	if !exists {
		http.Error(w, "Agent not found or offline", http.StatusNotFound)
		return
	}

	// upgrade the WebSocket, accepting the ticket protocol
	upgrader := websocket.Upgrader{
		CheckOrigin:  isOriginAllowed,
		Subprotocols: []string{ticketID},
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("WebSocket upgrade failed: %v", err)
		return
	}

	connID := uuid.New().String()[:8]
	sessionID := uuid.New().String()

	session := &TerminalSession{
		ID:         sessionID,
		UserID:     ticket.UserID,
		Username:   ticket.Username,
		AgentID:    agentID,
		Protocol:   remoteProtocol,
		Host:       host,
		Port:       port,
		ClientWS:   conn,
		ConnID:     connID,
		CreatedAt:  time.Now(),
		LastActive: time.Now(),
		done:       make(chan struct{}),
	}

	terminalSessionsMu.Lock()
	terminalSessions[sessionID] = session
	terminalByConn[connID] = session
	terminalSessionsMu.Unlock()

	// session ledger registration (D-2026-10-12-4): the terminal session ID shares a source with the
	// control plane; status advances with establishment/success/failure/close (pending→connected→closed/failed).
	s.remoteSessions.Register(sessionID, ticket.UserID, ticket.Username, RemoteSessionRequest{
		AgentID:  agentID,
		Protocol: remoteProtocol,
		Host:     host,
		Port:     port,
	})

	// output stream recording (toggle defaults on; failures only log and never disturb the remote-control main path)
	if s.recordingEnabled() {
		session.recorder = s.startRecording(session)
	}

	log.Printf("Terminal session created: %s for user %s", sessionID, ticket.Username)

	target := host + ":" + portStr
	proxyNew := map[string]interface{}{
		"proxyId":   "terminal-" + connID,
		"proxyType": "tcp",
		"target":    target,
		"terminal":  true,
		"connId":    connID,
		"protocol":  string(remoteProtocol),
	}
	// SSH credentials travel to the agent with proxy_new (the agent side terminates the SSH protocol).
	// Passphrases ride only the encrypted WS channel — never written to disk, never in logs/audit.
	if remoteProtocol == protocol.RemoteProtocolSSH {
		if v := ticket.Params["username"]; v != "" {
			proxyNew["username"] = v
		}
		if v := ticket.Params["password"]; v != "" {
			proxyNew["password"] = v
		}
		if v := ticket.Params["private_key"]; v != "" {
			proxyNew["privateKey"] = v
		}
	}
	msg := protocol.NewMessage(protocol.MessageTypeProxyNew, proxyNew)

	if err := agent.SendMessage(msg); err != nil {
		log.Printf("Failed to send proxy start message: %v", err)
		session.recorder.Close() // the already-opened recording file and metadata row get closed out as usual (every other exit goes through this)
		session.writeWS(map[string]interface{}{
			"type":    "error",
			"message": "Failed to establish connection to agent",
		})
		conn.Close()
		terminalSessionsMu.Lock()
		delete(terminalSessions, sessionID)
		delete(terminalByConn, connID)
		terminalSessionsMu.Unlock()
		s.remoteSessions.UpdateStatus(sessionID, RemoteSessionStatusFailed, "agent unreachable")
		return
	}
	// proxy_new dispatched: session established (browser <-> agent data plane ready)
	_ = s.remoteSessions.UpdateStatus(sessionID, RemoteSessionStatusConnected, "")

	session.writeWS(map[string]interface{}{
		"type":    "connect",
		"message": "Connecting to " + target,
	})

	go s.terminalSendLoop(session)
	s.terminalKeepaliveLoop(session)
}

// terminalSendLoop browser -> Agent data forwarding
func (s *Server) terminalSendLoop(session *TerminalSession) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("terminalSendLoop panic: %v", r)
		}
		close(session.done)
	}()

	conn := session.ClientWS
	connID := session.ConnID

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				log.Printf("WebSocket read error: %v", err)
			}
			s.sendCloseToAgent(session)
			return
		}

		// refresh last-active time
		session.mu.Lock()
		session.LastActive = time.Now()
		session.mu.Unlock()

		var msg map[string]interface{}
		if err := json.Unmarshal(data, &msg); err == nil {
			msgType, _ := msg["type"].(string)

			switch msgType {
			case "input":
				inputData, _ := msg["data"].(string)
				agent, exists := s.registry.Get(session.AgentID)
				if exists {
					payload := map[string]interface{}{
						"proxyId":  "terminal-" + connID,
						"connId":   connID,
						"data":     []byte(inputData),
						"terminal": true,
					}
					agent.SendMessage(protocol.NewMessage(protocol.MessageTypeProxyData, payload))
				}

			case "resize":
				rows, _ := msg["rows"].(float64)
				cols, _ := msg["cols"].(float64)
				agent, exists := s.registry.Get(session.AgentID)
				if exists {
					payload := map[string]interface{}{
						"proxyId":  "terminal-" + connID,
						"connId":   connID,
						"resize":   true,
						"rows":     int(rows),
						"cols":     int(cols),
						"terminal": true,
					}
					agent.SendMessage(protocol.NewMessage(protocol.MessageTypeProxyData, payload))
				}
			}
		} else {
			agent, exists := s.registry.Get(session.AgentID)
			if exists {
				payload := map[string]interface{}{
					"proxyId":  "terminal-" + connID,
					"connId":   connID,
					"data":     string(data),
					"terminal": true,
				}
				agent.SendMessage(protocol.NewMessage(protocol.MessageTypeProxyData, payload))
			}
		}
	}
}

// terminalKeepalive interval. The package-level variable exists only for test injection; the default is the production value.
var terminalKeepaliveInterval = 30 * time.Second

// terminalKeepaliveLoop timeout management
func (s *Server) terminalKeepaliveLoop(session *TerminalSession) {
	ticker := time.NewTicker(terminalKeepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-session.done:
			s.closeTerminalSession(session)
			return
		case <-ticker.C:
			if err := session.writeWS(map[string]interface{}{
				"type": "ping",
			}); err != nil {
				s.closeTerminalSession(session)
				return
			}

			// get the actual activity time
			session.mu.Lock()
			lastActive := session.LastActive
			session.mu.Unlock()

			if time.Since(lastActive) > 30*time.Minute {
				log.Printf("Terminal session timeout: %s", session.ID)
				s.closeTerminalSession(session)
				return
			}
		}
	}
}

// sendCloseToAgent sends the close message to the Agent
func (s *Server) sendCloseToAgent(session *TerminalSession) {
	agent, exists := s.registry.Get(session.AgentID)
	if exists {
		payload := map[string]interface{}{
			"proxyId":  "terminal-" + session.ConnID,
			"connId":   session.ConnID,
			"reason":   "client disconnected",
			"terminal": true,
		}
		agent.SendMessage(protocol.NewMessage(protocol.MessageTypeProxyClose, payload))
	}
}

// closeTerminalSession closes the terminal session
func (s *Server) closeTerminalSession(session *TerminalSession) {
	session.recorder.Close() // idempotent, callable from both exits including HandleTerminalClose
	session.ClientWS.Close()
	terminalSessionsMu.Lock()
	delete(terminalSessions, session.ID)
	delete(terminalByConn, session.ConnID)
	terminalSessionsMu.Unlock()
	log.Printf("Terminal session closed: %s", session.ID)
	// ledger finalization: close means terminal state (back-filled at the same moment the audit end is written)
	_ = s.remoteSessions.UpdateStatus(session.ID, RemoteSessionStatusClosed, "")

	s.auditRemoteEnd(session.UserID, session.Username, "", "",
		&audit.RemoteSessionDetails{
			Protocol: string(session.Protocol),
			AgentID:  session.AgentID,
			Host:     session.Host,
			Port:     session.Port,
			Session:  session.ID,
			Duration: time.Since(session.CreatedAt).String(),
		})
}

// HandleTerminalData handles data forwarded from the Agent to the browser terminal
func (s *Server) HandleTerminalData(connID string, data []byte) error {
	terminalSessionsMu.Lock()
	session, exists := terminalByConn[connID]
	terminalSessionsMu.Unlock()

	if !exists {
		return nil
	}

	// record the output stream (the sole exit in the agent -> browser direction)
	session.recorder.WriteOutput(data)

	return session.writeWS(map[string]interface{}{
		"type": "data",
		"data": string(data),
	})
}

// HandleTerminalClose handles terminal connection close
func (s *Server) HandleTerminalClose(connID string, reason string) {
	terminalSessionsMu.Lock()
	session, exists := terminalByConn[connID]
	if exists {
		delete(terminalSessions, session.ID)
		delete(terminalByConn, connID)
	}
	terminalSessionsMu.Unlock()

	if !exists {
		return
	}

	session.recorder.Close() // the agent-side close path also back-fills immediately (no waiting for the keepalive fallback)
	session.writeWS(map[string]interface{}{
		"type":    "close",
		"message": reason,
	})
	session.ClientWS.Close()
	log.Printf("Terminal connection closed: %s, reason: %s", connID, reason)
	// ledger finalization (back-filled immediately when the agent disconnects first, no waiting for the keepalive fallback)
	_ = s.remoteSessions.UpdateStatus(session.ID, RemoteSessionStatusClosed, "")
}

// registerRemoteAPI registers the remote-connection API
func (s *Server) registerRemoteAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/remote/tickets", s.authService().Middleware(s.handleTicketCreate))
	mux.HandleFunc("/api/remote/terminal", s.handleTerminalWebSocket)
	mux.HandleFunc("/api/remote/sessions", s.authService().Middleware(s.handleRemoteSessions))
	mux.HandleFunc("/api/remote/sessions/", s.authService().Middleware(s.handleRemoteSession))
}

// handleTicketCreate creates a short-lived WebSocket connection ticket
func (s *Server) handleTicketCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		AgentID    string `json:"agent_id"`
		Host       string `json:"host"`
		Port       int    `json:"port"`
		Protocol   string `json:"protocol"` // ssh, telnet, vnc, rdp
		Username   string `json:"username,omitempty"`
		Password   string `json:"password,omitempty"`    // SSH passphrase / VNC password etc.
		PrivateKey string `json:"private_key,omitempty"` // SSH PEM private key (takes precedence over Password)
		Domain     string `json:"domain,omitempty"`
		Width      int    `json:"width,omitempty"`
		Height     int    `json:"height,omitempty"`
		UseSaved   bool   `json:"use_saved,omitempty"` // fill missing fields from vault-stored credentials (egress validation still runs first)
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	userInfo, _ := auth.GetUserFromContext(r)
	clientIP := s.getClientIP(r)
	userAgent := r.UserAgent()

	if req.AgentID == "" || req.Host == "" || req.Port <= 0 || req.Protocol == "" {
		s.auditRemoteFailure(
			userInfo.UserID,
			userInfo.Username,
			clientIP,
			userAgent,
			&audit.RemoteSessionDetails{
				Protocol: req.Protocol,
				AgentID:  req.AgentID,
				Host:     req.Host,
				Port:     req.Port,
				Reason:   "missing required fields",
			},
		)
		http.Error(w, "Missing required fields", http.StatusBadRequest)
		return
	}

	// check that the agent is online
	if _, exists := s.registry.Get(req.AgentID); !exists {
		s.auditRemoteFailure(
			userInfo.UserID,
			userInfo.Username,
			clientIP,
			userAgent,
			&audit.RemoteSessionDetails{
				Protocol: req.Protocol,
				AgentID:  req.AgentID,
				Host:     req.Host,
				Port:     req.Port,
				Reason:   "agent not found or offline",
			},
		)
		http.Error(w, "Agent not found or offline", http.StatusNotFound)
		return
	}

	// validate that the target is inside the allow-list and the Agent egress policy (unless arbitrary targets are explicitly allowed)
	egressMatch, reason := s.matchRemoteEgress(req.AgentID, req.Host, req.Port)
	if egressMatch == nil {
		s.auditRemoteFailure(
			userInfo.UserID,
			userInfo.Username,
			clientIP,
			userAgent,
			&audit.RemoteSessionDetails{
				Protocol: req.Protocol,
				AgentID:  req.AgentID,
				Host:     req.Host,
				Port:     req.Port,
				Reason:   reason,
			},
		)
		rejectTargetDenied(w, reason)
		return
	}

	if userInfo.UserID == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// vault injection (use_saved): egress validation has already passed; credentials only fill the
	// fields missing from the request — values passed explicitly in the call win. Decryption results never reach logs/audit.
	authSource := ""
	if req.UseSaved {
		cred, err := s.db.GetRemoteCredential(userInfo.UserID, req.AgentID, req.Host, req.Protocol, req.Port)
		if err != nil {
			s.auditRemoteFailure(
				userInfo.UserID,
				userInfo.Username,
				clientIP,
				userAgent,
				&audit.RemoteSessionDetails{
					Protocol: req.Protocol,
					AgentID:  req.AgentID,
					Host:     req.Host,
					Port:     req.Port,
					Egress:   egressMatch.summary(),
					Reason:   "no saved credential for this target",
				},
			)
			http.Error(w, "No saved credential for this target", http.StatusBadRequest)
			return
		}
		if req.Username == "" {
			req.Username = cred.Username
		}
		if req.Password == "" {
			req.Password = cred.Password
		}
		if req.PrivateKey == "" {
			req.PrivateKey = cred.PrivateKey
		}
		if req.Domain == "" {
			req.Domain = cred.Domain
		}
		authSource = "saved"
	} else if req.Password != "" || req.PrivateKey != "" {
		authSource = "user"
	}

	// build the ticket parameters
	params := map[string]string{
		"agent_id": req.AgentID,
		"host":     req.Host,
		"port":     strconv.Itoa(req.Port),
		"protocol": req.Protocol,
	}
	if req.Username != "" {
		params["username"] = req.Username
	}
	if req.Password != "" {
		params["password"] = req.Password
	}
	if req.PrivateKey != "" {
		params["private_key"] = req.PrivateKey
	}
	if req.Domain != "" {
		params["domain"] = req.Domain
	}
	if req.Width > 0 {
		params["width"] = strconv.Itoa(req.Width)
	}
	if req.Height > 0 {
		params["height"] = strconv.Itoa(req.Height)
	}

	// generate the ticket
	ticket, err := s.ticketMgr.GenerateTicket(userInfo.UserID, userInfo.Username, params)
	if err != nil {
		s.auditRemoteFailure(
			userInfo.UserID,
			userInfo.Username,
			clientIP,
			userAgent,
			&audit.RemoteSessionDetails{
				Protocol: req.Protocol,
				AgentID:  req.AgentID,
				Host:     req.Host,
				Port:     req.Port,
				Egress:   egressMatch.summary(),
				Reason:   "failed to generate ticket",
			},
		)
		http.Error(w, "Failed to generate ticket", http.StatusInternalServerError)
		return
	}

	// remote-session start audit (password never recorded)
	s.auditRemoteStart(
		audit.ActionRemoteStart,
		userInfo.UserID,
		userInfo.Username,
		clientIP,
		userAgent,
		&audit.RemoteSessionDetails{
			Protocol:   req.Protocol,
			AgentID:    req.AgentID,
			Host:       req.Host,
			Port:       req.Port,
			Session:    ticket.ID,
			Egress:     egressMatch.summary(),
			AuthSource: authSource,
		},
	)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"ticket":     ticket.ID,
		"expires_at": ticket.ExpiresAt.Format(time.RFC3339),
	})
}

func (s *Server) handleRemoteSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"data": s.remoteSessions.List(),
		})
	case http.MethodPost:
		s.handleRemoteSessionCreate(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleRemoteSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/remote/sessions/")
	id = strings.TrimSpace(id)
	if id == "" {
		http.Error(w, "Missing session id", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		session, ok := s.remoteSessions.Get(id)
		if !ok {
			http.Error(w, "Remote session not found", http.StatusNotFound)
			return
		}
		s.writeJSON(w, http.StatusOK, session)
	case http.MethodDelete:
		// a live session is terminated for real first (data plane disconnected, status lands on closed); only
		// ledger-only records take the soft delete (D-2026-10-12-4: DELETE semantics narrowed from "delete the record" to "terminate first, then delete the record")
		if s.terminateLiveSession(id) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if ok := s.remoteSessions.Delete(id); !ok {
			http.Error(w, "Remote session not found", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleRemoteSessionCreate(w http.ResponseWriter, r *http.Request) {
	var req RemoteSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.AgentID == "" || req.Host == "" || req.Port <= 0 {
		http.Error(w, "Missing required fields", http.StatusBadRequest)
		return
	}

	if req.Protocol != protocol.RemoteProtocolSSH &&
		req.Protocol != protocol.RemoteProtocolTelnet &&
		req.Protocol != protocol.RemoteProtocolRDP &&
		req.Protocol != protocol.RemoteProtocolVNC {
		http.Error(w, "Unsupported protocol", http.StatusBadRequest)
		return
	}

	if _, exists := s.registry.Get(req.AgentID); !exists {
		http.Error(w, "Agent not found or offline", http.StatusNotFound)
		return
	}

	userInfo, _ := auth.GetUserFromContext(r)
	session := s.remoteSessions.Create(userInfo.UserID, userInfo.Username, req)
	s.writeJSON(w, http.StatusCreated, session)
}

// terminateLiveSession terminates a live session (terminal or guacamole) and reports whether it hit.
// The close action itself is funneled into each path's own close function (idempotent + audit + ledger status);
// this only locates the session — looking the session ID up in the two data-plane indexes.
func (s *Server) terminateLiveSession(id string) bool {
	terminalSessionsMu.Lock()
	ts, ok := terminalSessions[id]
	terminalSessionsMu.Unlock()
	if ok {
		s.closeTerminalSession(ts)
		return true
	}
	guacSessionsMu.Lock()
	gs, ok := guacSessions[id]
	guacSessionsMu.Unlock()
	if ok {
		s.closeGuacamoleSession(gs)
		return true
	}
	return false
}

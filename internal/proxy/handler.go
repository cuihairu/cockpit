package proxy

import (
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/gorilla/websocket"
)

// Handler Agent-side proxy handler
type Handler struct {
	mu       sync.RWMutex
	conn     *websocket.Conn
	conns    map[string]*AgentTargetConn // connID -> AgentTargetConn
	connSeq  atomic.Uint64
	sendFunc func(*protocol.Message) error
	running  atomic.Bool
	keyDir   string // SSH key directory, defaults to ~/.ssh/
}

// SetKeyDir sets the SSH key directory.
func (h *Handler) SetKeyDir(dir string) {
	h.keyDir = dir
}

// AgentTargetConn is an Agent-side connection.
// Conn is abstracted as io.ReadWriteCloser: a raw TCP target is a net.Conn, an SSH target is
// a PTY session adapter stream (sshStream); both share the readFromTarget forwarding pipe.
type AgentTargetConn struct {
	ID      string
	ProxyID string
	Target  string
	Conn    io.ReadWriteCloser
	Created time.Time
	// sshSess non-nil means an SSH terminal session, used for PTY WindowChange
	sshSess *SSHSession
	mu      sync.RWMutex
	closed  atomic.Bool
}

// windowResizer is a target connection whose terminal window size is adjustable (SSH PTY).
type windowResizer interface {
	WindowChange(rows, cols int) error
}

// targetWriteTimeout is the timeout for writing to the target on the data plane (audit fix batch P1-4). The package-level
// variable exists only for test injection; the default is the production value.
var targetWriteTimeout = 30 * time.Second

// NewHandler creates an Agent-side proxy handler
func NewHandler() *Handler {
	return &Handler{
		conns: make(map[string]*AgentTargetConn),
	}
}

// Start starts the handler and binds the websocket connection.
// Safe to call multiple times: the conn field is updated every time (used for the Agent reconnect case).
func (h *Handler) Start(wsConn *websocket.Conn) {
	h.AttachConn(wsConn)
	h.running.Store(true)
	log.Println("Agent proxy handler started")
}

// SetSendFunc sets the send function. The Agent injects the unified writer to avoid concurrent websocket writes from multiple goroutines.
func (h *Handler) SetSendFunc(fn func(*protocol.Message) error) {
	h.mu.Lock()
	h.sendFunc = fn
	h.mu.Unlock()
}

// AttachConn updates the current websocket connection (called after Agent reconnect to replace the old conn)
func (h *Handler) AttachConn(wsConn *websocket.Conn) {
	h.mu.Lock()
	h.conn = wsConn
	h.mu.Unlock()
}

// removeConn deletes the given entry from the active connection table. It verifies the pointer matches before
// deleting: when the same connID is reused (overwrite/rebuild), the old goroutine's defer must not delete the new entry (G3).
// Returns true if a deletion actually happened.
func (h *Handler) removeConn(connID string, conn *AgentTargetConn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	cur, ok := h.conns[connID]
	if !ok || cur != conn {
		return false
	}
	delete(h.conns, connID)
	return true
}

// replaceConn registers a new connection and closes the old entry with the same connID (S7). In the overwrite/rebuild case the
// old connection and its read goroutine must be closed first, otherwise the old goroutine keeps forwarding and holds resources indefinitely.
func (h *Handler) replaceConn(connID string, agentConn *AgentTargetConn) {
	h.mu.Lock()
	old, ok := h.conns[connID]
	h.conns[connID] = agentConn
	h.mu.Unlock()
	if ok {
		old.Close()
	}
}

// Stop stops the handler
func (h *Handler) Stop() {
	if !h.running.CompareAndSwap(true, false) {
		return
	}

	// Close all connections
	h.mu.Lock()
	for _, conn := range h.conns {
		conn.Close()
	}
	h.conns = make(map[string]*AgentTargetConn)
	h.mu.Unlock()

	log.Println("Agent proxy handler stopped")
}

// HandleProxyNew handles a new proxy connection request
func (h *Handler) HandleProxyNew(msg *protocol.Message) error {
	p, err := protocol.DecodeProxyNew(msg)
	if err != nil {
		return fmt.Errorf("invalid proxy new message: %w", err)
	}

	if p.ProxyID == "" || p.Target == "" || p.ConnID == "" {
		return fmt.Errorf("invalid proxy new message: missing required fields")
	}

	// SSH terminal: the agent side terminates the SSH protocol (Dial -> auth -> PTY -> Shell);
	// afterwards the bidirectional proxy_data stream is the PTY byte stream. telnet etc. still use raw TCP.
	if p.Terminal && p.Protocol == string(protocol.RemoteProtocolSSH) {
		return h.openSSHProxy(p)
	}

	// Raw TCP target (telnet / ordinary TCP proxy)
	targetConn, err := net.DialTimeout("tcp", p.Target, 10*time.Second)
	if err != nil {
		log.Printf("Failed to connect to target %s: %v", p.Target, err)
		// Send an error message to the Server
		h.SendError(p.ProxyID, p.ConnID, err.Error())
		return err
	}

	agentConn := &AgentTargetConn{
		ID:      p.ConnID,
		ProxyID: p.ProxyID,
		Target:  p.Target,
		Conn:    targetConn,
		Created: time.Now(),
	}

	h.replaceConn(p.ConnID, agentConn)

	log.Printf("Agent: New proxy connection %s -> %s", p.ConnID, p.Target)

	// Start the data reading goroutine
	go h.readFromTarget(agentConn)

	return nil
}

// openSSHProxy establishes an SSH terminal proxy: the SSH session is the Conn and the forwarding pipe reuses the raw TCP path.
func (h *Handler) openSSHProxy(p protocol.ProxyNewPayload) error {
	log.Printf("SSH proxy: target=%s username=%q hasPassword=%v hasKey=%v keyDir=%s",
		p.Target, p.Username, p.Password != "", p.PrivateKey != "", h.keyDir)
	sshSess, err := NewSSHSession(p.Target, p.Username, p.Password, p.PrivateKey, h.keyDir, 24, 80)
	if err != nil {
		log.Printf("Failed to establish SSH session to %s: %v", p.Target, err)
		h.SendError(p.ProxyID, p.ConnID, err.Error())
		return err
	}

	agentConn := &AgentTargetConn{
		ID:      p.ConnID,
		ProxyID: p.ProxyID,
		Target:  p.Target,
		Conn:    sshSess.Stream(),
		Created: time.Now(),
		sshSess: sshSess,
	}

	h.replaceConn(p.ConnID, agentConn)

	log.Printf("Agent: New SSH proxy session %s -> %s", p.ConnID, p.Target)
	go h.readFromTarget(agentConn)
	return nil
}

// HandleProxyData handles data coming from the Server
func (h *Handler) HandleProxyData(msg *protocol.Message) error {
	p, err := protocol.DecodeProxyData(msg)
	if err != nil {
		return fmt.Errorf("invalid proxy data message: %w", err)
	}

	h.mu.RLock()
	conn, exists := h.conns[p.ConnID]
	h.mu.RUnlock()

	if !exists {
		return fmt.Errorf("connection %s not found", p.ConnID)
	}

	if conn.closed.Load() {
		return fmt.Errorf("connection %s already closed", p.ConnID)
	}

	// Terminal window resize: call PTY WindowChange, do not write data.
	// The SSH session's WindowChange lives on SSHSession (Stream is a pure IO adapter and
	// does not implement windowResizer), so prefer sshSess; other targets are probed via the interface.
	if p.Resize {
		var rz windowResizer
		if conn.sshSess != nil {
			rz = conn.sshSess
		} else if r, ok := conn.Conn.(windowResizer); ok {
			rz = r
		} else {
			return nil // a raw TCP target has no PTY concept, silently ignore
		}
		if err := rz.WindowChange(p.Rows, p.Cols); err != nil {
			log.Printf("Window change error on %s: %v", p.ConnID, err)
		}
		return nil
	}

	// Write the data to the target. Set a deadline before writing (audit fix batch P1-4): if the target stalls (TCP
	// zero window), a Write without a deadline would block messageLoop forever -- the agent stops reading frames
	// and does not reconnect, heartbeats keep flowing from an independent goroutine, and the server side appears
	// online while all RPC calls time out. Resetting before each write covers any leftover value from the previous
	// round with no need to clear it; targets such as sshStream without SetWriteDeadline keep the original semantics.
	if d, ok := conn.Conn.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = d.SetWriteDeadline(time.Now().Add(targetWriteTimeout))
	}
	if _, err := conn.Conn.Write(p.Data); err != nil {
		log.Printf("Write error to target %s: %v", p.ConnID, err)
		conn.Close()
		h.removeConn(conn.ID, conn)
		h.SendClose(conn.ProxyID, conn.ID, "write error")
		return err
	}

	return nil
}

// HandleProxyClose handles a close request from the Server
func (h *Handler) HandleProxyClose(msg *protocol.Message) error {
	p, err := protocol.DecodeProxyClose(msg)
	if err != nil {
		return fmt.Errorf("invalid proxy close message: %w", err)
	}

	h.mu.Lock()
	conn, exists := h.conns[p.ConnID]
	if exists {
		delete(h.conns, p.ConnID)
	}
	h.mu.Unlock()

	if exists {
		log.Printf("Agent: Closing connection %s", p.ConnID)
		conn.Close()
	}

	return nil
}

// readFromTarget reads data from the target and sends it to the Server
func (h *Handler) readFromTarget(conn *AgentTargetConn) {
	defer conn.Close()
	// After the target closes or a write error exits, the connection must be removed from the active
	// connection table, otherwise a long-running agent session leaks AgentTargetConn (G3). The defer
	// only removes its own entry (when rebuilt under the same ID it does not delete the new entry).
	defer h.removeConn(conn.ID, conn)

	buf := make([]byte, 32*1024) // 32KB buffer

	for {
		n, err := conn.Conn.Read(buf)
		if err != nil {
			if err != io.EOF {
				log.Printf("Read error from target %s: %v", conn.ID, err)
			}
			break
		}

		// Send data to the Server. The copy is required: SendMessage only enqueues the message (writeLoop
		// serializes asynchronously) and buf is overwritten on the next Read round -- RDP handshake-style sub-millisecond
		// bursts would read overwritten garbage bytes and corrupt the TLS stream directly (root cause of the
		// intermittent 2026-10-02 acceptance S14 failure)
		dataMsg := protocol.NewMessage(protocol.MessageTypeProxyData, map[string]interface{}{
			"proxyId": conn.ProxyID,
			"connId":  conn.ID,
			"data":    append([]byte(nil), buf[:n]...),
		})

		if err := h.SendMessage(dataMsg); err != nil {
			log.Printf("Failed to send data to server: %v", err)
			break
		}
	}

	// Notify the Server that the connection is closed
	h.SendClose(conn.ProxyID, conn.ID, "target closed")
}

// SendMessage sends a message to the Server
func (h *Handler) SendMessage(msg *protocol.Message) error {
	if !h.running.Load() {
		return fmt.Errorf("handler not running")
	}

	h.mu.RLock()
	sendFunc := h.sendFunc
	h.mu.RUnlock()
	if sendFunc == nil {
		return fmt.Errorf("send function not configured")
	}
	return sendFunc(msg)
}

// SendError sends an error message
func (h *Handler) SendError(proxyID, connID, errMsg string) {
	msg := protocol.NewMessage(protocol.MessageTypeProxyError, map[string]interface{}{
		"proxyId": proxyID,
		"connId":  connID,
		"error":   errMsg,
	})
	h.SendMessage(msg)
}

// SendClose sends a close message
func (h *Handler) SendClose(proxyID, connID, reason string) {
	msg := protocol.NewMessage(protocol.MessageTypeProxyClose, map[string]interface{}{
		"proxyId": proxyID,
		"connId":  connID,
		"reason":  reason,
	})
	h.SendMessage(msg)
}

// Close closes the proxy connection
func (ac *AgentTargetConn) Close() error {
	if !ac.closed.CompareAndSwap(false, true) {
		return nil // already closed
	}
	if ac.sshSess != nil {
		// SSH: close the session (PTY/shell) and the underlying connection, idempotent
		return ac.sshSess.Close()
	}
	return ac.Conn.Close()
}

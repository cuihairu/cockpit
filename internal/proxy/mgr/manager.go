package mgr

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

var (
	// proxyAgentConnTimeout timeout waiting for the agent to establish the target connection. The package-level variable exists only
	// so it can be injected in tests; the default is the production value
	proxyAgentConnTimeout = 30 * time.Second
	// proxyCleanupInterval idle connection cleanup period. Package-level variable only for test injection,
	// default is the production value
	proxyCleanupInterval = 30 * time.Second
)

// Manager proxy manager
type Manager struct {
	server  ServerInterface   // Server interface, used to send messages to the Agent
	db      *storage.DB       // database
	proxies map[string]*Proxy // proxyID -> Proxy
	mu      sync.RWMutex
	ctx     context.Context
	cancel  context.CancelFunc
	running atomic.Bool
}

// ServerInterface Server interface used by the proxy manager to communicate with the Server
type ServerInterface interface {
	SendToAgent(agentID string, msg *protocol.Message) error
	GetAgentConn(agentID string) (AgentConn, bool)
}

// AgentConn Agent connection interface
type AgentConn interface {
	SendMessage(msg *protocol.Message) error
	AgentID() string
}

// Proxy proxy instance
type Proxy struct {
	config   *storage.Proxy
	listener net.Listener
	conns    map[string]*ProxyConn // connID -> ProxyConn
	connSeq  atomic.Uint64
	mu       sync.RWMutex
	ctx      context.Context
	cancel   context.CancelFunc
}

// ProxyConn proxy connection
type ProxyConn struct {
	ID       string
	ProxyID  string
	Conn     net.Conn
	AgentID  string
	Created  time.Time
	LastRead time.Time
	mu       sync.RWMutex
	closed   atomic.Bool
}

// NewManager creates a proxy manager
func NewManager(server ServerInterface, db *storage.DB) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		server:  server,
		db:      db,
		proxies: make(map[string]*Proxy),
		ctx:     ctx,
		cancel:  cancel,
	}
}

// Start starts the proxy manager
func (m *Manager) Start() error {
	if !m.running.CompareAndSwap(false, true) {
		return fmt.Errorf("manager already running")
	}

	// Load enabled proxy configurations
	proxies, err := m.db.ListEnabledProxies()
	if err != nil {
		return fmt.Errorf("load proxies: %w", err)
	}

	// Start each proxy
	for _, proxy := range proxies {
		if err := m.StartProxy(proxy); err != nil {
			log.Printf("Failed to start proxy %s: %v", proxy.ID, err)
		}
	}

	// Start the cleanup goroutine
	go m.cleanupLoop()

	log.Printf("Proxy manager started with %d proxies", len(proxies))
	return nil
}

// Stop stops the proxy manager
func (m *Manager) Stop() {
	if !m.running.CompareAndSwap(true, false) {
		return
	}

	m.cancel()

	// Stop all proxies
	m.mu.Lock()
	for _, proxy := range m.proxies {
		proxy.Stop()
	}
	m.mu.Unlock()

	log.Println("Proxy manager stopped")
}

// StartProxy starts a single proxy
func (m *Manager) StartProxy(config *storage.Proxy) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Check whether it already exists
	if _, exists := m.proxies[config.ID]; exists {
		return fmt.Errorf("proxy %s already running", config.ID)
	}

	// Create the proxy instance
	proxy := &Proxy{
		config: config,
		conns:  make(map[string]*ProxyConn),
	}

	ctx, cancel := context.WithCancel(m.ctx)
	proxy.ctx = ctx
	proxy.cancel = cancel

	// Start listening
	addr := fmt.Sprintf("127.0.0.1:%d", config.RemotePort) // bind locally by default to avoid public exposure
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		cancel()
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	proxy.listener = listener

	m.proxies[config.ID] = proxy

	// Start the goroutine accepting connections
	go m.acceptConnections(proxy)

	log.Printf("Proxy %s (%s) started on port %d, target %s",
		config.ID, config.Name, config.RemotePort, config.Target)
	return nil
}

// StopProxy stops a single proxy
func (m *Manager) StopProxy(proxyID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	proxy, exists := m.proxies[proxyID]
	if !exists {
		return fmt.Errorf("proxy %s not found", proxyID)
	}

	proxy.Stop()
	delete(m.proxies, proxyID)

	log.Printf("Proxy %s stopped", proxyID)
	return nil
}

// ReloadProxy reloads the proxy configuration
func (m *Manager) ReloadProxy(config *storage.Proxy) error {
	// Stop the old one first
	m.StopProxy(config.ID)

	// If it is enabled, start the new one
	if config.Enabled {
		return m.StartProxy(config)
	}

	return nil
}

// acceptConnections accepts connections
func (m *Manager) acceptConnections(proxy *Proxy) {
	for {
		conn, err := proxy.listener.Accept()
		if err != nil {
			select {
			case <-proxy.ctx.Done():
				return
			default:
				log.Printf("Accept error on proxy %s: %v", proxy.config.ID, err)
				continue
			}
		}

		// Handle the new connection
		go m.handleConnection(proxy, conn)
	}
}

// handleConnection handles a new connection
func (m *Manager) handleConnection(proxy *Proxy, clientConn net.Conn) {
	// Generate the connection ID
	connID := fmt.Sprintf("%s-%d", proxy.config.ID, proxy.connSeq.Add(1))

	proxyConn := &ProxyConn{
		ID:      connID,
		ProxyID: proxy.config.ID,
		Conn:    clientConn,
		AgentID: proxy.config.AgentID,
		Created: time.Now(),
		// LastRead is set to the current time on creation: for a new connection that has not sent its
		// first byte, the zero value would make now.Sub(zero) far exceed 5 minutes and the first cleanup
		// tick would force-close an active connection mid-handshake (S3).
		LastRead: time.Now(),
	}

	proxy.mu.Lock()
	proxy.conns[connID] = proxyConn
	proxy.mu.Unlock()

	log.Printf("New connection %s on proxy %s from %s",
		connID, proxy.config.ID, clientConn.RemoteAddr())

	// Send a new connection request to the Agent
	newConnMsg := protocol.NewMessage(protocol.MessageTypeProxyNew, map[string]interface{}{
		"proxyId":   proxy.config.ID,
		"proxyType": proxy.config.ProxyType,
		"target":    proxy.config.Target,
	})
	newConnMsg.Payload["connId"] = connID
	newConnMsg.Payload["newConn"] = true

	if err := m.server.SendToAgent(proxy.config.AgentID, newConnMsg); err != nil {
		log.Printf("Failed to send new conn message to agent %s: %v", proxy.config.AgentID, err)
		clientConn.Close()
		proxy.mu.Lock()
		delete(proxy.conns, connID)
		proxy.mu.Unlock()
		return
	}

	// Start the data reading goroutine
	go m.readFromClient(proxy, proxyConn)

	// Set the connection timeout
	go func() {
		select {
		case <-time.After(proxyAgentConnTimeout):
			if !proxyConn.closed.Load() {
				log.Printf("Connection %s timeout waiting for agent", connID)
				proxyConn.Close()
			}
		case <-proxy.ctx.Done():
		}
	}()
}

// readFromClient reads data from the client and forwards it to the Agent
func (m *Manager) readFromClient(proxy *Proxy, proxyConn *ProxyConn) {
	defer proxyConn.Close()

	buf := make([]byte, 32*1024) // 32KB buffer

	for {
		n, err := proxyConn.Conn.Read(buf)
		if err != nil {
			if err != io.EOF {
				log.Printf("Read error from client %s: %v", proxyConn.ID, err)
			}
			break
		}

		proxyConn.markRead()

		// Forward data to the Agent. The copy is required: SendToAgent enqueues and the write pump serializes
		// asynchronously, and buf is overwritten by the next Read round (same overwrite race as
		// readFromTarget in proxy/handler.go, fixed 2026-10-02)
		dataMsg := protocol.NewMessage(protocol.MessageTypeProxyData, map[string]interface{}{
			"proxyId": proxy.config.ID,
			"connId":  proxyConn.ID,
			"data":    append([]byte(nil), buf[:n]...),
		})

		if err := m.server.SendToAgent(proxy.config.AgentID, dataMsg); err != nil {
			log.Printf("Failed to send data to agent %s: %v", proxy.config.AgentID, err)
			break
		}
	}

	// Notify the Agent to close the connection
	closeMsg := protocol.NewMessage(protocol.MessageTypeProxyClose, map[string]interface{}{
		"proxyId": proxy.config.ID,
		"connId":  proxyConn.ID,
		"reason":  "client closed",
	})
	m.server.SendToAgent(proxy.config.AgentID, closeMsg)
}

// HandleProxyData handles data coming from the Agent
func (m *Manager) HandleProxyData(proxyID, connID string, data []byte) error {
	m.mu.RLock()
	proxy, exists := m.proxies[proxyID]
	m.mu.RUnlock()

	if !exists {
		return fmt.Errorf("proxy %s not found", proxyID)
	}

	proxy.mu.RLock()
	conn, exists := proxy.conns[connID]
	proxy.mu.RUnlock()

	if !exists {
		return fmt.Errorf("connection %s not found", connID)
	}

	if conn.closed.Load() {
		return fmt.Errorf("connection %s already closed", connID)
	}

	// Write the data to the client
	_, err := conn.Conn.Write(data)
	if err != nil {
		log.Printf("Write error to client %s: %v", connID, err)
		conn.Close()
		return err
	}

	return nil
}

// HandleProxyClose handles a close request from the Agent
func (m *Manager) HandleProxyClose(proxyID, connID, reason string) {
	m.mu.RLock()
	proxy, exists := m.proxies[proxyID]
	m.mu.RUnlock()

	if !exists {
		return
	}

	proxy.mu.Lock()
	conn, exists := proxy.conns[connID]
	if exists {
		delete(proxy.conns, connID)
	}
	proxy.mu.Unlock()

	if exists {
		log.Printf("Connection %s closed by agent: %s", connID, reason)
		conn.Close()
	}
}

// GetProxyStatus gets the proxy status
func (m *Manager) GetProxyStatus(proxyID string) (map[string]interface{}, error) {
	m.mu.RLock()
	proxy, exists := m.proxies[proxyID]
	m.mu.RUnlock()

	if !exists {
		return nil, fmt.Errorf("proxy %s not found", proxyID)
	}

	proxy.mu.RLock()
	defer proxy.mu.RUnlock()

	conns := make([]map[string]interface{}, 0, len(proxy.conns))
	for _, conn := range proxy.conns {
		conns = append(conns, map[string]interface{}{
			"id":       conn.ID,
			"remote":   conn.Conn.RemoteAddr().String(),
			"created":  conn.Created,
			"lastRead": conn.lastReadAt(),
			"closed":   conn.closed.Load(),
		})
	}

	return map[string]interface{}{
		"id":          proxy.config.ID,
		"name":        proxy.config.Name,
		"status":      "running",
		"connections": conns,
		"connCount":   len(conns),
	}, nil
}

// GetAllStatus gets the status of all proxies
func (m *Manager) GetAllStatus() []map[string]interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()

	status := make([]map[string]interface{}, 0, len(m.proxies))
	for _, proxy := range m.proxies {
		proxy.mu.RLock()
		conns := make([]map[string]interface{}, 0, len(proxy.conns))
		for _, conn := range proxy.conns {
			conns = append(conns, map[string]interface{}{
				"id":       conn.ID,
				"remote":   conn.Conn.RemoteAddr().String(),
				"created":  conn.Created,
				"lastRead": conn.lastReadAt(),
			})
		}

		status = append(status, map[string]interface{}{
			"id":         proxy.config.ID,
			"name":       proxy.config.Name,
			"agentId":    proxy.config.AgentID,
			"remotePort": proxy.config.RemotePort,
			"target":     proxy.config.Target,
			"status":     "running",
			"connCount":  len(conns),
		})
		proxy.mu.RUnlock()
	}

	return status
}

// cleanupLoop cleans up stale connections
func (m *Manager) cleanupLoop() {
	ticker := time.NewTicker(proxyCleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			m.cleanupIdleConnections()
		case <-m.ctx.Done():
			return
		}
	}
}

// cleanupIdleConnections cleans up idle connections
func (m *Manager) cleanupIdleConnections() {
	m.mu.RLock()
	defer m.mu.RUnlock()

	now := time.Now()
	for _, proxy := range m.proxies {
		proxy.mu.Lock()
		for connID, conn := range proxy.conns {
			// Clean up connections with no read activity for over 5 minutes
			if now.Sub(conn.lastReadAt()) > 5*time.Minute {
				log.Printf("Closing idle connection %s", connID)
				conn.Close()
				delete(proxy.conns, connID)
			}
		}
		proxy.mu.Unlock()
	}
}

// Stop stops the proxy
func (p *Proxy) Stop() {
	p.cancel()

	if p.listener != nil {
		p.listener.Close()
	}

	// Close all connections
	p.mu.Lock()
	for _, conn := range p.conns {
		conn.Close()
	}
	p.conns = make(map[string]*ProxyConn)
	p.mu.Unlock()
}

// Close closes the proxy connection
func (pc *ProxyConn) Close() error {
	if !pc.closed.CompareAndSwap(false, true) {
		return nil // already closed
	}
	return pc.Conn.Close()
}

// markRead records a read activity. The reader goroutine must write LastRead through this method
// while holding conn.mu, exclusive with cleanup/status export (via lastReadAt), to avoid a torn time.Time read (G2).
func (pc *ProxyConn) markRead() {
	pc.mu.Lock()
	pc.LastRead = time.Now()
	pc.mu.Unlock()
}

// lastReadAt reads the last read activity time. Callers (cleanup/status export) hold proxy.mu
// but must still go through this method to hold conn.mu, exclusive with markRead writes (G2).
func (pc *ProxyConn) lastReadAt() time.Time {
	pc.mu.RLock()
	defer pc.mu.RUnlock()
	return pc.LastRead
}

// SendToAgent implements ServerInterface
func (m *Manager) SendToAgent(agentID string, msg *protocol.Message) error {
	return m.server.SendToAgent(agentID, msg)
}

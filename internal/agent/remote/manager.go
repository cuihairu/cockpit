package remote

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
)

// connCleanupInterval is the idle connection cleanup period. The package-level var exists only for test injection,
// the default is the production value
var connCleanupInterval = 30 * time.Second

// Manager is the remote connection manager
type Manager struct {
	connections map[string]*Connection // connID -> Connection
	mu          sync.RWMutex
	ctx         context.Context
	cancel      context.CancelFunc
}

// Connection is a remote connection session
type Connection struct {
	ID         string
	Protocol   protocol.RemoteProtocol
	Target     string // host:port
	ClientConn net.Conn
	TargetConn net.Conn
	CreatedAt  time.Time
	LastActive time.Time
	mu         sync.RWMutex
	closed     atomic.Bool
}

// NewManager creates a remote connection manager
func NewManager() *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		connections: make(map[string]*Connection),
		ctx:         ctx,
		cancel:      cancel,
	}
}

// Start starts the connection manager
func (m *Manager) Start() error {
	// start the cleanup goroutine
	go m.cleanupLoop()
	return nil
}

// Stop stops the connection manager
func (m *Manager) Stop() {
	m.cancel()

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, conn := range m.connections {
		conn.Close()
	}
	m.connections = make(map[string]*Connection)
}

// CreateConnection creates a new connection
func (m *Manager) CreateConnection(connID string, protocol protocol.RemoteProtocol, target string, timeout time.Duration) (*Connection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.connections[connID]; exists {
		return nil, fmt.Errorf("connection %s already exists", connID)
	}

	// connect to the target service
	targetConn, err := net.DialTimeout("tcp", target, timeout)
	if err != nil {
		return nil, fmt.Errorf("connect to target %s failed: %w", target, err)
	}

	conn := &Connection{
		ID:         connID,
		Protocol:   protocol,
		Target:     target,
		TargetConn: targetConn,
		CreatedAt:  time.Now(),
		LastActive: time.Now(),
	}

	m.connections[connID] = conn

	log.Printf("Remote connection created: %s -> %s (%s)", connID, target, protocol)

	return conn, nil
}

// GetConnection gets a connection
func (m *Manager) GetConnection(connID string) (*Connection, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	conn, exists := m.connections[connID]
	return conn, exists
}

// CloseConnection closes a connection
func (m *Manager) CloseConnection(connID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	conn, exists := m.connections[connID]
	if !exists {
		return fmt.Errorf("connection %s not found", connID)
	}

	conn.Close()
	delete(m.connections, connID)

	log.Printf("Remote connection closed: %s", connID)

	return nil
}

// SetClientConn sets the client connection
func (c *Connection) SetClientConn(conn net.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.ClientConn = conn
	c.LastActive = time.Now()
}

// HandleData handles data forwarding
func (c *Connection) HandleData(data []byte, fromClient bool) error {
	c.mu.Lock()
	c.LastActive = time.Now()
	c.mu.Unlock()

	var conn net.Conn
	if fromClient {
		conn = c.TargetConn
	} else {
		conn = c.ClientConn
	}

	if conn == nil {
		return fmt.Errorf("connection not ready")
	}

	_, err := conn.Write(data)
	if err != nil {
		c.Close()
		return fmt.Errorf("write failed: %w", err)
	}

	return nil
}

// StartForwarding starts data forwarding (bidirectional)
func (c *Connection) StartForwarding() {
	// client -> target
	go c.forward(c.ClientConn, c.TargetConn, true)

	// target -> client
	go c.forward(c.TargetConn, c.ClientConn, false)
}

// forward forwards data in one direction
func (c *Connection) forward(src, dst net.Conn, toTarget bool) {
	defer c.Close()

	buf := make([]byte, 32*1024)

	for {
		n, err := src.Read(buf)
		if err != nil {
			if err != io.EOF {
				log.Printf("Forward error on %s: %v", c.ID, err)
			}
			break
		}

		c.mu.Lock()
		c.LastActive = time.Now()
		c.mu.Unlock()

		_, err = dst.Write(buf[:n])
		if err != nil {
			log.Printf("Write error on %s: %v", c.ID, err)
			break
		}
	}
}

// Close closes the connection
func (c *Connection) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil // already closed
	}

	if c.ClientConn != nil {
		c.ClientConn.Close()
	}
	if c.TargetConn != nil {
		c.TargetConn.Close()
	}

	return nil
}

// cleanupLoop cleans up idle connections
func (m *Manager) cleanupLoop() {
	ticker := time.NewTicker(connCleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			m.cleanupIdle()
		case <-m.ctx.Done():
			return
		}
	}
}

// cleanupIdle cleans up connections idle for over 5 minutes
func (m *Manager) cleanupIdle() {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	for id, conn := range m.connections {
		if now.Sub(conn.LastActive) > 5*time.Minute {
			log.Printf("Closing idle connection: %s", id)
			conn.Close()
			delete(m.connections, id)
		}
	}
}

// GetStats gets statistics
func (m *Manager) GetStats() map[string]interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()

	stats := map[string]interface{}{
		"totalConnections": len(m.connections),
	}

	byProtocol := make(map[string]int)
	for _, conn := range m.connections {
		byProtocol[string(conn.Protocol)]++
	}
	stats["byProtocol"] = byProtocol

	return stats
}

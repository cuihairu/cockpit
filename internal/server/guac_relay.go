package server

import (
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
)

// Guacamole target forwarding (design correction 2026-10-02): guacd's target connection no longer dials the
// hostname directly — the server is often on a different network segment from the target (guacd in the cloud, target in the agent's LAN).
// Each session starts a loopback relay listener: guacd dials the relay, and bytes flow over the existing agent WS channel
// (proxy_new/proxy_data/proxy_close, the same proxy pipeline as port forwarding proxy/mgr and the built-in terminal
// api_remote; the agent-side bare TCP dial branch is proxy/handler.go
// HandleProxyNew), and the agent dials host:port from its own network position. The hostname semantics accordingly become
// "an address reachable from the agent side".
//
// The relay binds by default to the local interface IP actually used by the Server's connection to guacd, so a separate container/host
// can dial back along that network path; GUAC_RELAY_BIND_ADDR / GUAC_RELAY_HOST override the bind
// address and the advertised host respectively. The bind address must be a concrete local IP (0.0.0.0/:: not allowed), which shrinks the exposure surface.

// guacRelayPrefix proxyId prefix for Guacamole forwarding sessions. The server side routes proxy_data/
// proxy_close/proxy_error by prefix (same convention as logs:/terminal/vnc) and does not put them into
// proxyMgr (the port-forwarding DB configuration surface).
const guacRelayPrefix = "guac:"

// guacRelay target forwarder for one Guacamole session
type guacRelay struct {
	agentID string
	proxyID string
	target  string // host:port as seen from the agent side
	send    func(agentID string, msg *protocol.Message) error

	ln net.Listener

	mu     sync.Mutex
	conns  map[string]net.Conn // connID → guacd-side connection
	closed bool                // guarded by mu: Close has fired, refuse new connections (S6)
	seq    atomic.Uint64

	closeOnce sync.Once
}

// guacRelayReg session-level forwarder registry (proxyID → relay). Package-level, same convention as
// terminalSessions; server.handleProxyData routes here by prefix and does not depend on Server fields (tests
// can use a zero-value Server to exercise the real dispatch path).
var (
	guacRelayRegMu sync.Mutex
	guacRelayReg   = map[string]*guacRelay{}
)

func guacRelayLookup(proxyID string) *guacRelay {
	guacRelayRegMu.Lock()
	defer guacRelayRegMu.Unlock()
	return guacRelayReg[proxyID]
}

// startGuacRelay starts a loopback relay for same-process/loopback testing only.
func startGuacRelay(agentID, proxyID, target string, send func(string, *protocol.Message) error) (*guacRelay, string, error) {
	return startGuacRelayAt(agentID, proxyID, target, send, "127.0.0.1", "127.0.0.1")
}

// startGuacRelayForGuacd binds to the interface selected by the established
// Server→guacd TCP connection, which is reachable from guacd on a shared routed
// network (including the Docker bridge used by the bundled compose deployment).
func startGuacRelayForGuacd(agentID, proxyID, target string, send func(string, *protocol.Message) error, guacdLocalAddr net.Addr) (*guacRelay, string, error) {
	bindHost, advertisedHost, err := relayAddressForGuacd(guacdLocalAddr)
	if err != nil {
		return nil, "", err
	}
	return startGuacRelayAt(agentID, proxyID, target, send, bindHost, advertisedHost)
}

func relayAddressForGuacd(localAddr net.Addr) (bindHost, advertisedHost string, err error) {
	tcpAddr, ok := localAddr.(*net.TCPAddr)
	if !ok || tcpAddr.IP == nil || tcpAddr.IP.IsUnspecified() {
		return "", "", fmt.Errorf("guacd connection has no concrete local IP")
	}
	bindHost = tcpAddr.IP.String()
	if configured := strings.TrimSpace(os.Getenv("GUAC_RELAY_BIND_ADDR")); configured != "" {
		ip := net.ParseIP(configured)
		if ip == nil || ip.IsUnspecified() {
			return "", "", fmt.Errorf("GUAC_RELAY_BIND_ADDR must be a concrete local IP")
		}
		bindHost = ip.String()
	}
	advertisedHost = strings.TrimSpace(os.Getenv("GUAC_RELAY_HOST"))
	if advertisedHost == "" {
		advertisedHost = bindHost
	}
	if strings.ContainsAny(advertisedHost, " \t\r\n/,") {
		return "", "", fmt.Errorf("GUAC_RELAY_HOST must be a hostname or IP")
	}
	return bindHost, advertisedHost, nil
}

func startGuacRelayAt(agentID, proxyID, target string, send func(string, *protocol.Message) error, bindHost, advertisedHost string) (*guacRelay, string, error) {
	bindIP := net.ParseIP(bindHost)
	if bindIP == nil || bindIP.IsUnspecified() {
		return nil, "", fmt.Errorf("relay bind address must be a concrete local IP")
	}
	if strings.TrimSpace(advertisedHost) == "" || strings.ContainsAny(advertisedHost, " \t\r\n/,") {
		return nil, "", fmt.Errorf("relay advertised host must be a hostname or IP")
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(bindIP.String(), "0"))
	if err != nil {
		return nil, "", fmt.Errorf("listen relay: %w", err)
	}
	r := &guacRelay{
		agentID: agentID,
		proxyID: proxyID,
		target:  target,
		send:    send,
		ln:      ln,
		conns:   make(map[string]net.Conn),
	}
	guacRelayRegMu.Lock()
	guacRelayReg[proxyID] = r
	guacRelayRegMu.Unlock()
	go r.acceptLoop()
	port := ln.Addr().(*net.TCPAddr).Port
	return r, net.JoinHostPort(advertisedHost, fmt.Sprint(port)), nil
}

// Close idempotent shutdown: the listener + all guacd-side connections (notifying the agent to tear each one down).
func (r *guacRelay) Close() {
	r.closeOnce.Do(func() {
		guacRelayRegMu.Lock()
		delete(guacRelayReg, r.proxyID)
		guacRelayRegMu.Unlock()
		_ = r.ln.Close()
		// Close everything and clear it under a single lock: acceptLoop may have already accepted
		// a new connection before the listener closed, and removeConn per snapshot entry would let a conn inserted in that window escape
		// (S6). Hold the lock while setting closed and closing everything, refusing later insertions.
		r.mu.Lock()
		r.closed = true
		for id, conn := range r.conns {
			_ = conn.Close()
			_ = r.send(r.agentID, protocol.NewMessage(protocol.MessageTypeProxyClose, map[string]interface{}{
				"proxyId": r.proxyID,
				"connId":  id,
				"reason":  "session closed",
			}))
		}
		r.conns = make(map[string]net.Conn)
		r.mu.Unlock()
	})
}

func (r *guacRelay) acceptLoop() {
	for {
		conn, err := r.ln.Accept()
		if err != nil {
			return // listener already closed (session ended)
		}
		log.Printf("Guacamole relay accepted guacd connection for %s", r.proxyID)
		go r.handleConn(conn)
	}
}

// handleConn one guacd dial-in: register the connection → have the agent dial the target → start the guacd→agent pump.
// Registration precedes proxy_new: by the time agent return-path data arrives, connID must already be routable.
func (r *guacRelay) handleConn(conn net.Conn) {
	connID := fmt.Sprintf("%s-%d", r.proxyID, r.seq.Add(1))
	r.mu.Lock()
	if r.closed {
		// Close has fired: refuse this connection, must not insert again (S6).
		r.mu.Unlock()
		_ = conn.Close()
		return
	}
	r.conns[connID] = conn
	r.mu.Unlock()

	// Bare TCP branch: the agent does not parse protocol content; the protocol endpoint is guacd (true for SSH/RDP/VNC alike)
	newConnMsg := protocol.NewMessage(protocol.MessageTypeProxyNew, map[string]interface{}{
		"proxyId":   r.proxyID,
		"proxyType": "tcp",
		"target":    r.target,
		"connId":    connID,
		"newConn":   true,
	})
	if err := r.send(r.agentID, newConnMsg); err != nil {
		log.Printf("Guacamole relay: proxy_new to agent %s failed: %v", r.agentID, err)
		r.removeConn(connID, "agent unavailable")
		return
	}
	r.pumpToAgent(conn, connID)
}

// pumpToAgent pump in the guacd → agent direction. On exit (EOF/error) it tears the link down and notifies the agent.
func (r *guacRelay) pumpToAgent(conn net.Conn, connID string) {
	defer r.removeConn(connID, "guacd closed")
	buf := make([]byte, 32*1024)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			dataMsg := protocol.NewMessage(protocol.MessageTypeProxyData, map[string]interface{}{
				"proxyId": r.proxyID,
				"connId":  connID,
				"data":    append([]byte(nil), buf[:n]...),
			})
			if err := r.send(r.agentID, dataMsg); err != nil {
				log.Printf("Guacamole relay: send data to agent %s failed: %v", r.agentID, err)
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				log.Printf("Guacamole relay: read from guacd side %s failed: %v", connID, err)
			}
			return
		}
	}
}

// removeConn tears down one connection: close the guacd-side socket + notify the agent (idempotent — when the
// agent side closes first, it receives a proxy_close for a nonexistent connID and silently ignores it).
func (r *guacRelay) removeConn(connID, reason string) {
	r.mu.Lock()
	conn, ok := r.conns[connID]
	if ok {
		delete(r.conns, connID)
	}
	r.mu.Unlock()
	if !ok {
		return
	}
	log.Printf("Guacamole relay: tearing down %s (%s)", connID, reason)
	_ = conn.Close()
	closeMsg := protocol.NewMessage(protocol.MessageTypeProxyClose, map[string]interface{}{
		"proxyId": r.proxyID,
		"connId":  connID,
		"reason":  reason,
	})
	_ = r.send(r.agentID, closeMsg)
}

// guacRelayWriteTimeout guacd-side data-plane write timeout (review fix batch P1-4): when guacd
// stalls (TCP zero window), a Write without deadline wedges the server's agent readLoop,
// head-of-line blocking every inbound frame of that agent. The package-level variable exists solely for test injection.
var guacRelayWriteTimeout = 30 * time.Second

// guacRelayDeliver agent → guacd direction (routed in by server.handleProxyData).
func guacRelayDeliver(proxyID, connID string, data []byte) error {
	r := guacRelayLookup(proxyID)
	if r == nil {
		return fmt.Errorf("relay %s not found", proxyID)
	}
	r.mu.Lock()
	conn, ok := r.conns[connID]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("relay conn %s not found", connID)
	}
	// Set the deadline before writing: when guacd stalls the write fails → removeConn tears the connection down, readLoop does not wedge
	_ = conn.SetWriteDeadline(time.Now().Add(guacRelayWriteTimeout))
	_, err := conn.Write(data)
	if err != nil {
		r.removeConn(connID, "write to guacd failed")
	}
	return err
}

// guacRelayHandleClose agent-side close (target disconnect/write error) → close the guacd-side connection,
// and guacd then takes the protocol-level error path towards the browser.
func guacRelayHandleClose(proxyID, connID, reason string) {
	r := guacRelayLookup(proxyID)
	if r == nil {
		return
	}
	r.removeConn(connID, "target closed: "+reason)
}

// guacRelayHandleError agent failed to dial the target (SendError) → close the guacd-side connection,
// so guacd's connect fails immediately instead of hanging until timeout.
func guacRelayHandleError(proxyID, connID, errMsg string) {
	r := guacRelayLookup(proxyID)
	if r == nil {
		return
	}
	if connID == "" {
		// An error without connId cannot locate a connection, so tear down the whole relay (guacd connect is certain to fail)
		log.Printf("Guacamole relay: agent error (no connId), closing relay %s: %s", proxyID, errMsg)
		r.Close()
		return
	}
	log.Printf("Guacamole relay: agent dial failed for %s: %s", connID, errMsg)
	r.removeConn(connID, "agent dial failed: "+errMsg)
}

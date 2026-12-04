package probeagent

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuihairu/cockpit/core/backoff"
	"github.com/cuihairu/cockpit/core/heartbeat"
	"github.com/cuihairu/cockpit/core/platform"
	"github.com/cuihairu/cockpit/core/register"
	"github.com/cuihairu/cockpit/core/report"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/gorilla/websocket"
)

// Upstream chain timing (profile §4.2: send-on-migrate + full-report fallback every 10×interval).
var (
	upstreamHeartbeatInterval = 30 * time.Second
	upstreamReconnectDelay    = 5 * time.Second
	upstreamReconnectMaxDelay = 10 * time.Second
	upstreamFallbackFloor     = 30 * time.Second
	upstreamFallbackCeiling   = 10 * time.Minute
)

// upstreamOutboundQueue upstream queue capacity (reports are small messages, 128 is enough to buffer disconnects).
const upstreamOutboundQueue = 128

// DeriveProbeID probe ID: explicit agent_id wins; otherwise probe-<hostname>[-<machine-id
// first 8>]. The probe- prefix distinguishes it from the host agent's agent- — two agents on one machine colliding on an ID would kick each other's registration.
func DeriveProbeID(explicit, hostname, machineID string) string {
	if explicit != "" {
		return explicit
	}
	id := "probe-" + hostname
	if len(machineID) > 8 {
		machineID = machineID[:8]
	}
	if machineID != "" {
		id += "-" + machineID
	}
	return id
}

// Upstream the upstream chain to the server (B5b): trimmed connection lifecycle — dial,
// register, heartbeat, probe_report uplink, read loop, reconnect on drop. Reuses the core trio
// (register/heartbeat/report) like internal/agent does; no capability probing / no RPC provider / no proxy.
type Upstream struct {
	a         *Agent
	serverURL string
	secret    string
	version   string

	mu         sync.RWMutex
	conn       *websocket.Conn
	writeMu    sync.Mutex
	registered atomic.Bool
	resolvedID string
	startedAt  time.Time

	ctx      context.Context
	cancel   context.CancelFunc
	stopOnce sync.Once

	outbound   chan *protocol.Message
	upstream   *report.Upstream
	registrar  *register.Registrar
	heartbeats *heartbeat.Loop
	codec      *protocol.Codec

	reconnecting atomic.Bool
	// notify uplink signal: both send-on-migrate and the fallback ticker trigger one full report.
	// Alert runs inside the Guard-locked callback chain; Notify only enqueues, never reads back (same Alerter contract).
	notify chan struct{}
	// fallbackInterval fallback reporting period (clamped at construction to 10× the global interval).
	fallbackInterval time.Duration
	// reconnectInitial/Max reconnect backoff parameters (snapshotted from the package-level defaults at
	// construction — package-level variables must be set before NewUpstream; reading the
	// fields leaves no data-race surface between in-flight goroutines and test parameter restoration).
	reconnectInitial time.Duration
	reconnectMax     time.Duration
}

// NewUpstream assembles the upstream chain (only meaningful with a non-empty cfg.Server; the once mode does not assemble it).
func NewUpstream(a *Agent, cfg *Config, version string) *Upstream {
	fallback := clampFallbackInterval(cfg.Interval.D() * 10)
	ctx, cancel := context.WithCancel(context.Background())
	u := &Upstream{
		a:         a,
		serverURL: cfg.Server,
		secret:    cfg.Secret,
		version:   version,
		startedAt: time.Now(),
		ctx:       ctx,
		cancel:    cancel,
		outbound:  make(chan *protocol.Message, upstreamOutboundQueue),
		codec:     protocol.NewCodec(),
		notify:    make(chan struct{}, 1),

		fallbackInterval: fallback,

		reconnectInitial: upstreamReconnectDelay,
		reconnectMax:     upstreamReconnectMaxDelay,
	}
	u.resolvedID = DeriveProbeID(cfg.AgentID, u.hostname(), u.machineID())

	// Unified uplink (core/report): inject connection facts / registration gate / write-failure handling
	u.upstream = report.New(ctx, u.outbound, u.codec,
		func() *websocket.Conn {
			u.mu.RLock()
			defer u.mu.RUnlock()
			return u.conn
		},
		&u.writeMu,
		func() bool { return u.registered.Load() },
		func() {
			u.registered.Store(false)
			go u.reconnect()
		})
	// Register online (core/register): probe metadata + transport injection
	u.registrar = register.New(
		register.Config{
			AgentID:  u.resolvedID,
			Secret:   cfg.Secret,
			Version:  version,
			Metadata: map[string]interface{}{"role": "probe"},
		},
		register.Facts{MachineID: u.machineID},
		func(m *protocol.Message) error { return u.upstream.WriteNow(m) },
		u.readRegisterResp,
		func() { u.registered.Store(true) },
		nil) // the probe has no vault NAS bootstrap (the server does not hand out nasTargets to a probe agent)
	// Heartbeat (core/heartbeat): the probe injects no service surface / system info (the Services empty closure
	// must still be given explicitly — a nil func panics straight at Beat's packing site)
	u.heartbeats = heartbeat.New(ctx, heartbeat.Options{
		AgentID:    func() string { return u.resolvedID },
		StartedAt:  func() time.Time { return u.startedAt },
		Services:   func() []protocol.RemoteServicePayload { return nil },
		Registered: func() bool { return u.registered.Load() },
		Send:       u.upstream.Enqueue,
		OnSendFail: func() { go u.reconnect() },
	})
	return u
}

// hostname host name (used for ID derivation; landing in the ID string when unavailable is harmless).
func (u *Upstream) hostname() string {
	h, _ := os.Hostname()
	return h
}

// machineID platform machine identity (the platform layer assembly default may be nil, same empty-string semantics as an empty machineID).
func (u *Upstream) machineID() string {
	h := platform.Current()
	if h == nil {
		return ""
	}
	return h.MachineID()
}

// Registered observation of the registration let-through gate (for tests).
func (u *Upstream) Registered() bool { return u.registered.Load() }

// ID the derived probe ID.
func (u *Upstream) ID() string { return u.resolvedID }

// Notify asks for one immediate full report uplink (send-on-migrate). Guard-locked callback path is safe:
// it only enqueues a signal and never reads back Agent/Guard state (same Alerter contract).
func (u *Upstream) Notify() {
	select {
	case u.notify <- struct{}{}:
	default:
	}
}

// clampFallbackInterval clamps the fallback period to [30s, 10m]: too small an interval risks a
// stampede, too large a one lets the loss-of-contact window run away.
func clampFallbackInterval(d time.Duration) time.Duration {
	if d < upstreamFallbackFloor {
		d = upstreamFallbackFloor
	}
	if d > upstreamFallbackCeiling {
		d = upstreamFallbackCeiling
	}
	return d
}

// Run blocks, running the upstream chain until Stop: dial → register → write loop / heartbeat / read loop / report worker;
// drops reconnect with backoff. The return value is always nil (errors only log; recovery is the reconnect's job).
func (u *Upstream) Run() error {
	if err := u.connect(); err != nil {
		log.Printf("probe upstream connect failed: %v", err)
		go u.reconnect()
	} else if err := u.register(); err != nil {
		if u.ctx.Err() != nil {
			return nil
		}
		log.Printf("probe upstream register failed: %v", err)
		u.closeConn()
		go u.reconnect()
	}
	go u.upstream.Run()
	go u.heartbeats.Run(upstreamHeartbeatInterval)
	go u.messageLoop()
	go u.reportWorker()
	<-u.ctx.Done()
	return nil
}

// Stop stops the upstream chain (idempotent): cancel ctx + close the connection.
func (u *Upstream) Stop() {
	u.stopOnce.Do(func() {
		u.cancel()
		u.closeConn()
	})
}

// connect dials (wss forces HTTP/1.1, same as the host agent — ALPN negotiating h2 gets the
// Upgrade header stripped by the reverse proxy, yielding 400).
func (u *Upstream) connect() error {
	log.Printf("probe upstream connecting to %s...", u.serverURL)
	dialer := *websocket.DefaultDialer // value copy; never mutate the global singleton
	dialer.HandshakeTimeout = 10 * time.Second
	if dialer.TLSClientConfig == nil {
		dialer.TLSClientConfig = &tls.Config{}
	}
	dialer.TLSClientConfig.NextProtos = []string{"http/1.1"}

	conn, _, err := dialer.Dial(u.serverURL, nil)
	if err != nil {
		return err
	}
	u.mu.Lock()
	u.conn = conn
	u.registered.Store(false)
	u.mu.Unlock()
	return nil
}

// register registers online (core/register: message / first-packet direct write / handshake / let-through gate).
func (u *Upstream) register() error {
	_, _, err := u.registrar.Register(u.startedAt, []protocol.Capability{{Type: "probe"}}, nil)
	return err
}

// readRegisterResp reads the registration response: snapshot conn under the lock —
// Stop/reconnect can nil it concurrently, and a bare read would pass nil into ReadMessage and panic.
func (u *Upstream) readRegisterResp() (*protocol.Message, error) {
	u.mu.RLock()
	conn := u.conn
	u.mu.RUnlock()
	if conn == nil {
		return nil, fmt.Errorf("probe agent not connected")
	}
	return u.codec.ReadMessage(conn)
}

// closeConn closes the current connection and resets the registration gate.
func (u *Upstream) closeConn() {
	u.mu.Lock()
	conn := u.conn
	u.conn = nil
	u.registered.Store(false)
	u.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// reconnect reconnects on disconnect: a CAS guards against concurrent loops; it waits reconnectDelay
// first, then always retries at the capped interval (core/backoff), and the wait can be interrupted by
// Stop. It does not start another read loop — messageLoop is a single instance for its whole lifetime and snapshots itself onto the new connection after a successful reconnect.
func (u *Upstream) reconnect() {
	if !u.reconnecting.CompareAndSwap(false, true) {
		return
	}
	defer u.reconnecting.Store(false)

	u.closeConn()
	it := backoff.Start(backoff.Policy{Initial: u.reconnectInitial, Max: u.reconnectMax})
	for {
		if !backoff.Wait(u.ctx, it.Next()) {
			return
		}
		if err := u.connect(); err != nil {
			log.Printf("probe upstream reconnect failed: %v", err)
			continue
		}
		if err := u.register(); err != nil {
			log.Printf("probe upstream re-register failed: %v", err)
			u.closeConn()
			continue
		}
		log.Printf("probe upstream reconnected")
		return
	}
}

// messageLoop the sole read loop for its whole lifetime (gorilla forbids concurrent readers on one
// connection — after a read error it hands off to reconnect and returns to the snapshot loop to await
// the new connection, which reconnect does not start another): during the registration-response window
// (registered=false) it yields to the registrar for exclusive reads so it cannot steal the registration response. Consumes server downlink (ping→pong, RPC reject — the probe has no provider, fail fast and show it).
func (u *Upstream) messageLoop() {
	for {
		u.mu.RLock()
		conn := u.conn
		u.mu.RUnlock()
		if conn == nil || !u.registered.Load() {
			select {
			case <-u.ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		msg, err := u.codec.ReadMessage(conn)
		if err != nil {
			select {
			case <-u.ctx.Done():
				return
			default:
			}
			log.Printf("probe upstream read failed: %v", err)
			go u.reconnect()
			// yield to reconnect: wait for closeConn to reset before returning to the snapshot loop, avoiding hot reads on a dead connection
			select {
			case <-u.ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		u.handleMessage(msg)
	}
}

// handleMessage dispatches server downlink.
func (u *Upstream) handleMessage(msg *protocol.Message) {
	switch msg.Type {
	case protocol.MessageTypePing:
		resp := protocol.NewMessage(protocol.MessageTypeHeartbeat, map[string]interface{}{
			"status":     "pong",
			"serverTime": time.Now().Unix(),
		})
		resp.ID = msg.ID
		if err := u.upstream.Enqueue(resp); err != nil {
			log.Printf("probe upstream pong: %v", err)
		}
	case protocol.MessageTypeRPCRequest:
		resp := protocol.NewMessage(protocol.MessageTypeRPCResponse, map[string]interface{}{
			"status": "error",
			"error":  "probe agent has no rpc providers",
		})
		resp.ID = msg.ID
		if err := u.upstream.Enqueue(resp); err != nil {
			log.Printf("probe upstream rpc reject: %v", err)
		}
	default:
		// heartbeat ack / registration ack (read directly by the registrar on reconnect) stays silent
	}
}

// reportWorker the report worker: send-on-migrate (the notify signal) and the 10×interval fallback
// both send the full report; while unregistered it queues behind the core/report gate and flushes once registered.
func (u *Upstream) reportWorker() {
	fallback := time.NewTicker(u.fallbackInterval)
	defer fallback.Stop()
	for {
		select {
		case <-u.ctx.Done():
			return
		case <-u.notify:
		case <-fallback.C:
		}
		if err := u.upstream.Enqueue(u.a.UpstreamMessage()); err != nil {
			log.Printf("probe upstream report: %v", err)
		}
	}
}

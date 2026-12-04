// Package report unified upstream (agent-core ① common capability layer). All submodules' outbound
// messages queue via Enqueue; Run writes serially single-threaded — gorilla forbids concurrent
// writers on one connection. The registration gate, connection facts, and write-failure handling are injected by the assembler; core stays zero-business,
// zero-platform. The internal/protocol dependency is an architecture-doc §8 whitelist exception (one protocol).
package report

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/gorilla/websocket"
)

// pollInterval is the registration-gate polling period (same value as the original agent.go waitRegistered).
var pollInterval = 100 * time.Millisecond

// Upstream is the unified upstream writer.
type Upstream struct {
	ctx   context.Context
	queue chan *protocol.Message
	codec *protocol.Codec
	// conn is a snapshot of the connection fact (the assembler fetches the current conn under lock;
	// Stop/reconnect may set it concurrently to nil -- a bare read would pass nil into ReadMessage/WriteMessage)
	conn func() *websocket.Conn
	// lock is the connection-level write mutex: the queue write and the registration first-packet direct write share the same one
	lock *sync.Mutex
	// registered is the registration gate (polled before Run consumes messages)
	registered func() bool
	// onWriteErr handles write failure (agent side: reset registered + trigger reconnect)
	onWriteErr func()
}

// New assembles the upstream; the queue is held and passed in by the assembler (tests may preset/observe it), capacity semantics unchanged.
func New(ctx context.Context, queue chan *protocol.Message, codec *protocol.Codec,
	conn func() *websocket.Conn, lock *sync.Mutex,
	registered func() bool, onWriteErr func()) *Upstream {
	return &Upstream{
		ctx:        ctx,
		queue:      queue,
		codec:      codec,
		conn:       conn,
		lock:       lock,
		registered: registered,
		onWriteErr: onWriteErr,
	}
}

// Enqueue enqueues a business message (non-blocking: it errors on shutdown or a full queue).
func (u *Upstream) Enqueue(msg *protocol.Message) error {
	select {
	case u.queue <- msg:
		return nil
	case <-u.ctx.Done():
		return fmt.Errorf("agent stopped")
	default:
		return fmt.Errorf("agent outbound queue full")
	}
}

// WriteNow writes directly without going through the queue (the registration first-packet
// goes through here: before registration completes, Run's gate lets no queue message through).
func (u *Upstream) WriteNow(msg *protocol.Message) error {
	conn := u.conn()
	if conn == nil {
		return fmt.Errorf("agent not connected")
	}
	u.lock.Lock()
	defer u.lock.Unlock()
	return u.codec.WriteMessage(conn, msg)
}

// Run consumes the queue until ctx is canceled: each message first passes the
// registration gate, and after a write failure invokes the onWriteErr callback then keeps consuming (the
// next message waits at the gate to re-register; the original writeLoop semantics -- a write failure does not terminate the loop, registration is restored on the reconnect side).
func (u *Upstream) Run() {
	for {
		select {
		case <-u.ctx.Done():
			return
		case msg := <-u.queue:
			if err := WaitRegistered(u.ctx, u.registered); err != nil {
				return
			}
			if err := u.write(msg); err != nil {
				log.Printf("Send message failed: %v", err)
				if u.onWriteErr != nil {
					u.onWriteErr()
				}
			}
		}
	}
}

// write serializes the write under lock.
func (u *Upstream) write(msg *protocol.Message) error {
	conn := u.conn()
	if conn == nil {
		return fmt.Errorf("agent not connected")
	}
	u.lock.Lock()
	defer u.lock.Unlock()
	return u.codec.WriteMessage(conn, msg)
}

// WaitRegistered is the registration gate: polls registered until it lets through or ctx is canceled.
func WaitRegistered(ctx context.Context, registered func() bool) error {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		if registered() {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("agent stopped")
		case <-ticker.C:
		}
	}
}

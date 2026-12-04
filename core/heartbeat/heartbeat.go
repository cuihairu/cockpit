// Package heartbeat heartbeat and liveness (agent-core ① common capability layer): periodically
// packages and enqueues to the unified upstream; silently skips when not registered; a send failure triggers the reconnect callback. Snapshot facts (ID / start time /
// service surface / system info) are injected by the assembler; core stays zero-business, zero-platform.
package heartbeat

import (
	"context"
	"log"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
)

// Options are the injection points for snapshot facts and handling (all optional: omitting one means the corresponding
// capability does not exist -- a missing Registered is treated as unregistered and silently skipped).
type Options struct {
	AgentID    func() string
	StartedAt  func() time.Time
	Services   func() []protocol.RemoteServicePayload
	SystemInfo func() interface{} // nil carries no systemInfo field (the original collector nil semantics)
	Registered func() bool
	Send       func(*protocol.Message) error
	OnSendFail func()
}

// Loop is the heartbeat loop.
type Loop struct {
	ctx context.Context
	o   Options
}

// New assembles the loop.
func New(ctx context.Context, o Options) *Loop {
	return &Loop{ctx: ctx, o: o}
}

// Run runs the heartbeat loop until ctx is canceled. The interval argument is read when Run starts
// (the package-level var injection-point convention: a test may change the value after New and before go Run).
func (l *Loop) Run(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			l.Beat()
		case <-l.ctx.Done():
			return
		}
	}
}

// Beat is one heartbeat: silently skips when not registered; otherwise packages and enqueues, and a failure triggers the reconnect callback.
func (l *Loop) Beat() {
	if l.o.Registered == nil || !l.o.Registered() {
		return
	}

	payload := map[string]any{
		"agentId":   l.o.AgentID(),
		"status":    "online",
		"startedAt": l.o.StartedAt().Unix(),
		// the service surface is carried back from the cache (background re-probing; no probe request is sent here)
		"services": l.o.Services(),
	}
	if l.o.SystemInfo != nil {
		if info := l.o.SystemInfo(); info != nil {
			payload["systemInfo"] = info
		}
	}

	if err := l.o.Send(protocol.NewMessage(protocol.MessageTypeHeartbeat, payload)); err != nil {
		log.Printf("Send heartbeat failed: %v", err)
		if l.o.OnSendFail != nil {
			l.o.OnSendFail()
		}
	}
}

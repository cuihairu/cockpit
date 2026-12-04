// Package execlog is agent-side execution trace logging (agent-core §2 capability 8): each execution action
// enters an in-memory ring and is batched upstream with exec_log messages; the server aggregates them into the audit table. Sending is best-effort
// by policy—a failed batch is dropped, never backpressuring/blocking business execution paths; upstream core/report has
// its own queue and reconnect, so no secondary buffering is done here.
package execlog

import (
	"context"
	"log"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
)

// DefaultCapacity is the upstream buffer limit: drop the oldest when full (trace logging is an observability surface, not backpressure on business).
const DefaultCapacity = 256

// errorClip truncates upstream error summaries (same order of magnitude as the server-side detail line width).
const errorClip = 256

// valueClip truncates input scalar values.
const valueClip = 128

// sensitiveKeyRe: a matching input key removes the whole entry (credential discipline: passwords/private keys/tokens never enter trace logs,
// same policy as proxy credentials "never persisted, never in logs/audit"). env = stack.file.save's
// .env plaintext credential payload (2026-10-12 acceptance confirmed leak: raw SECRET=... text entered trace upstream
// and landed in the audit table); the key name is the credential carrier, so the whole entry is removed.
var sensitiveKeyRe = regexp.MustCompile(`(?i)pass|secret|token|credential|private|env`)

// Recorder is the execution trace recorder: concurrency-safe, Record can be called from any goroutine.
type Recorder struct {
	mu      sync.Mutex
	pending []protocol.ExecLogEntry
	send    func(*protocol.Message) error
}

// New creates a recorder; send is the upstream outlet (production = core/report Enqueue adapter, test = capture stub).
func New(capacity int, send func(*protocol.Message) error) *Recorder {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	return &Recorder{
		pending: make([]protocol.ExecLogEntry, 0, capacity),
		send:    send,
	}
}

// Record appends one trace entry (ID/Time defaults are filled in).
func (r *Recorder) Record(e protocol.ExecLogEntry) {
	if e.ID == "" {
		e.ID = protocol.GenerateID()
	}
	if e.Time == 0 {
		e.Time = time.Now().Unix()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) >= cap(r.pending) {
		r.pending = r.pending[1:]
	}
	r.pending = append(r.pending, e)
}

// RecordCall records one execution call (dedicated router instrumentation): status is derived from callErr,
// params go through Sanitize, and the error summary is truncated.
func (r *Recorder) RecordCall(providerName, action string, d time.Duration, callErr error, params map[string]interface{}) {
	e := protocol.ExecLogEntry{
		Provider:   providerName,
		Action:     action,
		Status:     protocol.ExecStatusSuccess,
		DurationMs: d.Milliseconds(),
		Params:     Sanitize(params),
	}
	if callErr != nil {
		e.Status = protocol.ExecStatusFailure
		e.Error = clip(callErr.Error(), errorClip)
	}
	r.Record(e)
}

// Flush sends the buffer upstream in a batch (no-op on an empty batch). A failed send discards the batch: execution trace logging is an observability
// surface; retrying on failure would amplify queue pressure during execution peaks, and server auditing contracts on "best effort".
func (r *Recorder) Flush() error {
	r.mu.Lock()
	if len(r.pending) == 0 {
		r.mu.Unlock()
		return nil
	}
	entries := r.pending
	r.pending = make([]protocol.ExecLogEntry, 0, cap(entries))
	r.mu.Unlock()
	return r.send(protocol.NewMessage(protocol.MessageTypeExecLog, map[string]interface{}{
		"entries": entries,
	}))
}

// Run periodically batches upstream; after ctx cancellation it does a final Flush (shutdown does not lose recorded-but-unsent batches).
func (r *Recorder) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := r.Flush(); err != nil {
				log.Printf("execlog final flush: %v", err)
			}
			return
		case <-t.C:
			if err := r.Flush(); err != nil {
				log.Printf("execlog flush: %v", err)
			}
		}
	}
}

// Sanitize summarizes params: matching sensitive keys are removed entirely; scalar values are truncated; composite values record only their shape, unexpanded
// (nested values may hide credentials, and expanding them would bypass the key-name check).
func Sanitize(params map[string]interface{}) map[string]string {
	if len(params) == 0 {
		return nil
	}
	out := make(map[string]string, len(params))
	for k, v := range params {
		if sensitiveKeyRe.MatchString(k) {
			continue
		}
		switch x := v.(type) {
		case string:
			out[k] = clip(x, valueClip)
		case float64:
			out[k] = strconv.FormatFloat(x, 'g', -1, 64)
		case bool:
			out[k] = strconv.FormatBool(x)
		case nil:
			out[k] = ""
		default:
			out[k] = "…"
		}
	}
	return out
}

// clip truncates a summary (appends … when too long).
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

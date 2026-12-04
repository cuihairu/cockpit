package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/core/healthprobe"
)

// ============ Service health probes and self-healing (service management plane · policy layer) ============
//
// See docs/guide/service-health-design.md: a policy layer attached to the service provider,
// agent-side periodic probing (three types: http/tcp/systemd, D4); failThreshold
// consecutive failures mark down and trigger self-healing (D5). Heal targets must be whitelisted
// (D6, the second gate of dual-end validation); restart reuses the ServiceProvider.DoAction
// execution-layer path (D1, no separate systemctl channel); a unit-level sliding-window ledger
// prevents restart storms (D7). Events go into a ring buffer, collected by the server polling service.health.status periodically (D8, zero protocol changes).
//
// This file only does "judging and throttling": what counts as unhealthy, whether to act, and how often.
// All execution primitives (restart/ is-active) come from the execution layer.

const (
	// healthEventRingCap event ring buffer cap (D8): the server collects via 30s polling,
	// far from full at normal cadence; on long server disconnect drop oldest keep newest
	healthEventRingCap = 256
	// healthMaxProbes per-host probe count limit (config explosion defense)
	healthMaxProbes = 32

	// Numeric ranges and defaults (D12; the server validates by the same rules)
	healthMinInterval      = 5
	healthMaxInterval      = 3600
	healthDefaultInterval  = 30
	healthMinTimeout       = 1
	healthMaxTimeout       = 30
	healthDefaultTimeout   = 5
	healthMaxThreshold     = 60
	healthDefaultThreshold = 3
	healthMinBackoffWindow = 60
	healthMaxBackoffWindow = 86400
	healthMaxRestarts      = 10

	healthDefaultBackoffWindow    = 600
	healthDefaultMaxRestartsInWin = 3

	// healthBodyDrain http probes drain a little body before closing (connection reuse + RST noise prevention)
	healthBodyDrain = 4 << 10

	// healthDetailClip event/error detail truncation (keeps long stderr from blowing up the event ring)
	healthDetailClip = 200
)

// Event kinds (the server groups them by kind into audit/alert/notification, D9)
const (
	healthEventDown       = "probe_down"
	healthEventRecovered  = "probe_recovered"
	healthEventHealed     = "heal_restarted"
	healthEventHealFailed = "heal_failed"
	healthEventBlocked    = "heal_blocked"
	healthEventBackoff    = "heal_backoff"
)

// HealthProbe defines a single probe (server storage = dispatched payload; D12 field semantics in the design doc)
type HealthProbe struct {
	ID                  string `json:"id"`
	Type                string `json:"type"` // http / tcp / systemd
	Target              string `json:"target"`
	ExpectStatus        int    `json:"expectStatus"` // http only; 0 treated as 200
	IntervalSec         int    `json:"intervalSec"`
	TimeoutSec          int    `json:"timeoutSec"`
	FailThreshold       int    `json:"failThreshold"`
	Heal                bool   `json:"heal"`
	Unit                string `json:"unit"` // self-heal target; systemd type defaults to target
	BackoffWindowSec    int    `json:"backoffWindowSec"`
	MaxRestartsInWindow int    `json:"maxRestartsInWindow"`
}

// HealthConfig is the per-host full config (full-replacement semantics, D3)
type HealthConfig struct {
	Probes    []HealthProbe `json:"probes"`
	Whitelist []string      `json:"whitelist"`
}

// healthProbeState is the runtime state of a single probe (snapshotted into the server cache for offline gray state, D8).
// Judgment lives in core/healthprobe.Guard (P6): semantics, consecutive-fail counts, fault windows
// are synced into this struct on every result. OpenWindow non-nil ⟺ Faulty during judgment (Guard's
// invariant: a window opens only on Faulty and closes only on Healthy).
type healthProbeState struct {
	Status           string               `json:"status"` // ok / fail / unknown (last probe result, not the judgment state)
	Semantics        string               `json:"semantics,omitempty"`
	LastCheck        int64                `json:"lastCheck"`
	ConsecutiveFails int                  `json:"consecutiveFails"`
	LastError        string               `json:"lastError,omitempty"`
	LastHeal         *healthHealRec       `json:"lastHeal,omitempty"`
	OpenWindow       *healthprobe.Window  `json:"openWindow,omitempty"`
	RecentWindows    []healthprobe.Window `json:"recentWindows,omitempty"`
}

// healthHealRec is the most recent self-heal decision record (including why no action was taken; dashboard-visible)
type healthHealRec struct {
	Time       int64  `json:"time"`
	Unit       string `json:"unit"`
	Result     string `json:"result"` // restarted / restart_failed / blocked_whitelist / backoff_skipped
	Detail     string `json:"detail,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
}

// healthEvent collected event (drain semantics: cleared once the server fetches it)
type healthEvent struct {
	Time    int64  `json:"time"`
	ProbeID string `json:"probeId"`
	Kind    string `json:"kind"`
	Unit    string `json:"unit,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// healthProbeIDRe probe id: starts with lowercase alnum, may contain hyphens (D12)
var healthProbeIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// validateHealthConfig validates before loading (D12): default filling + shape/range whitelist.
// Reject the whole package — the config is atomic, no partial application. The server runs its own
// same-rule validation at save time (both-ends same-rules discipline; rules too simple for a shared package).
func validateHealthConfig(cfg *HealthConfig) error {
	if len(cfg.Probes) == 0 {
		return fmt.Errorf("probes must not be empty")
	}
	if len(cfg.Probes) > healthMaxProbes {
		return fmt.Errorf("too many probes (%d > %d)", len(cfg.Probes), healthMaxProbes)
	}
	seen := map[string]bool{}
	for i := range cfg.Probes {
		p := &cfg.Probes[i]
		if !healthProbeIDRe.MatchString(p.ID) {
			return fmt.Errorf("probe[%d]: invalid id %q (expect lowercase alnum/hyphen, <=64)", i, p.ID)
		}
		if seen[p.ID] {
			return fmt.Errorf("probe[%d]: duplicate id %q", i, p.ID)
		}
		seen[p.ID] = true

		switch p.Type {
		case "http":
			u, err := url.Parse(p.Target)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("probe %q: invalid http target %q (expect absolute http(s) URL)", p.ID, p.Target)
			}
			if p.ExpectStatus == 0 {
				p.ExpectStatus = http.StatusOK
			}
			if p.ExpectStatus < 100 || p.ExpectStatus > 599 {
				return fmt.Errorf("probe %q: expectStatus %d out of range [100,599]", p.ID, p.ExpectStatus)
			}
		case "tcp":
			host, portStr, err := net.SplitHostPort(p.Target)
			if err != nil || host == "" {
				return fmt.Errorf("probe %q: invalid tcp target %q (expect host:port)", p.ID, p.Target)
			}
			port, err := strconv.Atoi(portStr)
			if err != nil || port < 1 || port > 65535 {
				return fmt.Errorf("probe %q: invalid tcp port %q", p.ID, portStr)
			}
		case "systemd":
			if !serviceUnitNameRe.MatchString(p.Target) {
				return fmt.Errorf("probe %q: systemd target %q must be a *.service unit", p.ID, p.Target)
			}
		default:
			return fmt.Errorf("probe %q: unsupported type %q (allowed: http tcp systemd)", p.ID, p.Type)
		}

		if p.IntervalSec == 0 {
			p.IntervalSec = healthDefaultInterval
		}
		if p.IntervalSec < healthMinInterval || p.IntervalSec > healthMaxInterval {
			return fmt.Errorf("probe %q: intervalSec %d out of range [%d,%d]", p.ID, p.IntervalSec, healthMinInterval, healthMaxInterval)
		}
		if p.TimeoutSec == 0 {
			p.TimeoutSec = healthDefaultTimeout
		}
		if p.TimeoutSec < healthMinTimeout || p.TimeoutSec > healthMaxTimeout {
			return fmt.Errorf("probe %q: timeoutSec %d out of range [%d,%d]", p.ID, p.TimeoutSec, healthMinTimeout, healthMaxTimeout)
		}
		if p.FailThreshold == 0 {
			p.FailThreshold = healthDefaultThreshold
		}
		if p.FailThreshold > healthMaxThreshold {
			return fmt.Errorf("probe %q: failThreshold %d out of range [1,%d]", p.ID, p.FailThreshold, healthMaxThreshold)
		}
		// Heal fields: when heal=false, unit defaults to target (systemd type), the rest zeroed
		if !p.Heal {
			if p.Unit == "" && p.Type == "systemd" {
				p.Unit = p.Target
			}
			p.BackoffWindowSec, p.MaxRestartsInWindow = 0, 0
			continue
		}
		if p.Unit == "" && p.Type == "systemd" {
			p.Unit = p.Target
		}
		if !serviceUnitNameRe.MatchString(p.Unit) {
			return fmt.Errorf("probe %q: heal unit %q must be a *.service unit", p.ID, p.Unit)
		}
		if p.BackoffWindowSec == 0 {
			p.BackoffWindowSec = healthDefaultBackoffWindow
		}
		if p.BackoffWindowSec < healthMinBackoffWindow || p.BackoffWindowSec > healthMaxBackoffWindow {
			return fmt.Errorf("probe %q: backoffWindowSec %d out of range [%d,%d]", p.ID, p.BackoffWindowSec, healthMinBackoffWindow, healthMaxBackoffWindow)
		}
		if p.MaxRestartsInWindow == 0 {
			p.MaxRestartsInWindow = healthDefaultMaxRestartsInWin
		}
		if p.MaxRestartsInWindow > healthMaxRestarts {
			return fmt.Errorf("probe %q: maxRestartsInWindow %d out of range [1,%d]", p.ID, p.MaxRestartsInWindow, healthMaxRestarts)
		}
	}
	// Whitelist: every entry must be a valid *.service name; deduplicate
	wl := cfg.Whitelist[:0:0]
	seenUnit := map[string]bool{}
	for _, u := range cfg.Whitelist {
		if !serviceUnitNameRe.MatchString(u) {
			return fmt.Errorf("whitelist entry %q must be a *.service unit", u)
		}
		if seenUnit[u] {
			continue
		}
		seenUnit[u] = true
		wl = append(wl, u)
	}
	cfg.Whitelist = wl
	return nil
}

// serviceHealthEngine is the probe + self-heal engine (attached to the ServiceProvider, D1/D2).
// All state is in-memory (D13: cleared on agent restart; the server's unread-alert dedup covers the gap).
type serviceHealthEngine struct {
	mu     sync.Mutex
	cfg    HealthConfig
	states map[string]*healthProbeState
	events []healthEvent
	// guards probeID -> core judgment state machine (P6: debounce/semantics/fault window
	// live in the shared probe). Lock order is always engine.mu → guard.mu: Guard takes no
	// callbacks; transition edges come from before/after snapshot comparison (see applyResult), no reverse lock path, no ABBA.
	guards map[string]*healthprobe.Guard
	// ledger unit -> restart timestamps within the window (D7: probes on the same unit share the budget)
	ledger map[string][]time.Time
	// blockedEmitted probeID -> heal_blocked already emitted this down period (at most one per period)
	blockedEmitted map[string]bool
	// backoffEmitted unit -> time of the last heal_backoff event (at most one per window)
	backoffEmitted map[string]time.Time
	// epoch increments on SetConfig; loop uses it to drop stale rounds collected before a config change
	epoch int

	// Injection points (test doubles); defaults used when nil
	restart func(unit string) error
	probe   func(ctx context.Context, p HealthProbe) error
	systemd func() bool

	wake    chan struct{}
	started bool
}

// newServiceHealthEngine builds the engine and wires the default executors: restart goes through the execution
// layer DoAction("restart") (D1), probe dispatches by type (D4), systemd platform detection.
func newServiceHealthEngine(sp *ServiceProvider) *serviceHealthEngine {
	e := &serviceHealthEngine{
		states:         map[string]*healthProbeState{},
		guards:         map[string]*healthprobe.Guard{},
		ledger:         map[string][]time.Time{},
		blockedEmitted: map[string]bool{},
		backoffEmitted: map[string]time.Time{},
		wake:           make(chan struct{}, 1),
	}
	e.restart = func(unit string) error {
		_, err := sp.DoAction(unit, "restart")
		return err
	}
	e.probe = e.defaultProbe(sp)
	e.systemd = DetectSystemd
	return e
}

// healthHTTPClient is the shared client for http probes (timeout governed by each probe's ctx, no overall
// timeout to avoid double constraints); the var exists only for test injection
var healthHTTPClient = &http.Client{}

// defaultProbe is the default probe executor (D4, all read-only):
//   - http/tcp: core/healthprobe Checker (exact status match / connectivity means alive,
//     key to zombie detection — cloudflared /ready returns 200 only when the tunnel is up;
//     non-200 when the process is alive but the tunnel is dead)
//   - systemd: is-active outputs active (catches hangs systemd itself can see; backstop)
func (e *serviceHealthEngine) defaultProbe(sp *ServiceProvider) func(context.Context, HealthProbe) error {
	return func(ctx context.Context, p HealthProbe) error {
		switch p.Type {
		case "http":
			return healthprobe.HTTPChecker{
				URL:          p.Target,
				ExpectStatus: p.ExpectStatus,
				Client:       healthHTTPClient,
			}.Check(ctx)
		case "tcp":
			return healthprobe.TCPChecker{Addr: p.Target}.Check(ctx)
		case "systemd":
			out, err := sp.systemctlRun("is-active", p.Target)
			if err != nil {
				return err
			}
			if state := strings.TrimSpace(string(out)); state != "active" {
				return fmt.Errorf("systemd reports %q", state)
			}
			return nil
		}
		return fmt.Errorf("unsupported probe type %q", p.Type)
	}
}

// SetConfig replaces the whole config (D3): states reset (D13, thresholds re-accumulated), event ring kept
// (awaiting server collection), backoff ledger kept (unit restart history is real history, not cleared by config change).
// Judgment state machines cleared too (windows re-accumulate under the new config) — D13 consequence.
// The first call starts the resident loop.
func (e *serviceHealthEngine) SetConfig(cfg HealthConfig) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg = cfg
	e.states = map[string]*healthProbeState{}
	e.guards = map[string]*healthprobe.Guard{}
	e.blockedEmitted = map[string]bool{}
	e.epoch++
	if !e.started {
		e.started = true
		go e.loop()
	}
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// snapshot reads full state + events (D8). drain=false peeks only (dashboard read path,
// events kept for the collection loop); drain=true takes and clears (reserved for the server's
// collection loop — swallowed events would blind audit/alerting, so drain semantics are granted
// to the scanner only). Deep-copy done outside the lock before serialization, avoiding a race with the engine loop (LastHeal pointer copied too).
func (e *serviceHealthEngine) snapshot(drain bool) (map[string]healthProbeState, []healthEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	states := make(map[string]healthProbeState, len(e.states))
	for id, st := range e.states {
		cp := *st
		if st.LastHeal != nil {
			h := *st.LastHeal
			cp.LastHeal = &h
		}
		if st.OpenWindow != nil {
			w := *st.OpenWindow
			cp.OpenWindow = &w
		}
		if len(st.RecentWindows) > 0 {
			cp.RecentWindows = make([]healthprobe.Window, len(st.RecentWindows))
			copy(cp.RecentWindows, st.RecentWindows)
		}
		states[id] = cp
	}
	var events []healthEvent
	if drain {
		events = e.events
		e.events = nil
	} else {
		events = make([]healthEvent, len(e.events))
		copy(events, e.events)
	}
	return states, events
}

// emit appends an event (caller holds the lock); when full drop the oldest (D8)
func (e *serviceHealthEngine) emit(kind, probeID, unit, detail string) {
	e.events = append(e.events, healthEvent{
		Time:    time.Now().Unix(),
		ProbeID: probeID,
		Kind:    kind,
		Unit:    unit,
		Detail:  clipLine(detail, healthDetailClip),
	})
	if len(e.events) > healthEventRingCap {
		e.events = e.events[len(e.events)-healthEventRingCap:]
	}
}

// whitelisted reports whether the heal target is whitelisted (caller holds the lock)
func (e *serviceHealthEngine) whitelisted(unit string) bool {
	for _, u := range e.cfg.Whitelist {
		if u == unit {
			return true
		}
	}
	return false
}

// backoffAllows D7: lets a unit through if its window ledger still has budget after pruning (caller holds the lock).
// The pruning window uses the executing probe's config (probes on one unit share the ledger; the window follows the current action).
func (e *serviceHealthEngine) backoffAllows(p *HealthProbe, now time.Time) bool {
	win := time.Duration(p.BackoffWindowSec) * time.Second
	kept := e.ledger[p.Unit][:0]
	for _, t := range e.ledger[p.Unit] {
		if now.Sub(t) < win {
			kept = append(kept, t)
		}
	}
	e.ledger[p.Unit] = kept
	return len(kept) < p.MaxRestartsInWindow
}

// semanticsOf maps probe semantics (P6 three-semantics placement): a heal probe judges "whether the monitored
// service itself is alive" (Liveness; failure consequence = self-heal restart); a non-heal probe judges "whether a
// dependency is ready" (Readiness; failure consequence = alert only, no action). Both judge identically;
// they differ only in what the fault window records.
func semanticsOf(p *HealthProbe) healthprobe.Semantics {
	if p.Heal {
		return healthprobe.SemLiveness
	}
	return healthprobe.SemReadiness
}

// guardFor fetches (or lazily builds) the per-probe judgment state machine: fail threshold from the probe's
// failThreshold, recovery threshold always 1 (D5: any success recovers). Lazy building doubles as the compat
// path for tests setting cfg directly. Caller holds engine.mu.
func (e *serviceHealthEngine) guardFor(p *HealthProbe) *healthprobe.Guard {
	if g := e.guards[p.ID]; g != nil {
		return g
	}
	g := healthprobe.NewGuardSem(p.ID, semanticsOf(p), p.FailThreshold, 1, nil)
	e.guards[p.ID] = g
	return g
}

// healthAction is the self-heal action to execute (applyResult decides under lock, executed outside it)
type healthAction struct {
	probe HealthProbe
}

// applyResult feeds a probe result into the judgment state machine (D5 edge judgment + D6/D7 heal decisions).
// Debounce/transitions/fault windows all live in the core Guard (P6 hoisted): engine lock order engine.mu →
// guard.mu, Guard takes no callbacks, transition edges come from before/after Record snapshot comparison.
//   - Success: recovered is emitted only when the Guard judges Faulty→Healthy (sub-threshold
//     flapping that never judged down emits no recovery noise); blocked-period flag reset
//   - Failure: down is emitted only when the Guard judges Unknown→Faulty; as long as judgment
//     period is Faulty, heal probes pass both the whitelist and backoff gates (every failure during
//     the fault period attempts another rescue, until the ledger is exhausted — D7's budget semantics, not only at the transition)
func (e *serviceHealthEngine) applyResult(p HealthProbe, probeErr error) *healthAction {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.states[p.ID]
	if st == nil {
		st = &healthProbeState{Status: "unknown"}
		e.states[p.ID] = st
	}
	now := time.Now()
	st.LastCheck = now.Unix()

	g := e.guardFor(&p)
	before := g.Snapshot()
	g.Record(probeErr, now)
	after := g.Snapshot()

	st.Semantics = string(after.Semantics)
	st.ConsecutiveFails = after.Fails
	st.OpenWindow = after.Open
	st.RecentWindows = after.Recent

	if probeErr == nil {
		st.Status = "ok"
		st.LastError = ""
		delete(e.blockedEmitted, p.ID)
		if before.State == healthprobe.StateFaulty && after.State == healthprobe.StateHealthy {
			e.emit(healthEventRecovered, p.ID, p.Unit,
				fmt.Sprintf("recovered after %d consecutive fails", before.Fails))
		}
		return nil
	}

	st.Status = "fail"
	st.LastError = clipLine(probeErr.Error(), healthDetailClip)
	if before.State != healthprobe.StateFaulty && after.State == healthprobe.StateFaulty {
		e.emit(healthEventDown, p.ID, p.Unit,
			fmt.Sprintf("%d consecutive fails: %s", after.Fails, st.LastError))
	}
	if after.State != healthprobe.StateFaulty || !p.Heal {
		return nil
	}

	// Gate one: whitelist (D6, agent-side second gate; the server already blocked the first at save time)
	if !e.whitelisted(p.Unit) {
		if !e.blockedEmitted[p.ID] {
			e.emit(healthEventBlocked, p.ID, p.Unit,
				"unit not in self-heal whitelist; alert only")
			e.blockedEmitted[p.ID] = true
			st.LastHeal = &healthHealRec{Time: st.LastCheck, Unit: p.Unit,
				Result: "blocked_whitelist", Detail: st.LastError}
		}
		return nil
	}
	// Gate two: backoff ledger (D7; at most one event per window once the window is exhausted)
	if !e.backoffAllows(&p, now) {
		win := time.Duration(p.BackoffWindowSec) * time.Second
		if last, ok := e.backoffEmitted[p.Unit]; !ok || now.Sub(last) >= win {
			e.emit(healthEventBackoff, p.ID, p.Unit,
				fmt.Sprintf("restart budget exhausted (%d in %ds window); alert only",
					p.MaxRestartsInWindow, p.BackoffWindowSec))
			e.backoffEmitted[p.Unit] = now
			st.LastHeal = &healthHealRec{Time: st.LastCheck, Unit: p.Unit,
				Result: "backoff_skipped", Detail: st.LastError}
		}
		return nil
	}
	return &healthAction{probe: p}
}

// applyHealOutcome records the heal execution outcome (D7 ledger + D9 event): success and failure both consume
// window budget — preventing repeated hard hammering of a bad unit. Ledger and events are recorded unconditionally
// (audit must not be lost in the race window where the probe was removed by reconfiguration); LastHeal is updated only when the state exists.
func (e *serviceHealthEngine) applyHealOutcome(p HealthProbe, dur time.Duration, restartErr error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	e.ledger[p.Unit] = append(e.ledger[p.Unit], now)
	st := e.states[p.ID]
	rec := &healthHealRec{Time: now.Unix(), Unit: p.Unit, DurationMs: dur.Milliseconds()}
	if restartErr == nil {
		rec.Result = "restarted"
		rec.Detail = "systemctl restart ok"
		if st != nil {
			rec.Detail = fmt.Sprintf("systemctl restart ok (fails=%d)", st.ConsecutiveFails)
		}
		e.emit(healthEventHealed, p.ID, p.Unit, rec.Detail)
	} else {
		rec.Result = "restart_failed"
		rec.Detail = clipLine(restartErr.Error(), healthDetailClip)
		e.emit(healthEventHealFailed, p.ID, p.Unit, rec.Detail)
	}
	if st != nil {
		st.LastHeal = rec
	}
}

// probeDue is the probe's next due time (caller holds the lock); no state = due immediately
func (e *serviceHealthEngine) probeDue(p *HealthProbe) time.Time {
	st := e.states[p.ID]
	if st == nil || st.LastCheck == 0 {
		return time.Time{}
	}
	return time.Unix(st.LastCheck, 0).Add(time.Duration(p.IntervalSec) * time.Second)
}

// loop is the resident scheduling loop: sleep until the nearest due probe → collect due items →
// execute outside the lock (probes and restart can both be slow; never wait holding the lock) → feed results
// back into the state machine. wake/epoch guarantee config changes take effect immediately and stale rounds are discarded (D3). probeDue zero value = never ran = due immediately.
func (e *serviceHealthEngine) loop() {
	for {
		e.mu.Lock()
		epoch := e.epoch
		readyNow := false
		var next time.Time
		for i := range e.cfg.Probes {
			d := e.probeDue(&e.cfg.Probes[i])
			if d.IsZero() {
				readyNow = true
				break
			}
			if next.IsZero() || d.Before(next) {
				next = d
			}
		}
		e.mu.Unlock()

		if !readyNow {
			if next.IsZero() {
				<-e.wake
				continue
			}
			d := time.Until(next)
			if d < 0 {
				d = 0
			}
			timer := time.NewTimer(d)
			select {
			case <-timer.C:
			case <-e.wake:
				timer.Stop()
				continue
			}
			timer.Stop()
		}

		now := time.Now()
		e.mu.Lock()
		if e.epoch != epoch {
			e.mu.Unlock()
			continue
		}
		var due []HealthProbe
		for i := range e.cfg.Probes {
			p := e.cfg.Probes[i]
			if dueAt := e.probeDue(&p); dueAt.IsZero() || !dueAt.After(now) {
				// The run point is recorded at initiation (slow probes don't disturb later pacing, D4 timeout bounds it)
				st := e.states[p.ID]
				if st == nil {
					st = &healthProbeState{Status: "unknown"}
					e.states[p.ID] = st
				}
				st.LastCheck = now.Unix()
				due = append(due, p)
			}
		}
		e.mu.Unlock()

		for _, p := range due {
			e.runOne(p)
		}
	}
}

// runOne executes a single probe and handles result/self-heal (slow ops outside the lock + state machine inside it)
func (e *serviceHealthEngine) runOne(p HealthProbe) {
	probeErr := e.exec(p)
	if act := e.applyResult(p, probeErr); act != nil {
		start := time.Now()
		rerr := e.restart(p.Unit)
		e.applyHealOutcome(p, time.Since(start), rerr)
	}
}

// exec runs with a per-probe timeout (D4: timeoutSec belongs to each probe)
func (e *serviceHealthEngine) exec(p HealthProbe) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(p.TimeoutSec)*time.Second)
	defer cancel()
	return e.probe(ctx, p)
}

// ============ provider actions (service.health.*) ============

// decodeHealthParams re-parses the params payload (params is already a JSON-deserialized product;
// re-marshaling to a strong type is the most reliable path under the package's existing convention)
func decodeHealthParams(params map[string]interface{}) (HealthConfig, error) {
	var cfg HealthConfig
	raw, err := json.Marshal(params)
	if err != nil {
		return cfg, fmt.Errorf("invalid health config payload: %w", err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("invalid health config payload: %w", err)
	}
	return cfg, nil
}

// HealthConfigAction handles service.health.config: full replacement (D3/D12). On non-systemd
// platforms any heal probe is rejected (D11) — server-side validation runs first, this is the backstop.
func (p *ServiceProvider) HealthConfigAction(params map[string]interface{}) (interface{}, error) {
	cfg, err := decodeHealthParams(params)
	if err != nil {
		return nil, err
	}
	if err := validateHealthConfig(&cfg); err != nil {
		return nil, err
	}
	for i := range cfg.Probes {
		if cfg.Probes[i].Heal && !p.health.systemd() {
			return nil, fmt.Errorf("probe %q: heal requires systemd (not available on this platform)", cfg.Probes[i].ID)
		}
	}
	p.health.SetConfig(cfg)
	return map[string]interface{}{"applied": len(cfg.Probes)}, nil
}

// HealthStatusAction handles service.health.status: runtime state snapshot + event read (D8).
// Events are taken only when params.drain=true (reserved for the collection loop); the default peeks
// without consuming — dashboard and collection loop can read concurrently without swallowing each other's events.
func (p *ServiceProvider) HealthStatusAction(params map[string]interface{}) (interface{}, error) {
	drain := false
	if v, ok := params["drain"].(bool); ok {
		drain = v
	}
	states, events := p.health.snapshot(drain)
	if events == nil {
		events = []healthEvent{}
	}
	return map[string]interface{}{"states": states, "events": events}, nil
}

// HealthNowAction handles service.health.now: run a given probe once immediately (diagnostics button,
// same as a scheduled trigger — counted in consecutive fails and edge judgment, D5)
func (p *ServiceProvider) HealthNowAction(id string) (interface{}, error) {
	if id == "" {
		return nil, fmt.Errorf("probe id is required")
	}
	e := p.health
	e.mu.Lock()
	var found *HealthProbe
	for i := range e.cfg.Probes {
		if e.cfg.Probes[i].ID == id {
			found = &e.cfg.Probes[i]
			break
		}
	}
	var probe HealthProbe
	if found != nil {
		probe = *found
	}
	e.mu.Unlock()
	if found == nil {
		return nil, fmt.Errorf("unknown probe id %q", id)
	}

	probeErr := e.exec(probe)
	if act := e.applyResult(probe, probeErr); act != nil {
		start := time.Now()
		rerr := e.restart(probe.Unit)
		e.applyHealOutcome(probe, time.Since(start), rerr)
	}
	states, _ := e.snapshot(false)
	out := map[string]interface{}{"probe": id}
	if st, ok := states[id]; ok {
		out["status"] = st.Status
		out["consecutiveFails"] = st.ConsecutiveFails
		if st.LastError != "" {
			out["lastError"] = st.LastError
		}
	}
	return out, nil
}

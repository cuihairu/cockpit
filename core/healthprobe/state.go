package healthprobe

import (
	"sync"
	"time"
)

// State is the probe state: Unknown is the startup cold zone (first round not yet qualified), Healthy, Faulty.
type State string

const (
	StateUnknown State = "unknown"
	StateHealthy State = "healthy"
	StateFaulty  State = "faulty"
)

// Transition is a state migration event (only qualitative changes between Faulty↔Healthy↔Unknown, i.e. window
// open/close points); both the upstream outlet and the alerting outlet (Alerter) hook into it.
type Transition struct {
	Target    string
	From, To  State
	At        time.Time
	LastError string
}

// Snapshot is one target's current observation surface: semantics, state, state start time, latest probe result
// and fault windows (in progress + recently closed); LastOK is the "most recent live moment" (the primary reading under heartbeat semantics
// but also useful under other semantics).
type Snapshot struct {
	Target      string    `json:"target"`
	Semantics   Semantics `json:"semantics,omitempty"`
	State       State     `json:"state"`
	Since       time.Time `json:"since"`
	LastChecked time.Time `json:"lastChecked"`
	LastOK      time.Time `json:"lastOk,omitempty"`
	LastError   string    `json:"lastError,omitempty"`
	// Fails is the consecutive failure count since the last success: it keeps accumulating across state migrations (migrations only qualify
	// and do not reset), giving upstream an "how many consecutive failures" reading during a persistent fault, and clears on success. Heartbeat
	// semantics does not count (always 0).
	Fails  int      `json:"fails,omitempty"`
	Open   *Window  `json:"open,omitempty"`
	Recent []Window `json:"recent,omitempty"`
}

// Guard is the per-target debounce state machine: consecutive failures ≥ faultThreshold qualify as fault, consecutive successes ≥
// recoverThreshold qualify as recovery (a result differing from the tendency clears and restarts the count). Window open/close and event
// callbacks only occur at qualitative state migrations. Record (single writer) and Snapshot (concurrent reads from the report surface)
// are mutually excluded via mu; onEvent is invoked inside the lock—outlet implementations must avoid synchronously re-locking
// Guard. Zero business, zero platform dependence, independently reusable.
type Guard struct {
	mu sync.Mutex

	name             string
	semantics        Semantics
	faultThreshold   int
	recoverThreshold int

	state      State
	fails, oks int
	since      time.Time
	lastErr    string
	lastCheck  time.Time
	lastOK     time.Time
	open       *Window
	closed     []Window
	onEvent    func(Transition)
}

// NewGuard builds the state machine (Liveness semantics: judgement + window trace); thresholds of 0/negative are treated as 1
// (qualified on the first round). onEvent may be nil.
func NewGuard(name string, faultThreshold, recoverThreshold int, onEvent func(Transition)) *Guard {
	return NewGuardSem(name, SemLiveness, faultThreshold, recoverThreshold, onEvent)
}

// NewGuardSem builds the state machine with an explicit semantics. Liveness/Readiness judgement is identical (consequences belong to callers;
// the only difference travels with the window trace); Heartbeat only records points (thresholds do not participate in judgement, only clamped for retention).
func NewGuardSem(name string, sem Semantics, faultThreshold, recoverThreshold int, onEvent func(Transition)) *Guard {
	if faultThreshold < 1 {
		faultThreshold = 1
	}
	if recoverThreshold < 1 {
		recoverThreshold = 1
	}
	return &Guard{
		name:             name,
		semantics:        sem,
		faultThreshold:   faultThreshold,
		recoverThreshold: recoverThreshold,
		state:            StateUnknown,
		onEvent:          onEvent,
	}
}

// Record records one probe result: err==nil means success. now is injected by the caller (deterministic in tests,
// production passes time.Now()). Heartbeat semantics only records points: success refreshes LastOK, failure only keeps
// the latest reason, and neither enters the state machine (no migration, no window).
func (g *Guard) Record(err error, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lastCheck = now
	if err == nil {
		g.lastOK = now
		if g.semantics.judging() {
			g.recordSuccess(now)
		}
		return
	}
	if !g.semantics.judging() {
		g.lastErr = err.Error()
		return
	}
	g.recordFailure(err.Error(), now)
}

func (g *Guard) recordSuccess(now time.Time) {
	g.fails = 0
	g.oks++
	if g.state == StateFaulty && g.oks >= g.recoverThreshold {
		g.open.EndedAt = now
		g.pushClosed(*g.open)
		g.open = nil
		g.transition(StateHealthy, now, "")
		return
	}
	if g.state == StateUnknown && g.oks >= g.recoverThreshold {
		g.transition(StateHealthy, now, "")
	}
}

func (g *Guard) recordFailure(msg string, now time.Time) {
	g.oks = 0
	g.fails++
	g.lastErr = msg
	if g.fails < g.faultThreshold {
		return
	}
	if g.state == StateFaulty {
		g.open.LastError = msg
		return
	}
	g.open = &Window{Target: g.name, Semantics: g.semantics, StartedAt: now, LastError: msg}
	g.transition(StateFaulty, now, msg)
}

// transition is a qualitative migration: switch state, refresh since, emit event. Counts are not cleared at the migration—
// recordSuccess/recordFailure entries mutually exclusively clear the opposite-side count; clearing here would break Fails'
// "consecutive accumulation across migrations" reading semantics.
func (g *Guard) transition(to State, now time.Time, lastErr string) {
	from := g.state
	g.state = to
	g.since = now
	if g.onEvent != nil {
		g.onEvent(Transition{Target: g.name, From: from, To: to, At: now, LastError: lastErr})
	}
}

// Snapshot returns the current observation surface (defensive copy; caller mutations do not affect internal state).
func (g *Guard) Snapshot() Snapshot {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := Snapshot{
		Target:      g.name,
		Semantics:   g.semantics,
		State:       g.state,
		Since:       g.since,
		LastChecked: g.lastCheck,
		LastOK:      g.lastOK,
		LastError:   g.lastErr,
		Fails:       g.fails,
	}
	if g.open != nil {
		w := *g.open
		s.Open = &w
	}
	if len(g.closed) > 0 {
		s.Recent = make([]Window, len(g.closed))
		copy(s.Recent, g.closed)
	}
	return s
}

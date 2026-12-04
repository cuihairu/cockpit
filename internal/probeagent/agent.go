package probeagent

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/core/healthprobe"
)

// transitionRing the transition-event ring capacity (the buffer cap before the report surface consumes it).
const transitionRing = 64

// Agent the probe scheduler: an independent ticker per target + timeout probing + Guard debounce recording;
// state-qualifying transitions enter the event ring and are forwarded to the Alerter (herald reserved, service-detect-agent.md §4.4).
type Agent struct {
	targets  []TargetConfig
	checkers []healthprobe.Checker
	guards   []*healthprobe.Guard

	mu          sync.Mutex
	transitions []healthprobe.Transition
	alerter     Alerter
}

// New builds the scheduler from config with defaults already filled in (the config must first pass through LoadConfig resolve).
func New(cfg *Config) (*Agent, error) {
	if cfg == nil || len(cfg.Targets) == 0 {
		return nil, errors.New("no probe targets")
	}
	a := &Agent{alerter: NopAlerter{}}
	for i := range cfg.Targets {
		t := cfg.Targets[i]
		chk, err := checkerFor(t)
		if err != nil {
			return nil, err
		}
		a.targets = append(a.targets, t)
		a.checkers = append(a.checkers, chk)
		a.guards = append(a.guards, healthprobe.NewGuard(t.Name, t.Threshold, t.Recovery, a.onTransition))
	}
	return a, nil
}

// SetAlerter swaps the alert sink (default NopAlerter; the herald wiring point).
func (a *Agent) SetAlerter(al Alerter) {
	if al == nil {
		al = NopAlerter{}
	}
	a.mu.Lock()
	a.alerter = al
	a.mu.Unlock()
}

// checkerFor target → core/healthprobe Checker; the timeout is injected via Client/Dialer
// (the Checker itself holds no timeout knob).
func checkerFor(t TargetConfig) (healthprobe.Checker, error) {
	timeout := t.Timeout.D()
	switch t.Type {
	case "http":
		return &healthprobe.HTTPChecker{
			URL:          t.URL,
			ExpectStatus: t.ExpectStatus,
			Client:       &http.Client{Timeout: timeout},
		}, nil
	case "tcp":
		return &healthprobe.TCPChecker{Addr: t.Addr, Dialer: &net.Dialer{Timeout: timeout}}, nil
	default:
		return nil, errors.New("unsupported type: " + t.Type)
	}
}

// onTransition the transition callback: enters the ring (capacity trim) + forwards to the sink (called outside the lock, so a sink
// that reads back Agent state does not deadlock).
func (a *Agent) onTransition(tr healthprobe.Transition) {
	a.mu.Lock()
	a.transitions = append(a.transitions, tr)
	if len(a.transitions) > transitionRing {
		a.transitions = a.transitions[len(a.transitions)-transitionRing:]
	}
	al := a.alerter
	a.mu.Unlock()
	al.Alert(tr)
}

// Run blocks running all target loops until ctx is canceled; each target's first probe runs immediately,
// then polling follows each one's own interval.
func (a *Agent) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := range a.targets {
		wg.Add(1)
		go a.loop(ctx, &wg, i)
	}
	wg.Wait()
}

func (a *Agent) loop(ctx context.Context, wg *sync.WaitGroup, i int) {
	defer wg.Done()
	a.probe(ctx, i)
	ticker := time.NewTicker(a.targets[i].Interval.D())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.probe(ctx, i)
		}
	}
}

func (a *Agent) probe(ctx context.Context, i int) {
	pctx, cancel := context.WithTimeout(ctx, a.targets[i].Timeout.D())
	defer cancel()
	err := a.checkers[i].Check(pctx)
	if ctx.Err() != nil {
		// An in-flight probe canceled by shutdown is not counted as a service fault——it is an observation
		// artifact of the agent shutting itself down, not a change in target state (TestRunGracefulShutdown semantic anchor).
		return
	}
	a.guards[i].Record(err, time.Now())
}

// ProbeAll probes all targets once synchronously (for -once mode and tests).
func (a *Agent) ProbeAll(ctx context.Context) {
	for i := range a.targets {
		a.probe(ctx, i)
	}
}

// Snapshots the current observation surface of all targets (consumed by upstream/status file).
func (a *Agent) Snapshots() []healthprobe.Snapshot {
	out := make([]healthprobe.Snapshot, 0, len(a.guards))
	for _, g := range a.guards {
		out = append(out, g.Snapshot())
	}
	return out
}

// DrainTransitions takes away the accumulated transition events (cleared after the report surface sends them up).
func (a *Agent) DrainTransitions() []healthprobe.Transition {
	a.mu.Lock()
	defer a.mu.Unlock()
	trs := a.transitions
	a.transitions = nil
	return trs
}

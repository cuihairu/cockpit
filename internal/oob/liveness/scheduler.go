package liveness

import (
	"context"
	"sync"
	"time"
)

// DefaultInterval is the default liveness scheduling period: same order of magnitude as the agent
// heartbeat (30s), used for cross-verification - when a target agent's heartbeat is missing, the network-layer presence verdict can still be produced.
const DefaultInterval = 60 * time.Second

// DefaultWorkers is the per-cycle concurrent probe cap: scanning a /24 serially would be held
// up by per-source timeouts, while concurrently one cycle costs about as long as the slowest batch.
const DefaultWorkers = 16

// Target is a liveness target: IP + the target's own TCP probe port list (empty makes the TCP source report unknown).
type Target struct {
	IP    string
	Ports []int
}

// Scheduler is the liveness scheduler: it runs three-source probes over the target list on a period,
// handing all of the cycle's reports to the OnCycle callback (the agent side assembles one push message).
//
// Scheduling discipline: cycles are serial and non-overlapping - no new cycle starts before the previous
// one ends, and a slow cycle only defers later ticks; the per-source timeout bounds one target's cost. Run returns immediately when the target list is empty.
type Scheduler struct {
	Targets  []Target
	Interval time.Duration    // period; <=0 uses DefaultInterval
	Timeout  time.Duration    // per-source timeout; <=0 uses DefaultTimeout
	Workers  int              // per-cycle concurrency cap; <=0 uses DefaultWorkers
	Prober   ProbeFunc        // probe injection point; nil uses Probe
	Ticks    <-chan time.Time // tick source injection point (test-controlled); nil builds a real ticker from Interval
	OnCycle  func([]Report)   // cycle callback; nil drops reports
}

// ProbeFunc is the single-target probe signature (same as Probe).
type ProbeFunc func(context.Context, string, Options) Report

// Run is the period loop: one round per tick, returning when ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	ticks, stop := s.tickSource()
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			s.runCycle(ctx)
		}
	}
}

// tickSource returns the tick channel and a stop function (test-injected channels pass straight through; production builds a real ticker).
func (s *Scheduler) tickSource() (<-chan time.Time, func()) {
	if s.Ticks != nil {
		return s.Ticks, func() {}
	}
	t := time.NewTicker(s.interval())
	return t.C, t.Stop
}

func (s *Scheduler) interval() time.Duration {
	if s.Interval <= 0 {
		return DefaultInterval
	}
	return s.Interval
}

func (s *Scheduler) workers() int {
	if s.Workers <= 0 {
		return DefaultWorkers
	}
	return s.Workers
}

func (s *Scheduler) prober() ProbeFunc {
	if s.Prober == nil {
		return Probe
	}
	return s.Prober
}

func (s *Scheduler) timeout() time.Duration {
	if s.Timeout <= 0 {
		return DefaultTimeout
	}
	return s.Timeout
}

// runCycle is one cycle: it probes all targets concurrently (cap Workers) and
// calls back with results in target order. An empty target list does not call back.
func (s *Scheduler) runCycle(ctx context.Context) []Report {
	if len(s.Targets) == 0 {
		return nil
	}
	reports := make([]Report, len(s.Targets))
	prober := s.prober()
	sem := make(chan struct{}, s.workers())
	var wg sync.WaitGroup
	for i, tg := range s.Targets {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			reports[i] = prober(ctx, tg.IP, Options{Timeout: s.timeout(), Ports: tg.Ports})
		}(i)
	}
	wg.Wait()
	if s.OnCycle != nil {
		s.OnCycle(reports)
	}
	return reports
}

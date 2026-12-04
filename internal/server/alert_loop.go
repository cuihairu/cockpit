package server

import (
	"log"
	"os"
	"strconv"
	"time"

	"github.com/cuihairu/cockpit/internal/alert"
	"github.com/cuihairu/cockpit/internal/config"
)

// cleanupLoop periodically cleans up offline Agents and expired terminal recordings
// cleanupLoop interval. Package-level variables exist only for test injection; the defaults are the production values.
var cleanupLoopInterval = 30 * time.Second

// applyAgentExpireEnv lets the AGENT_EXPIRE_MINUTES environment variable override the yaml
// agent.expire_minutes (deployment surfaces habitually tune runtime parameters via env, see /etc/default/cockpit-server).
func applyAgentExpireEnv(cfg *config.Config) {
	raw := os.Getenv("AGENT_EXPIRE_MINUTES")
	if raw == "" || cfg == nil || cfg.Agent == nil {
		return
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		log.Printf("Invalid AGENT_EXPIRE_MINUTES %q, keep %d: %v", raw, cfg.Agent.ExpireMinutes, err)
		return
	}
	cfg.Agent.ExpireMinutes = v
}

// agentExpireThreshold is the Agent expiry threshold; 0 = automatic expiry disabled (config set to a negative value).
// nil-safe: when tests construct &Server{} directly without cfg it also returns the default 5 minutes.
func (s *Server) agentExpireThreshold() time.Duration {
	const def = 5
	minutes := def
	if s.cfg != nil && s.cfg.Agent != nil {
		minutes = s.cfg.Agent.ExpireMinutes
	}
	if minutes < 0 {
		return 0
	}
	return time.Duration(minutes) * time.Minute
}

// expireStaleAgents performs automatic stale Agent determination (D-2026-10-08-3, the user's "clean up stale
// agents" loop): batch-mark as offline the falsely-online rows in the DB whose last_seen exceeds the threshold but still marked
// online, and also release their in-memory registry resources (close connections). Expiry hiding on the list side is done by web
// using the agentExpireMinutes delivered under /api/status -- the DB row is not deleted; keys/tags/
// profiles are kept, and physical removal goes through the existing manual "clean up offline agents" button.
func (s *Server) expireStaleAgents() {
	threshold := s.agentExpireThreshold()
	if threshold <= 0 {
		return
	}
	stale, err := s.db.MarkStaleAgentsOffline(time.Now().Add(-threshold))
	if err != nil {
		log.Printf("Agent expiry sweep failed: %v", err)
		return
	}
	for _, id := range stale {
		// Resource release: Unregister already Closes internally (closes the Send channel + WS connection)
		s.registry.Unregister(id)
	}
	if len(stale) > 0 {
		log.Printf("Expired %d agent(s) with no heartbeat for %s: %v",
			len(stale), threshold, stale)
	}
}

func (s *Server) cleanupLoop() {
	ticker := time.NewTicker(cleanupLoopInterval)
	defer ticker.Stop()

	var lastRecordingCleanup time.Time

	for {
		select {
		case <-ticker.C:
			removed := s.registry.CleanupOffline()
			if len(removed) > 0 {
				log.Printf("Cleaned up offline agents: %v", removed)
			}
			// Expiry determination: heartbeat/report exceeds threshold → falsely-online marked offline + resource release (with logging)
			s.expireStaleAgents()
			// Expired terminal recording cleanup (hourly throttle, see recording-design.md D6)
			if time.Since(lastRecordingCleanup) > recordingCleanupInterval {
				lastRecordingCleanup = time.Now()
				s.cleanupExpiredRecordings()
			}
		case <-s.ctx.Done():
			return
		}
	}
}

// alertCheckLoop periodically checks and generates alerts
// Various intervals/delays. Package-level variables exist only for test injection; the defaults are the production values.
var (
	alertCheckStartDelay = 5 * time.Second // wait for the service to fully start
	alertCheckInterval   = time.Hour       // check once per hour
	alertCleanupInterval = 24 * time.Hour  // clean up old alerts daily
)

func (s *Server) alertCheckLoop() {
	// Run once immediately at startup (read the delay into a local first: this goroutine no longer reads package-level variables,
	// making test injection/restore concurrency-safe with it; do not run again when ctx is canceled)
	delay := alertCheckStartDelay
	// Count the one-shot delayed task into bgWG: it outlives alertCheckLoop itself (the outer loop
	// exits on ctx.Done, while this goroutine has just started runAlertChecks); without tracking
	// it would write to the DB after it is closed
	s.goBg(func() {
		select {
		case <-time.After(delay):
			s.runAlertChecks()
		case <-s.ctx.Done():
		}
	})

	ticker := time.NewTicker(alertCheckInterval)
	defer ticker.Stop()

	cleanupTicker := time.NewTicker(alertCleanupInterval)
	defer cleanupTicker.Stop()

	for {
		select {
		case <-ticker.C:
			s.runAlertChecks()
		case <-cleanupTicker.C:
			s.cleanupOldAlerts()
		case <-s.ctx.Done():
			return
		}
	}
}

// runAlertChecks runs alert checks
func (s *Server) runAlertChecks() {
	generator := alert.NewGenerator(s.db, s.notifier, s.cfg.Notification)
	generator.CheckAllChecks()
	log.Println("Alert checks completed")
}

// cleanupOldAlerts cleans up old alerts
func (s *Server) cleanupOldAlerts() {
	generator := alert.NewGenerator(s.db, s.notifier, s.cfg.Notification)
	generator.CleanupOldAlerts(30 * 24 * time.Hour) // keep for 30 days
	log.Println("Old alerts cleaned up")
}

// metricsCleanupLoop cleans up old system metrics
var (
	metricsCleanupInterval = 24 * time.Hour // clean up daily at 3 AM
	// metricsCleanupFirstWait computes the wait until the next 3 AM.
	// The package-level variable exists only for test injection; the default is the production value.
	metricsCleanupFirstWait = func() time.Duration {
		return nextMetricsCleanupWait(time.Now())
	}
)

// nextMetricsCleanupWait is the pure-function first-wait duration: pass now to compute the wait until the next 3 AM
// (if today's 3 AM has passed, defer to tomorrow). Extracted as a pure function with an injectable time source so the "defer"
// branch can be deterministically tested at any hour (the original closure-body branch only executed when run after 03:00).
func nextMetricsCleanupWait(now time.Time) time.Duration {
	nextCleanup := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, now.Location())
	if nextCleanup.Before(now) {
		nextCleanup = nextCleanup.Add(24 * time.Hour)
	}
	return nextCleanup.Sub(now)
}

func (s *Server) metricsCleanupLoop() {
	ticker := time.NewTicker(metricsCleanupInterval)
	defer ticker.Stop()

	// At startup, first wait until the next cleanup time (up to nearly 24h; must be interruptible by ctx:
	// this goroutine is awaited by Shutdown in bgWG, and a bare Sleep would hang shutdown until
	// 3 AM the next day)
	select {
	case <-time.After(metricsCleanupFirstWait()):
	case <-s.ctx.Done():
		return
	}

	for {
		// clean up data older than 30 days
		count, err := s.db.CleanupOldMetrics(30 * 24 * time.Hour)
		if err != nil {
			log.Printf("Failed to cleanup old metrics: %v", err)
		} else {
			log.Printf("Cleaned up %d old metric records", count)
		}

		select {
		case <-ticker.C:
			// continue to the next cleanup
		case <-s.ctx.Done():
			return
		}
	}
}

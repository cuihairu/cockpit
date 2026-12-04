package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Job reliability (P0 Agent third slice, see docs/design/task-recovery-design.md):
// task identity/target dedup (§6.1), manual retry audit (§6.2), execution window gating (§6.3),
// and wiring for the restart-orphan sweep (§6 table). Automatic retry is explicitly not done (decision item 31: no automatic replay
// of all failed/pending, and no promise that arbitrary scripts execute exactly once).

// jobDedupKey computes the dedup key (§6.1): SHA-256 of type + target + normalized params.
// json.Marshal(map) has stable key order (Go sorts by key), so the same params object serializes
// deterministically; params nil and empty map share the same key (semantically equivalent).
func jobDedupKey(jobType, target string, params map[string]interface{}) string {
	if params == nil {
		params = map[string]interface{}{} // nil and empty map share the same key (semantically equivalent)
	}
	raw, _ := json.Marshal(params)
	sum := sha256.Sum256([]byte(jobType + "\x00" + target + "\x00" + string(raw)))
	return hex.EncodeToString(sum[:])
}

// jobWindowBlockReason execution window gating (§6.3): nil window (unconfigured) or inside the window
// returns "" (allow); outside the window/invalid config returns a human-readable reason. Invalid config fails open and
// alerts (a broken config must not lock down all jobs; the window is a voluntary constraint).
func jobWindowBlockReason(now time.Time, w *config.JobWindowConfig) string {
	if w == nil {
		return ""
	}
	open, reason := withinJobWindow(now, w)
	if open {
		return ""
	}
	return reason
}

// withinJobWindow pure predicate (unit-testable): Start/End are "HH:MM" local wall-clock,
// empty Days = every day; Start>End is treated as crossing midnight (22:00-02:00).
// A parse failure is treated as inside the window (fail-open + caller alerts).
func withinJobWindow(now time.Time, w *config.JobWindowConfig) (bool, string) {
	if w == nil {
		return true, ""
	}
	startMin, ok1 := parseHHMM(w.Start)
	endMin, ok2 := parseHHMM(w.End)
	if !ok1 || !ok2 {
		return true, ""
	}
	cur := now.Hour()*60 + now.Minute()

	inTime := false
	if startMin <= endMin {
		inTime = cur >= startMin && cur < endMin
	} else {
		inTime = cur >= startMin || cur < endMin
	}
	if !inTime {
		return false, fmt.Sprintf("outside execution window %s-%s", w.Start, w.End)
	}
	if len(w.Days) == 0 {
		return true, ""
	}
	if !dayMatches(now, w.Days) {
		return false, fmt.Sprintf("outside execution window %s-%s (day %s not allowed)",
			w.Start, w.End, now.Weekday().String())
	}
	return true, ""
}

// parseHHMM "HH:MM" → minute of day (0..1439); returns ok=false on a bad format.
func parseHHMM(s string) (int, bool) {
	parts := strings.SplitN(strings.TrimSpace(s), ":", 2)
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// dayMatches whether now's weekday is in Days (accepts "mon".."sun" or 1..7, 1=Monday).
// Compare uniformly on 3 lowercase letters (now.Weekday().String() is the full name "Wednesday", take the first 3).
// Go's time.Weekday: Sunday=0..Saturday=6; input n (1..7) → n%7 (1→Mon=1,
// 7→Sun=0). All entries invalid → no restriction (fail-open).
func dayMatches(now time.Time, days []string) bool {
	want := map[string]bool{}
	for _, d := range days {
		norm := strings.ToLower(strings.TrimSpace(d))
		if n, err := strconv.Atoi(norm); err == nil {
			if n >= 1 && n <= 7 {
				want[strings.ToLower(time.Weekday(n % 7).String())[:3]] = true
				continue
			}
		}
		switch norm {
		case "mon", "tue", "wed", "thu", "fri", "sat", "sun":
			want[norm] = true
		}
	}
	if len(want) == 0 {
		return true
	}
	return want[strings.ToLower(now.Weekday().String())[:3]]
}

// submitJobGuard submit-time reliability guard (§6.1 dedup + §6.3 window): a non-nil return means
// the submit must be rejected (includes HTTP status and message; conflicts attach the existing job id).
func (s *Server) submitJobGuard(p *jobCreatePayload) *submitFail {
	if reason := jobWindowBlockReason(time.Now(), s.jobWindow()); reason != "" {
		return &submitFail{http.StatusConflict, reason}
	}
	key := jobDedupKey(p.Type, p.Target, p.Parameters)
	dup, err := s.db.GetActiveJobByDedupKey(key)
	if err != nil {
		return &submitFail{http.StatusInternalServerError, "failed to check duplicate job"}
	}
	if dup != nil {
		return &submitFail{http.StatusConflict,
			fmt.Sprintf("duplicate job in flight: %s", dup.ID)}
	}
	return nil
}

// jobWindow reads the configured window (nil-safe).
func (s *Server) jobWindow() *config.JobWindowConfig {
	if s.cfg == nil || s.cfg.Jobs == nil {
		return nil
	}
	return s.cfg.Jobs.Window
}

// handleJobRetry manual retry (§6.2): POST /api/jobs/{id}/retry.
// Only failed/cancelled are retryable; a retry = a new job (new id, retried_from provenance),
// the original job is not modified in place; audits operator/original id/new id. Arbitrary-script retries are also manual-explicit only,
// never automatic (decision item 31).
func (s *Server) handleJobRetry(w http.ResponseWriter, r *http.Request, id string) {
	orig, err := s.db.GetJob(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "job not found")
		return
	}
	if orig.Status != storage.JobStatusFailed && orig.Status != storage.JobStatusCancelled {
		s.handleError(w, r, http.StatusConflict,
			fmt.Sprintf("job is not retryable (status %s)", orig.Status))
		return
	}

	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}

	if reason := jobWindowBlockReason(time.Now(), s.jobWindow()); reason != "" {
		s.handleError(w, r, http.StatusConflict, reason)
		return
	}

	var params map[string]interface{}
	if orig.Parameters != "" {
		_ = json.Unmarshal([]byte(orig.Parameters), &params)
	}
	if params == nil {
		params = map[string]interface{}{}
	}

	// The retry uses a recomputed dedup key: an old Job may lack dedup_key (rows created before the feature),
	// and reusing the empty string would cross-dedupe with "keyless" rows; recomputing keeps the key always valid
	retry := &storage.Job{
		ID:          protocol.GenerateID(),
		Type:        orig.Type,
		Target:      orig.Target,
		Actor:       username,
		Parameters:  orig.Parameters,
		Status:      storage.JobStatusPending,
		CreatedAt:   time.Now(),
		DedupKey:    jobDedupKey(orig.Type, orig.Target, params),
		RetriedFrom: orig.ID,
	}
	if err := s.db.CreateJob(retry); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to create retry job")
		return
	}

	s.audit.LogResource(username, audit.ActionJobRetry, audit.ResourceJob, retry.ID,
		map[string]interface{}{
			"type": retry.Type, "target": retry.Target,
			"originalJobId": orig.ID, "retriedFrom": orig.ID,
		}, s.getClientIP(r), r.UserAgent())

	view := toJobView(retry)
	s.goBg(func() {
		s.dispatchJobAsync(retry, jobCreatePayload{
			Type: retry.Type, Target: retry.Target, Parameters: params,
		}, username)
	})
	s.writeJSON(w, http.StatusCreated, view)
}

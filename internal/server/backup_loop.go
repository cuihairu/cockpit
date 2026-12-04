package server

import (
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/notification"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// ============ backup scheduling loop ============
//
// The server is the only global clock: every minute it scans for due enabled configs, dispatches backup.run to the
// agent, and tracks the task's final state to fill in BackupRun (see docs/guide/backup-design.md D3).

const (
	backupMaxRetention = 365
	backupMaxIntervalH = 168 // every:Nh upper limit is one week
)

var (
	// backupCheckInterval scheduling scan period; package-level variable only for test injection,
	// the default value is the production value
	backupCheckInterval = time.Minute
	// backupTrackTimeout total time limit for task tracking (packing a large directory can take long);
	// package-level variable only for test injection, the default value is the production value
	backupTrackTimeout = 30 * time.Minute
	// backupTrackInterval final-state polling interval for tasks; var so tests can shorten the wait
	backupTrackInterval = 5 * time.Second
	// backupNameRe backup name constraint (same as the agent side)
	backupNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// backupRemoteDestRe rclone remote destination remote:path (M2 D22, same rule as the agent side:
	// the remote name syntactically does not start with - to avoid flag confusion, the path segment forbids whitespace and control characters)
	backupRemoteDestRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*:[^\x00-\x20\x7f]+$`)
	// backupFileNameRe file-name validation when deleting files (same as the agent side)
	backupFileNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.tar\.gz$`)
)

// ValidBackupName validates a backup name
func ValidBackupName(name string) bool { return backupNameRe.MatchString(name) }

// ValidBackupRemoteDest validates an rclone remote destination (M2 D22; the empty value is handled
// by the caller as "offsite not enabled")
func ValidBackupRemoteDest(dest string) bool { return backupRemoteDestRe.MatchString(dest) }

// ValidBackupSchedule validates the schedule form: manual / daily@HH:mm / every:Nh
func ValidBackupSchedule(s string) bool {
	switch {
	case s == "manual":
		return true
	case strings.HasPrefix(s, "daily@"):
		parts := strings.SplitN(strings.TrimPrefix(s, "daily@"), ":", 2)
		if len(parts) != 2 {
			return false
		}
		h, err1 := strconv.Atoi(parts[0])
		m, err2 := strconv.Atoi(parts[1])
		return err1 == nil && err2 == nil && h >= 0 && h <= 23 && m >= 0 && m <= 59 && len(parts[0]) <= 2 && len(parts[1]) <= 2
	case strings.HasPrefix(s, "every:"):
		raw := strings.TrimSuffix(strings.TrimPrefix(s, "every:"), "h")
		n, err := strconv.Atoi(raw)
		return err == nil && n >= 1 && n <= backupMaxIntervalH && raw != ""
	default:
		return false
	}
}

// ValidBackupSources validates the source path list: non-empty and all absolute paths
func ValidBackupSources(sources []string) bool {
	if len(sources) == 0 {
		return false
	}
	for _, s := range sources {
		if !strings.HasPrefix(s, "/") {
			return false
		}
	}
	return true
}

// ParseBackupSources parses the sources JSON in a config. Corrupt JSON (S10) returns an error;
// the caller must reject rather than dispatch with an empty list and pretend success.
func ParseBackupSources(raw string) ([]string, error) {
	var out []string
	if raw == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("parse backup sources: %w", err)
	}
	return out, nil
}

// NextBackupRunAt computes the next run time (server local time zone); manual returns 0
func NextBackupRunAt(schedule string, now time.Time) int64 {
	switch {
	case schedule == "manual":
		return 0
	case strings.HasPrefix(schedule, "daily@"):
		// Input comes from historical DB rows and may be an incomplete "daily@HH" form; the length check
		// prevents an out-of-range parts[1] panic (S2). Abnormal formats are treated as manual and return 0.
		parts := strings.SplitN(strings.TrimPrefix(schedule, "daily@"), ":", 2)
		if len(parts) != 2 {
			return 0
		}
		h, _ := strconv.Atoi(parts[0])
		m, _ := strconv.Atoi(parts[1])
		next := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
		if !next.After(now) {
			next = next.Add(24 * time.Hour)
		}
		return next.Unix()
	case strings.HasPrefix(schedule, "every:"):
		raw := strings.TrimSuffix(strings.TrimPrefix(schedule, "every:"), "h")
		n, _ := strconv.Atoi(raw)
		return now.Add(time.Duration(n) * time.Hour).Unix()
	default:
		return 0
	}
}

// startBackupLoop starts the backup scheduling loop
func (s *Server) startBackupLoop() {
	s.goBg(func() {
		ticker := time.NewTicker(backupCheckInterval)
		defer ticker.Stop()

		s.recoverOrphanBackupRuns()
		for {
			select {
			case <-ticker.C:
				s.dispatchDueBackups()
			case <-s.ctx.Done():
				return
			}
		}
	})
}

// recoverOrphanBackupRuns marks leftover running records as failed after a server restart
// (the task state is lost; waiting on would only leave them running forever)
func (s *Server) recoverOrphanBackupRuns() {
	runs, err := s.db.RunningBackupRuns()
	if err != nil {
		return
	}
	for _, run := range runs {
		run.Status = "failed"
		run.Error = "server restarted during backup"
		run.FinishedAt = time.Now().Unix()
		if err := s.db.UpdateBackupRun(run); err != nil {
			log.Printf("recover backup run %d: %v", run.ID, err)
			continue
		}
		if cfg, err := s.db.GetBackupConfig(run.ConfigID); err == nil && cfg.LastStatus == "running" {
			cfg.LastStatus = "failed"
			_ = s.db.UpdateBackupConfig(cfg)
		}
	}
	if len(runs) > 0 {
		log.Printf("Recovered %d orphan backup runs", len(runs))
	}
}

// dispatchDueBackups scans for due configs and dispatches them
func (s *Server) dispatchDueBackups() {
	due, err := s.db.DueBackupConfigs(time.Now().Unix())
	if err != nil {
		log.Printf("list due backups: %v", err)
		return
	}
	for _, cfg := range due {
		// Advance the next run time first, to avoid hammering the agent with a retry every minute after an execution failure
		cfg.NextRunAt = NextBackupRunAt(cfg.Schedule, time.Now())
		if err := s.db.UpdateBackupConfig(cfg); err != nil {
			log.Printf("advance next_run_at for config %d: %v", cfg.ID, err)
			continue
		}
		if _, err := s.startBackupRun(cfg, "scheduled"); err != nil {
			log.Printf("dispatch backup config %d (%s): %v", cfg.ID, cfg.Name, err)
		}
	}
}

// startBackupRun dispatches one backup run (shared by scheduled and manual). Returns the run record ID.
func (s *Server) startBackupRun(cfg *storage.BackupConfig, trigger string) (uint, error) {
	if cfg.LastStatus == "running" {
		return 0, fmt.Errorf("backup %s already running", cfg.Name)
	}
	// The server side validates as well (the agent side has a second line of defense)
	if !ValidBackupName(cfg.Name) {
		return 0, fmt.Errorf("invalid backup name: %q", cfg.Name)
	}
	destDir := cfg.DestDir
	if destDir == "" {
		return 0, fmt.Errorf("destDir required")
	}
	sources, err := ParseBackupSources(cfg.Sources)
	if err != nil {
		return 0, fmt.Errorf("invalid sources for backup %s: %w", cfg.Name, err)
	}

	now := time.Now()
	run := &storage.BackupRun{
		ConfigID:  cfg.ID,
		Status:    "running",
		StartedAt: now.Unix(),
	}
	if err := s.db.CreateBackupRun(run); err != nil {
		return 0, fmt.Errorf("create run record: %w", err)
	}

	// Agent offline or other dispatch failure: record a failed final state, do not set running
	resp, err := s.CallAgent(cfg.AgentID, "backup.run", map[string]interface{}{
		"configId":   float64(cfg.ID),
		"name":       cfg.Name,
		"sources":    sourcesToIface(sources),
		"destDir":    destDir,
		"retention":  float64(cfg.Retention),
		"remoteDest": cfg.RemoteDest, // empty = do not push (M2 D18)
		"preHook":    cfg.PreHook,    // empty = do not execute (M3 D26)
	})
	if err != nil {
		run.Status = "failed"
		run.Error = truncateErr(err)
		run.FinishedAt = now.Unix()
		_ = s.db.UpdateBackupRun(run)
		cfg.LastStatus = "failed"
		cfg.LastRunAt = now.Unix()
		_ = s.db.UpdateBackupConfig(cfg)
		s.notifyBackupFailed(cfg, run.Error)
		return run.ID, fmt.Errorf("dispatch to agent: %w", err)
	}

	taskID := extractTaskID(resp)
	run.TaskID = taskID
	_ = s.db.UpdateBackupRun(run)

	cfg.LastStatus = "running"
	cfg.LastRunAt = now.Unix()
	_ = s.db.UpdateBackupConfig(cfg)

	log.Printf("Backup dispatched: config=%d name=%s agent=%s task=%s trigger=%s",
		cfg.ID, cfg.Name, cfg.AgentID, taskID, trigger)
	// Take parameter values before the go statement: the track goroutine no longer reads *cfg, so the caller's subsequent updates
	// to the same config object (e.g. the LastStatus write-back) do not constitute a data race (caught by CI -race)
	configID, agentID := cfg.ID, cfg.AgentID
	s.backupTrackWG.Add(1)
	go func() {
		defer s.backupTrackWG.Done()
		s.trackBackupTask(configID, agentID, taskID, run.ID)
	}()
	return run.ID, nil
}

// backupTaskResult agent task final-state snapshot (M2 adds Remote*: rclone push results)
type backupTaskResult struct {
	Status       string
	File         string
	Size         int64
	Error        string
	RemoteStatus string // ok / failed (empty when RemoteDest is not enabled)
	RemoteError  string
}

// trackBackupTask polls the agent task status until final state/timeout/server shutdown, fills in the history and notifies
func (s *Server) trackBackupTask(configID uint, agentID, taskID string, runID uint) {
	deadline := time.Now().Add(backupTrackTimeout)
	// The poll interval is read into a local at startup: the background goroutine no longer repeatedly reads the package-level variable,
	// so test injection/default restoration is concurrency-safe with it (exit is observable via backupTrackWG)
	poll := backupTrackInterval
	result := backupTaskResult{Status: "failed"}
	finishedAt := time.Now().Unix()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(poll):
		}

		res, done := s.pollBackupTask(agentID, taskID)
		if !done {
			if time.Now().After(deadline) {
				result.Status, finishedAt, result.Error = "failed", time.Now().Unix(), "backup task timed out"
			} else {
				continue
			}
		} else {
			result = res
			finishedAt = time.Now().Unix()
		}

		if run, err := s.db.GetBackupRun(runID); err == nil {
			run.Status = result.Status
			run.File = result.File
			run.Size = result.Size
			run.Error = result.Error
			run.RemoteStatus = result.RemoteStatus
			run.RemoteError = result.RemoteError
			run.FinishedAt = finishedAt
			_ = s.db.UpdateBackupRun(run)
		}
		if cfg, err := s.db.GetBackupConfig(configID); err == nil {
			cfg.LastStatus = result.Status
			_ = s.db.UpdateBackupConfig(cfg)
			if result.Status == "failed" {
				s.notifyBackupFailed(cfg, result.Error)
			}
			// M2 D21: local success but offsite push failure -> separate notification, task final state unchanged
			if result.Status == "success" && result.RemoteStatus == "failed" {
				s.notifyBackupRemoteFailed(cfg, result.RemoteError)
			}
		}
		log.Printf("Backup task finished: config=%d task=%s status=%s file=%s size=%d remote=%s",
			configID, taskID, result.Status, result.File, result.Size, result.RemoteStatus)
		return
	}
}

// pollBackupTask queries the task status once, returning (final-state snapshot, whether final).
// An offline agent stays non-final awaiting reconnection; an unknown task (agent restart lost in-memory state) is treated as failed.
func (s *Server) pollBackupTask(agentID, taskID string) (backupTaskResult, bool) {
	resp, err := s.CallAgent(agentID, "backup.task.get", map[string]interface{}{"taskId": taskID})
	if err == ErrAgentNotFound {
		// Agent offline: task state unknown, stay running awaiting reconnection
		return backupTaskResult{}, false
	}
	if err != nil {
		return backupTaskResult{Status: "failed", Error: truncateErr(err)}, true
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		return backupTaskResult{}, false
	}
	if rpcResp.Status == "error" {
		if strings.Contains(rpcResp.Error, "not found") {
			return backupTaskResult{Status: "failed", Error: "task lost on agent"}, true
		}
		return backupTaskResult{}, false
	}
	data, ok := rpcResp.Data.(map[string]interface{})
	if !ok {
		return backupTaskResult{}, false
	}
	switch mapString(data, "status") {
	case "success":
		return backupTaskResult{
			Status:       "success",
			File:         mapString(data, "file"),
			Size:         mapInt64(data, "size"),
			RemoteStatus: mapString(data, "remoteStatus"),
			RemoteError:  mapString(data, "remoteError"),
		}, true
	case "failed":
		errMsg := mapString(data, "error")
		if errMsg == "" {
			errMsg = "backup failed on agent"
		}
		return backupTaskResult{
			Status: "failed",
			File:   mapString(data, "file"),
			Size:   mapInt64(data, "size"),
			Error:  errMsg,
		}, true
	default: // running / unknown status
		return backupTaskResult{}, false
	}
}

// notifyBackupFailed backup-failure notification (goes through the event allowlist, not sent when not enabled)
func (s *Server) notifyBackupFailed(cfg *storage.BackupConfig, errMsg string) {
	s.notifier.SendNonBlocking(&notification.Notification{
		EventType:    notification.BackupFailed,
		Title:        fmt.Sprintf("备份失败: %s", cfg.Name),
		Message:      errMsg,
		Level:        "error",
		ResourceType: "backup",
		ResourceID:   fmt.Sprintf("%d", cfg.ID),
		Time:         time.Now(),
	})
}

// notifyBackupRemoteFailed offsite-push-failure notification (M2 D21: the local backup already succeeded,
// only the remote leg is broken; goes through a separate event allowlist)
func (s *Server) notifyBackupRemoteFailed(cfg *storage.BackupConfig, errMsg string) {
	if errMsg == "" {
		errMsg = "rclone copy failed"
	}
	s.notifier.SendNonBlocking(&notification.Notification{
		EventType:    notification.BackupRemoteFailed,
		Title:        fmt.Sprintf("备份异地推送失败: %s", cfg.Name),
		Message:      errMsg,
		Level:        "error",
		ResourceType: "backup",
		ResourceID:   fmt.Sprintf("%d", cfg.ID),
		Time:         time.Now(),
	})
}

// ============ helpers ============

func sourcesToIface(ss []string) []interface{} {
	out := make([]interface{}, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func extractTaskID(resp *protocol.Message) string {
	if resp == nil {
		return ""
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		return ""
	}
	m, ok := rpcResp.Data.(map[string]interface{})
	if !ok {
		return ""
	}
	return mapString(m, "taskId")
}

func truncateErr(err error) string {
	s := err.Error()
	if len(s) > 480 {
		s = s[:480]
	}
	return s
}

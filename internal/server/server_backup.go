package server

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/notification"
)

// osChmod injection point: chmod always succeeds inside TempDir; the failure-alert branch exists only for test coverage.
var osChmod = os.Chmod

// serverBackupNow injection point: the clock for backup filename timestamps, defaulting to the production value. Tests
// freeze this clock so the "second backup in the same second -> already exists" branch triggers deterministically (on -race slow machines
// each VACUUM INTO takes about 1s, so the real clock systematically crosses seconds and would break the probabilistic retry loop).
var serverBackupNow = time.Now

// authGenerateResetToken injection point: reset-token generation can only fail via crypto/rand;
// the error branch exists only for test coverage.
var authGenerateResetToken = auth.GenerateResetToken

// serviceGenerateToken injection point: session issuance after TOTP verification can only fail via crypto/rand;
// the error branch exists only for test coverage.
var serviceGenerateToken = (*auth.Service).GenerateToken

// Server's own SQLite backup (see docs/guide/server-backup-design.md):
// VACUUM INTO online-produces a compact copy into <db dir>/server-backups/; the directory is the source of truth
// (no DB table). Restore = stop the service and replace the file (D8).
// M2: after a local backup succeeds, push it off-site via rclone copy (remote:path, credentials only in
// the server host's rclone.conf); a push failure does not affect the local result (D14/D16).

// Setting keys: backup interval (hours) and retention days (read every round, no cache)
const (
	ServerBackupIntervalSettingKey   = "server_backup.interval_hours"
	ServerBackupRetentionSettingKey  = "server_backup.retention_days"
	ServerBackupRemoteDestSettingKey = "server_backup.remote_dest"
)

const (
	serverBackupDefaultIntervalHours = 24
	serverBackupMaxIntervalHours     = 168
	serverBackupDefaultRetentionDays = 7
	serverBackupMaxRetentionDays     = 365

	// Off-site target length cap and shape validation (M2 D13, same source as the agent-side backupRemoteDestRe:
	// remote names not starting with - eradicate flag confusion)
	serverBackupRemoteDestMaxLen = 512
	serverBackupRemoteDestRe     = `^[A-Za-z0-9][A-Za-z0-9._-]*:[^\x00-\x20\x7f]+$`

	// Strict filename pattern: cockpit-YYYYMMDD-HHMMSS.db (D7, prevents traversal/arbitrary deletion)
	serverBackupNameRe = `^cockpit-\d{8}-\d{6}\.db$`
)

// serverBackupLoop wake cadence. The package-level variable exists only for test injection; the default is the production value.
var serverBackupTick = time.Hour

// rclone executable and push timeout (shared by server backup and recording archiving, recording M2
// D15). The package-level variables exist only for test injection; the defaults are the production values. All reads and writes hold
// serverRcloneMu: recording archiving runs in an async goroutine that races with the injection restore of test cleanup,
// and bare reads/writes are a data race (two instances caught by CI -race).
var (
	serverRcloneMu            sync.RWMutex
	serverRcloneBin           = "rclone"
	serverBackupRemoteMaxWait = 5 * time.Minute
)

// serverRcloneConfig snapshots the current injected rclone values (executable, push timeout)
func serverRcloneConfig() (string, time.Duration) {
	serverRcloneMu.RLock()
	defer serverRcloneMu.RUnlock()
	return serverRcloneBin, serverBackupRemoteMaxWait
}

// rcloneCopyLocalFile pushes a single local file to a remote via rclone copy (shared by server backup
// M2 D11 and recording archiving M2 D15). Timeout kills the whole process + WaitDelay force-breaks the pipe so orphaned grandchild
// processes cannot hold Wait; on failure the error includes an stderr summary (exit status alone carries no information).
func rcloneCopyLocalFile(local, remoteDest string) error {
	bin, maxWait := serverRcloneConfig()
	ctx, cancel := context.WithTimeout(context.Background(), maxWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "copy", "--transfers", "2", local, remoteDest)
	// ctx cancellation kills only the rclone process itself; a grandchild process inheriting stdout (if any) would hold the pipe,
	// so WaitDelay force-breaks it when due and Wait is not held up by orphans (official rclone is a single binary, no such chain)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if summary := strings.TrimSpace(string(out)); summary != "" {
		if len(summary) > 2048 {
			summary = summary[:2048] + "…"
		}
		log.Printf("[remote] %s", summary)
	}
	if err == nil {
		return nil
	}
	detail := strings.TrimSpace(string(out))
	if len(detail) > 512 {
		detail = detail[:512]
	}
	if detail != "" {
		return fmt.Errorf("rclone copy: %v: %s", err, detail)
	}
	return fmt.Errorf("rclone copy: %v", err)
}

// serverBackupRemoteDest reads the off-site target Setting; empty = disabled. Dirty values (hand-edited
// after the write entry point) are treated as unconfigured and logged, without blocking local backups (D13 reads loosely).
func (s *Server) serverBackupRemoteDest() string {
	v, err := s.db.GetSetting(ServerBackupRemoteDestSettingKey)
	if err != nil || v == "" {
		return ""
	}
	if len(v) > serverBackupRemoteDestMaxLen ||
		!regexp.MustCompile(serverBackupRemoteDestRe).MatchString(v) {
		log.Printf("Server backup remote_dest invalid, treating as unset: %q", v)
		return ""
	}
	return v
}

// serverBackupIntervalHours backup interval; 0 = disabled; invalid values fall back to the default
func (s *Server) serverBackupIntervalHours() int {
	v, err := s.db.GetSetting(ServerBackupIntervalSettingKey)
	if err != nil || v == "" {
		return serverBackupDefaultIntervalHours
	}
	n, convErr := strconv.Atoi(v)
	if convErr != nil || n < 0 || n > serverBackupMaxIntervalHours {
		return serverBackupDefaultIntervalHours
	}
	return n
}

// serverBackupRetentionDays retention days; 0 = forever; invalid values fall back to the default
func (s *Server) serverBackupRetentionDays() int {
	v, err := s.db.GetSetting(ServerBackupRetentionSettingKey)
	if err != nil || v == "" {
		return serverBackupDefaultRetentionDays
	}
	n, convErr := strconv.Atoi(v)
	if convErr != nil || n < 0 || n > serverBackupMaxRetentionDays {
		return serverBackupDefaultRetentionDays
	}
	return n
}

// serverBackupDir backup directory: server-backups/ next to the database file
func (s *Server) serverBackupDir() string {
	dbPath := "./data/cockpit.db"
	if s.cfg != nil && s.cfg.Database != nil && s.cfg.Database.Path != "" {
		dbPath = s.cfg.Database.Path
	}
	return filepath.Join(filepath.Dir(dbPath), "server-backups")
}

// serverBackupFile view of a single backup file (structure returned by the list API)
type serverBackupFile struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

// isValidServerBackupName validates a backup filename (strict pattern, D7)
func isValidServerBackupName(name string) bool {
	ok, err := regexp.MatchString(serverBackupNameRe, name)
	return err == nil && ok
}

// listServerBackups scans the directory to build the backup list (filename descending = time descending)
func (s *Server) listServerBackups() ([]serverBackupFile, error) {
	entries, err := os.ReadDir(s.serverBackupDir())
	if os.IsNotExist(err) {
		return []serverBackupFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	return serverBackupList(entries), nil
}

// serverBackupList filters and sorts backup files. e.Info() is a lazy Lstat (ReadDir does not pre-stat
// entries with a known d_type), so this step can fail when the backup directory is being cleaned concurrently -- skip that
// entry and continue. The error branch is deterministically covered via a DirEntry stub (the real-machine race window is too narrow).
func serverBackupList(entries []os.DirEntry) []serverBackupFile {
	var list []serverBackupFile
	for _, e := range entries {
		if e.IsDir() || !isValidServerBackupName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		list = append(list, serverBackupFile{Name: e.Name(), Size: info.Size(), ModTime: info.ModTime()})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name > list[j].Name })
	return list
}

// latestServerBackupAt time of the most recent backup (returns the zero value when there is no backup)
func (s *Server) latestServerBackupAt() time.Time {
	list, err := s.listServerBackups()
	if err != nil || len(list) == 0 {
		return time.Time{}
	}
	// the filename is the timestamp (UTC, locale-independent, used only for interval comparison)
	name := strings.TrimSuffix(strings.TrimPrefix(list[0].Name, "cockpit-"), ".db")
	t, err := time.ParseInLocation("20060102-150405", name, time.Local)
	if err != nil {
		return time.Time{}
	}
	return t
}

// runServerBackup performs one VACUUM INTO backup and returns the filename
func (s *Server) runServerBackup() (string, error) {
	dir := s.serverBackupDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("create server-backups dir: %w", err)
	}
	name := "cockpit-" + serverBackupNow().Format("20060102-150405") + ".db"
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("backup already exists this second: %s", name)
	}
	if err := s.db.VacuumInto(path); err != nil {
		os.Remove(path) // no half-finished leftovers
		return "", fmt.Errorf("vacuum into: %w", err)
	}
	if err := osChmod(path, 0600); err != nil {
		log.Printf("Server backup chmod %s failed: %v", name, err)
	}
	log.Printf("Server DB backup created: %s", name)
	s.pushServerBackupRemote(name)
	return name, nil
}

// pushServerBackupRemote off-site push after a local backup succeeds (M2 D14: failure does not affect the local
// result or the caller's return). Silently skips when remote_dest is unconfigured.
func (s *Server) pushServerBackupRemote(name string) {
	remoteDest := s.serverBackupRemoteDest()
	if remoteDest == "" {
		return
	}
	local := filepath.Join(s.serverBackupDir(), name)
	log.Printf("[remote] rclone copy %s → %s", name, remoteDest)
	if err := rcloneCopyLocalFile(local, remoteDest); err != nil {
		log.Printf("[remote] server backup push failed: %v", err)
		s.notifyServerBackupRemoteFailed(name, err.Error())
		return
	}
	log.Printf("[remote] server backup pushed: %s", name)
}

// notifyServerBackupRemoteFailed push-failure notification (M2 D16: the local backup already succeeded, only the remote
// link broke; goes through the standalone event allowlist, and SendNonBlocking skips by itself when the notifier is not enabled).
func (s *Server) notifyServerBackupRemoteFailed(name, errMsg string) {
	if s.notifier == nil {
		return
	}
	s.notifier.SendNonBlocking(&notification.Notification{
		EventType:    notification.ServerBackupRemoteFailed,
		Title:        "面板数据库异地推送失败",
		Message:      fmt.Sprintf("%s: %s", name, errMsg),
		Level:        "error",
		ResourceType: "server_backup",
		ResourceID:   name,
		Time:         time.Now(),
	})
}

// rcloneAvailable live probe of the prerequisites for off-site pushes (server backup M2 D18: installing
// rclone later needs no restart)
func rcloneAvailable() bool {
	bin, _ := serverRcloneConfig()
	_, err := exec.LookPath(bin)
	return err == nil
}

// cleanupServerBackups cleans up expired backups by retention days (0 = forever)
func (s *Server) cleanupServerBackups() {
	days := s.serverBackupRetentionDays()
	if days <= 0 {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	list, err := s.listServerBackups()
	if err != nil {
		return
	}
	removed := 0
	for _, b := range list {
		if b.ModTime.Before(cutoff) {
			if err := os.Remove(filepath.Join(s.serverBackupDir(), b.Name)); err == nil {
				removed++
			}
		}
	}
	if removed > 0 {
		log.Printf("Cleaned up %d expired server backups", removed)
	}
}

// serverBackupLoop scheduled backup loop (D3: wakes hourly, interval can be changed dynamically)
func (s *Server) serverBackupLoop() {
	ticker := time.NewTicker(serverBackupTick)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if s.serverBackupIntervalHours() <= 0 {
				continue // disabled
			}
			last := s.latestServerBackupAt()
			if !last.IsZero() && time.Since(last) < time.Duration(s.serverBackupIntervalHours())*time.Hour {
				continue
			}
			if _, err := s.runServerBackup(); err != nil {
				log.Printf("Server DB backup failed: %v", err)
			}
			s.cleanupServerBackups()
		case <-s.ctx.Done():
			return
		}
	}
}

package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
)

// Server's own database backup API (see docs/guide/server-backup-design.md):
//
//	GET    /api/server-backups            list (directory scan, not audited)
//	GET    /api/server-backups/config     read config (M2 includes remote_dest/rclone_available)
//	PUT    /api/server-backups/config     write config (interval/retention/off-site target)
//	POST   /api/server-backups/run        run backup now (audited; also pushes when remote_dest is non-empty)
//	POST   /api/server-backups/{name}/sync-remote   manual re-push (M2 D17, audited)
//	GET    /api/server-backups/{name}/download   download (audited)
//	DELETE /api/server-backups/{name}            delete (audited)

// handleServerBackups dispatches /api/server-backups and its sub-paths
func (s *Server) handleServerBackups(w http.ResponseWriter, r *http.Request) {
	// When entered via serveAPI, r.URL.Path carries the /api prefix and must be stripped before
	// comparing (otherwise everything falls to the 404 fallback and the Web backup page
	// is unusable; same class of defect as handleRecordings/handleDNS, found in real-machine acceptance 2026-09-30)
	sub := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api"), "/server-backups"), "/")
	switch {
	case sub == "":
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleServerBackupsList(w, r)
	case sub == "config":
		s.handleServerBackupsConfig(w, r)
	case sub == "run":
		if r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleServerBackupsRun(w, r)
	case strings.HasSuffix(sub, "/sync-remote"):
		name := strings.TrimSuffix(sub, "/sync-remote")
		if !isValidServerBackupName(name) {
			s.handleError(w, r, http.StatusBadRequest, "invalid backup name")
			return
		}
		if r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleServerBackupSyncRemote(w, r, name)
	case strings.HasSuffix(sub, "/download"):
		name := strings.TrimSuffix(sub, "/download")
		if !isValidServerBackupName(name) {
			s.handleError(w, r, http.StatusBadRequest, "invalid backup name")
			return
		}
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleServerBackupDownload(w, r, name)
	default:
		// the only remaining valid shape is {name} (DELETE removes it)
		if !isValidServerBackupName(sub) {
			s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
			return
		}
		if r.Method != http.MethodDelete {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleServerBackupDelete(w, r, sub)
	}
}

// handleServerBackupsList backup list (filename descending = newest first)
func (s *Server) handleServerBackupsList(w http.ResponseWriter, r *http.Request) {
	list, err := s.listServerBackups()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to list server backups")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"data": list})
}

// handleServerBackupsConfig config read/write
func (s *Server) handleServerBackupsConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"interval_hours":     s.serverBackupIntervalHours(),
			"retention_days":     s.serverBackupRetentionDays(),
			"remote_dest":        s.serverBackupRemoteDest(),
			"rclone_available":   rcloneAvailable(),
			"max_interval_hours": serverBackupMaxIntervalHours,
			"max_retention_days": serverBackupMaxRetentionDays,
		})
	case http.MethodPut:
		var req struct {
			IntervalHours *int    `json:"interval_hours"`
			RetentionDays *int    `json:"retention_days"`
			RemoteDest    *string `json:"remote_dest"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
			return
		}
		validate := func(v *int, max int, key string) error {
			if v == nil {
				return nil
			}
			if *v < 0 || *v > max {
				return fmt.Errorf("%s out of range [0, %d]", key, max)
			}
			return s.db.SetSetting(key, strconv.Itoa(*v))
		}
		if err := validate(req.IntervalHours, serverBackupMaxIntervalHours, ServerBackupIntervalSettingKey); err != nil {
			s.handleError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		if err := validate(req.RetentionDays, serverBackupMaxRetentionDays, ServerBackupRetentionSettingKey); err != nil {
			s.handleError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		// M2 D13: strict validation on write (lenient on read so local backups are not blocked; the write entry point must stop dirty values)
		if req.RemoteDest != nil {
			dest := strings.TrimSpace(*req.RemoteDest)
			if dest != "" && (len(dest) > serverBackupRemoteDestMaxLen ||
				!regexp.MustCompile(serverBackupRemoteDestRe).MatchString(dest)) {
				s.handleError(w, r, http.StatusBadRequest, "remote_dest must be remote:path (e.g. gdrive:cockpit)")
				return
			}
			if err := s.db.SetSetting(ServerBackupRemoteDestSettingKey, dest); err != nil {
				s.handleError(w, r, http.StatusInternalServerError, "failed to save remote_dest")
				return
			}
		}
		s.auditServerBackup(r, audit.ActionUpdate, "config", nil)
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"interval_hours": s.serverBackupIntervalHours(),
			"retention_days": s.serverBackupRetentionDays(),
			"remote_dest":    s.serverBackupRemoteDest(),
		})
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleServerBackupsRun runs a backup immediately
func (s *Server) handleServerBackupsRun(w http.ResponseWriter, r *http.Request) {
	name, err := s.runServerBackup()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.auditServerBackup(r, audit.ActionCreate, name, nil)
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"name": name})
}

// handleServerBackupSyncRemote manually re-pushes a given local backup to the current remote_dest
// (M2 D17: mirrors agent sync-remote; the remediation path after receiving a failure notification, rclone is idempotent)
func (s *Server) handleServerBackupSyncRemote(w http.ResponseWriter, r *http.Request, name string) {
	if s.serverBackupRemoteDest() == "" {
		s.handleError(w, r, http.StatusBadRequest, "remote_dest not configured")
		return
	}
	if _, err := os.Stat(filepath.Join(s.serverBackupDir(), name)); err != nil {
		s.handleError(w, r, http.StatusNotFound, "backup file not found")
		return
	}
	s.auditServerBackup(r, audit.ActionUpdate, name, map[string]string{"sync_remote": "true"})
	s.pushServerBackupRemote(name)
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"status": "ok"})
}

// handleServerBackupDownload streams the backup file for download
func (s *Server) handleServerBackupDownload(w http.ResponseWriter, r *http.Request, name string) {
	path := filepath.Join(s.serverBackupDir(), name)
	f, err := os.Open(path)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "backup file not found")
		return
	}
	defer f.Close()

	s.auditServerBackup(r, audit.ActionExport, name, nil)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	io.Copy(w, f)
}

// handleServerBackupDelete deletes the backup file
func (s *Server) handleServerBackupDelete(w http.ResponseWriter, r *http.Request, name string) {
	path := filepath.Join(s.serverBackupDir(), name)
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			s.handleError(w, r, http.StatusNotFound, "backup file not found")
		} else {
			s.handleError(w, r, http.StatusInternalServerError, "failed to delete backup")
		}
		return
	}
	s.auditServerBackup(r, audit.ActionDelete, name, nil)
	w.WriteHeader(http.StatusNoContent)
}

// auditServerBackup records the server backup audit (manual backup/config change/download/delete)
func (s *Server) auditServerBackup(r *http.Request, action, name string, details interface{}) {
	username := ""
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, action, audit.ResourceServerBackup, name,
		details, s.getClientIP(r), r.UserAgent())
}

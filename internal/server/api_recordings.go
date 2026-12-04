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

// Session recording API (see docs/guide/recording-design.md):
//
//	GET    /api/recordings                 list (descending, index carries no content, not audited)
//	GET    /api/recordings/config          read config (M2 D19: toggle/retention/remote/rclone detection)
//	PUT    /api/recordings/config          write config
//	GET    /api/recordings/{sid}/cast      fetch the .cast content (playback/download share one origin, audited)
//	POST   /api/recordings/{sid}/sync-remote   manually re-push the archive (M2 D18, audited)
//	DELETE /api/recordings/{sid}           delete file+metadata (audited)
//
// Recorded content contains historical terminal output (possibly sensitive), so fetching it must be traceable (D10).

// handleRecordings dispatches /api/recordings and /api/recordings/{sid}[/cast]
func (s *Server) handleRecordings(w http.ResponseWriter, r *http.Request) {
	// serveAPI has already stripped the /api prefix before dispatching, so this must strip it the
	// same way before comparing — previously it compared r.URL.Path (/api/recordings) directly
	// against the stripped path, so every subpath fell to 404 and the web recordings page
	// (axios baseURL=/api + /recordings) was entirely unusable (found during on-device acceptance, 2026-09-30)
	path := strings.TrimPrefix(r.URL.Path, "/api")
	if path == "/recordings" {
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleRecordingsList(w, r)
		return
	}
	if path == "/recordings/config" {
		s.handleRecordingsConfig(w, r)
		return
	}
	rest := strings.TrimPrefix(path, "/recordings/")
	parts := strings.Split(rest, "/")
	if len(parts) == 2 && parts[1] == "cast" {
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleRecordingCast(w, r, parts[0])
		return
	}
	if len(parts) == 2 && parts[1] == "sync-remote" {
		if r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleRecordingSyncRemote(w, r, parts[0])
		return
	}
	if len(parts) == 1 {
		if r.Method != http.MethodDelete {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleRecordingDelete(w, r, parts[0])
		return
	}
	s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
}

// handleRecordingsList descending list (in-progress recordings included, duration=0)
func (s *Server) handleRecordingsList(w http.ResponseWriter, r *http.Request) {
	list, err := s.db.ListTerminalRecordings(200)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to list recordings")
		return
	}
	// gorm Find always returns a non-nil empty slice on empty tables, no fallback needed
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"data": list})
}

// handleRecordingCast streams the recording file (playback and download share one origin).
// The URL keeps /{sid}/cast (the semantics are "fetch the recording content"); the extension
// branches on rec.Format (M3 D4: cast=asciinema stream, guac=Guacamole session stream), zero frontend changes.
func (s *Server) handleRecordingCast(w http.ResponseWriter, r *http.Request, sessionID string) {
	rec, err := s.db.GetTerminalRecording(sessionID)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "recording not found")
		return
	}
	ext := recordingExt(rec.Format)
	path := filepath.Join(s.recordingsDir(), sessionID+ext)
	f, err := os.Open(path)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "recording file missing")
		return
	}
	defer f.Close()

	s.auditRecording(r, audit.ActionView, sessionID, nil)

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+sessionID+ext+`"`)
	io.Copy(w, f)
}

// handleRecordingDelete deletes the recording file and its metadata
func (s *Server) handleRecordingDelete(w http.ResponseWriter, r *http.Request, sessionID string) {
	if _, err := s.db.GetTerminalRecording(sessionID); err != nil {
		s.handleError(w, r, http.StatusNotFound, "recording not found")
		return
	}
	ext := ".cast"
	if rec, err := s.db.GetTerminalRecording(sessionID); err == nil && rec != nil {
		ext = recordingExt(rec.Format)
	}
	path := filepath.Join(s.recordingsDir(), sessionID+ext)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		s.handleError(w, r, http.StatusInternalServerError, "failed to remove recording file")
		return
	}
	if err := s.db.DeleteTerminalRecording(sessionID); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to delete recording")
		return
	}
	s.auditRecording(r, audit.ActionDelete, sessionID, nil)
	w.WriteHeader(http.StatusNoContent)
}

// handleRecordingsConfig config read/write (M2 D19: closes an M1 gap — two Settings previously
// had no REST/UI write entry; the remote archive target uses the server backup M2 validation rules)
func (s *Server) handleRecordingsConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		enabled := s.recordingEnabled()
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"enabled":            enabled,
			"retention_days":     s.recordingRetentionDays(),
			"remote_dest":        s.recordingRemoteDest(),
			"rclone_available":   rcloneAvailable(),
			"max_retention_days": recordingMaxRetentionDays,
		})
	case http.MethodPut:
		var req struct {
			Enabled       *bool   `json:"enabled"`
			RetentionDays *int    `json:"retention_days"`
			RemoteDest    *string `json:"remote_dest"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
			return
		}
		if req.Enabled != nil {
			v := "false"
			if *req.Enabled {
				v = "true"
			}
			if err := s.db.SetSetting(RecordingEnabledSettingKey, v); err != nil {
				s.handleError(w, r, http.StatusInternalServerError, "failed to save enabled")
				return
			}
		}
		if req.RetentionDays != nil {
			if *req.RetentionDays < 0 || *req.RetentionDays > recordingMaxRetentionDays {
				s.handleError(w, r, http.StatusBadRequest,
					fmt.Sprintf("retention_days out of range [0, %d]", recordingMaxRetentionDays))
				return
			}
			if err := s.db.SetSetting(RecordingRetentionSettingKey, strconv.Itoa(*req.RetentionDays)); err != nil {
				s.handleError(w, r, http.StatusInternalServerError, "failed to save retention_days")
				return
			}
		}
		// M2 D14: strict validation on write (reads stay lenient and never block recording; the write entry must stop dirty values)
		if req.RemoteDest != nil {
			dest := strings.TrimSpace(*req.RemoteDest)
			if dest != "" && (len(dest) > serverBackupRemoteDestMaxLen ||
				!regexp.MustCompile(serverBackupRemoteDestRe).MatchString(dest)) {
				s.handleError(w, r, http.StatusBadRequest, "remote_dest must be remote:path (e.g. gdrive:recordings)")
				return
			}
			if err := s.db.SetSetting(RecordingRemoteDestSettingKey, dest); err != nil {
				s.handleError(w, r, http.StatusInternalServerError, "failed to save remote_dest")
				return
			}
		}
		s.auditRecording(r, audit.ActionUpdate, "config", nil)
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"enabled":        s.recordingEnabled(),
			"retention_days": s.recordingRetentionDays(),
			"remote_dest":    s.recordingRemoteDest(),
		})
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleRecordingSyncRemote manually re-pushes the recording archive (M2 D18: the remediation
// path after receiving a failure notification; rclone copy is idempotent; synchronous, like the server backup re-push)
func (s *Server) handleRecordingSyncRemote(w http.ResponseWriter, r *http.Request, sessionID string) {
	if !recordingSessionIDRe.MatchString(sessionID) {
		s.handleError(w, r, http.StatusBadRequest, "invalid session id")
		return
	}
	if s.recordingRemoteDest() == "" {
		s.handleError(w, r, http.StatusBadRequest, "remote_dest not configured")
		return
	}
	if _, err := s.db.GetTerminalRecording(sessionID); err != nil {
		s.handleError(w, r, http.StatusNotFound, "recording not found")
		return
	}
	ext := ".cast"
	if rec, err := s.db.GetTerminalRecording(sessionID); err == nil && rec != nil {
		ext = recordingExt(rec.Format)
	}
	if _, err := os.Stat(filepath.Join(s.recordingsDir(), sessionID+ext)); err != nil {
		s.handleError(w, r, http.StatusNotFound, "recording file missing")
		return
	}
	s.auditRecording(r, audit.ActionUpdate, sessionID, map[string]string{"sync_remote": "true"})
	s.pushRecordingRemote(sessionID)
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"status": "ok"})
}

// auditRecording records the recording content access audit
func (s *Server) auditRecording(r *http.Request, action, sessionID string, details interface{}) {
	username := ""
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, action, audit.ResourceRecording, sessionID,
		details, s.getClientIP(r), r.UserAgent())
}

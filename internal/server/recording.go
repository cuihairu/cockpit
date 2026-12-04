package server

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/notification"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Remote terminal session recording (see docs/guide/recording-design.md): on the server side it hooks into
// the agent→browser forwarding pipeline (HandleTerminalData), writes to disk in asciinema v2 format,
// and stores metadata in the TerminalRecording table. Zero changes on the agent side. Records output only (D4: input contains passwords).
// M2: when a recording ends, archive it off-site asynchronously via rclone (remote:path); on failure only notify, no local behavior change.

// Setting keys: on/off switch, retention days, and off-site archive target (read every round, no cache)
const (
	RecordingEnabledSettingKey    = "recording.enabled"
	RecordingRetentionSettingKey  = "recording.retention_days"
	RecordingRemoteDestSettingKey = "recording.remote_dest"
)

// sessionID strict form (uuid.NewString()): cast files are addressed by sid to prevent traversal
var recordingSessionIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const (
	recordingDefaultRetentionDays = 7
	recordingMaxRetentionDays     = 365
	recordingCleanupInterval      = time.Hour // cleanup execution throttle (hooked into the 30s cleanupLoop)
)

// recordingRemoteDest off-site archive target; empty = disabled. Dirty values (hand-edited after
// the write entry point) are treated as unconfigured and logged (same rule and same regex as server backup M2 D13).
func (s *Server) recordingRemoteDest() string {
	v, err := s.db.GetSetting(RecordingRemoteDestSettingKey)
	if err != nil || v == "" {
		return ""
	}
	if len(v) > serverBackupRemoteDestMaxLen ||
		!regexp.MustCompile(serverBackupRemoteDestRe).MatchString(v) {
		log.Printf("Recording remote_dest invalid, treating as unset: %q", v)
		return ""
	}
	return v
}

// recordingExt picks the file suffix by recording content format (M3 D4): guac = Guacamole session stream,
// everything else (including empty) = asciinema v2 .cast (compatible with old M1/M2 data).
func recordingExt(format string) string {
	if format == "guac" {
		return ".guac"
	}
	return ".cast"
}

// pushRecordingRemote performs the off-site archive after a recording ends (called asynchronously per
// M2 D16: does not drag down the session exit path). Silently skips when remote_dest is unconfigured; on failure sends recording.remote-failed.
// The suffix follows the recording format (M3 D4: .cast / .guac share the same directory and index, differing only in content format).
func (s *Server) pushRecordingRemote(sessionID string) {
	remoteDest := s.recordingRemoteDest()
	if remoteDest == "" {
		return
	}
	ext := ".cast"
	if rec, err := s.db.GetTerminalRecording(sessionID); err == nil && rec != nil {
		ext = recordingExt(rec.Format)
	}
	local := filepath.Join(s.recordingsDir(), sessionID+ext)
	log.Printf("[remote] rclone copy %s%s → %s", sessionID, ext, remoteDest)
	if err := rcloneCopyLocalFile(local, remoteDest); err != nil {
		log.Printf("[remote] recording archive push failed: %v", err)
		if s.notifier != nil {
			s.notifier.SendNonBlocking(&notification.Notification{
				EventType:    notification.RecordingRemoteFailed,
				Title:        "会话录制异地归档失败",
				Message:      fmt.Sprintf("%s%s: %v", sessionID, ext, err),
				Level:        "warning",
				ResourceType: "recording",
				ResourceID:   sessionID,
				Time:         time.Now(),
			})
		}
		return
	}
	log.Printf("[remote] recording archived: %s%s", sessionID, ext)
}

// recordingEnabled recording switch, enabled by default
func (s *Server) recordingEnabled() bool {
	v, err := s.db.GetSetting(RecordingEnabledSettingKey)
	return err != nil || v != "false"
}

// recordingRetentionDays retention days; 0 = forever; invalid values fall back to the default
func (s *Server) recordingRetentionDays() int {
	v, err := s.db.GetSetting(RecordingRetentionSettingKey)
	if err != nil || v == "" {
		return recordingDefaultRetentionDays
	}
	n := 0
	if _, convErr := fmt.Sscanf(v, "%d", &n); convErr != nil {
		return recordingDefaultRetentionDays
	}
	if n < 0 {
		n = 0
	}
	if n > recordingMaxRetentionDays {
		n = recordingMaxRetentionDays
	}
	return n
}

// recordingsDir recordings directory: recordings/ next to the database file
func (s *Server) recordingsDir() string {
	dbPath := "./data/cockpit.db"
	if s.cfg != nil && s.cfg.Database.Path != "" {
		dbPath = s.cfg.Database.Path
	}
	return filepath.Join(filepath.Dir(dbPath), "recordings")
}

// castHeader asciinema v2 header (D12: fixed 80x24, the playback side adapts)
type castHeader struct {
	Version   int               `json:"version"`
	Width     int               `json:"width"`
	Height    int               `json:"height"`
	Timestamp int64             `json:"timestamp"`
	Title     string            `json:"title,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
}

// castRecorder per-session recorder: appends [dt,"o",data] lines; Close is idempotent (D8)
type castRecorder struct {
	mu        sync.Mutex
	once      sync.Once
	f         *os.File
	start     time.Time
	bytes     int64
	sessionID string
	finish    func(durationMs, bytes int64) // writes back to the DB, called once at Close
}

// newCastRecorder creates the recording file and writes the header; creates the directory if missing
func newCastRecorder(path, sessionID, title string, startedAt time.Time) (*castRecorder, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create recordings dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return nil, fmt.Errorf("create cast file: %w", err)
	}
	header := castHeader{
		Version:   2,
		Width:     80,
		Height:    24,
		Timestamp: startedAt.Unix(),
		Title:     title,
		Env:       map[string]string{"TERM": "xterm-256color"},
	}
	raw, _ := json.Marshal(header)
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return nil, fmt.Errorf("write cast header: %w", err)
	}
	return &castRecorder{
		f:         f,
		start:     startedAt,
		bytes:     int64(len(raw) + 1),
		sessionID: sessionID,
	}, nil
}

// WriteOutput records one output event (safe on nil receiver); a write failure stops recording without affecting forwarding
func (r *castRecorder) WriteOutput(data []byte) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return
	}
	dt := time.Since(r.start).Seconds()
	// marshaling a slice of scalars always succeeds
	line, _ := json.Marshal([]interface{}{dt, "o", string(data)})
	line = append(line, '\n')
	n, err := r.f.Write(line)
	r.bytes += int64(n)
	if err != nil {
		// disk full/filesystem error: stop recording, remote control keeps working (D7)
		log.Printf("Recording %s stopped: write: %v", r.sessionID, err)
		r.f.Close()
		r.f = nil
	}
}

// Close finishes the recording and writes back metadata; idempotent, safe to call from both session exit paths (D8)
func (r *castRecorder) Close() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		r.mu.Lock()
		if r.f != nil {
			r.f.Close()
			r.f = nil
		}
		r.mu.Unlock()
		if r.finish != nil {
			r.finish(time.Since(r.start).Milliseconds(), r.bytes)
		}
	})
}

// startRecording starts recording for a terminal session: create the file + register metadata
func (s *Server) startRecording(session *TerminalSession) *castRecorder {
	path := filepath.Join(s.recordingsDir(), session.ID+".cast")
	title := fmt.Sprintf("cockpit %s@%s", session.Username, session.Host)
	rec, err := newCastRecorder(path, session.ID, title, session.CreatedAt)
	if err != nil {
		log.Printf("Recording start failed for session %s: %v", session.ID, err)
		return nil
	}
	meta := &storage.TerminalRecording{
		SessionID: session.ID,
		Username:  session.Username,
		AgentID:   session.AgentID,
		Host:      session.Host,
		Port:      session.Port,
		Protocol:  string(session.Protocol),
		StartedAt: session.CreatedAt,
	}
	if err := s.db.CreateTerminalRecording(meta); err != nil {
		log.Printf("Recording meta insert failed for session %s: %v", session.ID, err)
		rec.Close()
		return nil
	}
	rec.finish = func(durationMs, bytes int64) {
		if err := s.db.FinishTerminalRecording(session.ID, durationMs, bytes); err != nil {
			log.Printf("Recording finish failed for session %s: %v", session.ID, err)
		}
		// M2 D16: archive asynchronously after the write-back, without dragging the session exit path (the closed .cast is complete and safe to push)
		s.goBg(func() { s.pushRecordingRemote(session.ID) })
	}
	return rec
}

// cleanupExpiredRecordings cleans up expired recordings by retention days (files + records)
func (s *Server) cleanupExpiredRecordings() {
	days := s.recordingRetentionDays()
	if days <= 0 {
		return // keep forever
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	expired, err := s.db.ListExpiredTerminalRecordings(cutoff)
	if err != nil {
		log.Printf("List expired recordings failed: %v", err)
		return
	}
	for _, rec := range expired {
		path := filepath.Join(s.recordingsDir(), rec.SessionID+recordingExt(rec.Format))
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Printf("Remove recording file %s failed: %v", path, err)
			continue
		}
		if err := s.db.DeleteTerminalRecording(rec.SessionID); err != nil {
			log.Printf("Delete recording meta %s failed: %v", rec.SessionID, err)
		}
	}
	if len(expired) > 0 {
		log.Printf("Cleaned up %d expired terminal recordings", len(expired))
	}
}

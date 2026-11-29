package storage

import (
	"time"
)

// ============ TerminalRecording remote-control terminal session recordings ============
//
// Metadata index; the recording content (asciinema v2 .cast) lives on the
// server locally at data/recordings/<session_id>.cast; inserted at session
// start, backfilled with duration_ms / bytes at the end. See docs/guide/recording-design.md.

// TerminalRecording holds the metadata of a terminal session recording.
type TerminalRecording struct {
	ID        uint   `gorm:"primarykey" json:"id"`
	SessionID string `gorm:"uniqueIndex;size:64" json:"sessionId"`
	Username  string `gorm:"index;size:64" json:"username"`
	AgentID   string `gorm:"size:64" json:"agentId"`
	Host      string `gorm:"size:255" json:"host"`
	Port      int    `json:"port"`
	Protocol  string `gorm:"size:16" json:"protocol"`
	// Format is the recording shape: cast (asciinema v2 terminal stream, the
	// default; empty tolerates legacy data) or guac (Guacamole stream collected after guacd flushes; see todo.md M3 D1)
	Format     string    `gorm:"size:8" json:"format"`
	StartedAt  time.Time `json:"startedAt"`
	DurationMs int64     `json:"durationMs"` // backfilled at the end; 0 for sub-millisecond sessions, use FinishedAt for completion
	Bytes      int64     `json:"bytes"`      // backfilled at the end
	// FinishedAt is the end backfill moment; nil = in progress. DurationMs's 0
	// value collides with the "in progress" sentinel on sub-millisecond sessions (seen on fast CI), so completion uses this field.
	FinishedAt *time.Time `json:"finishedAt"`
}

// CreateTerminalRecording records the recording metadata when a session starts.
func (d *DB) CreateTerminalRecording(rec *TerminalRecording) error {
	return d.db.Create(rec).Error
}

// FinishTerminalRecording backfills duration and bytes at session end and stamps the completion time.
func (d *DB) FinishTerminalRecording(sessionID string, durationMs, bytes int64) error {
	return d.db.Model(&TerminalRecording{}).Where("session_id = ?", sessionID).
		Updates(map[string]interface{}{"duration_ms": durationMs, "bytes": bytes, "finished_at": time.Now()}).Error
}

// ListTerminalRecordings returns the recording list in reverse order (in-progress sessions included).
func (d *DB) ListTerminalRecordings(limit int) ([]*TerminalRecording, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var list []*TerminalRecording
	err := d.db.Order("id DESC").Limit(limit).Find(&list).Error
	return list, err
}

// GetTerminalRecording fetches a single record by session ID.
func (d *DB) GetTerminalRecording(sessionID string) (*TerminalRecording, error) {
	var rec TerminalRecording
	if err := d.db.Where("session_id = ?", sessionID).First(&rec).Error; err != nil {
		return nil, err
	}
	return &rec, nil
}

// DeleteTerminalRecording removes the recording metadata (the file is deleted by the caller).
func (d *DB) DeleteTerminalRecording(sessionID string) error {
	return d.db.Where("session_id = ?", sessionID).Delete(&TerminalRecording{}).Error
}

// ListExpiredTerminalRecordings fetches recordings with started_at earlier than cutoff
// (for retention cleanup; in-progress but expired sessions are also reclaimed — the file no longer has an active writer).
func (d *DB) ListExpiredTerminalRecordings(cutoff time.Time) ([]*TerminalRecording, error) {
	var list []*TerminalRecording
	err := d.db.Where("started_at < ?", cutoff).Find(&list).Error
	return list, err
}

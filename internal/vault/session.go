package vault

import (
	"sync"
	"time"
)

// Session is a provider-level unlock session (V3): it auto-locks when the TTL expires; TTL<=0 means the process lifetime.
// The session semantics are defined only here and shared by every implementation, so they are not scattered around.
type Session struct {
	mu       sync.Mutex
	unlocked bool
	deadline time.Time
	ttl      time.Duration
	nowFn    func() time.Time // Injected for tests
}

// NewSession creates a session; ttl<=0 = process lifetime (the default for unattended self-hosted restarts).
func NewSession(ttl time.Duration) *Session {
	return &Session{ttl: ttl, nowFn: time.Now}
}

// Unlock marks the session unlocked and refreshes the deadline. It is idempotent when already unlocked (re-verification is done by the provider layer).
func (s *Session) Unlock() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unlocked = true
	if s.ttl > 0 {
		s.deadline = s.nowFn().Add(s.ttl)
	}
}

// Lock locks immediately.
func (s *Session) Lock() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unlocked = false
}

// Check returns nil when the session is valid; returns ErrLocked when unlocked is false or the TTL has expired (auto-lock).
func (s *Session) Check() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.unlocked {
		return ErrLocked
	}
	if s.ttl > 0 && s.nowFn().After(s.deadline) {
		s.unlocked = false
		return ErrLocked
	}
	return nil
}

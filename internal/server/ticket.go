package server

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"sync"
	"time"
)

// randRead injection point: crypto/rand.Read cannot actually fail; the ticket-generation error branch
// exists only for test coverage (with it, the failure path of GenerateTicket in api_remote becomes reachable).
var randRead = rand.Read

// Ticket one-time short-lived WebSocket connection credential
type Ticket struct {
	ID        string
	UserID    string
	Username  string
	Params    map[string]string // connection parameters (agent_id, host, port, etc.)
	ExpiresAt time.Time
	Consumed  bool
	mu        sync.RWMutex
}

// TicketManager ticket manager
type TicketManager struct {
	tickets map[string]*Ticket
	mu      sync.RWMutex
}

// NewTicketManager creates a ticket manager
func NewTicketManager() *TicketManager {
	tm := &TicketManager{
		tickets: make(map[string]*Ticket),
	}
	go tm.cleanupLoop()
	return tm
}

// GenerateTicket generates a new ticket (valid for 5 minutes)
func (tm *TicketManager) GenerateTicket(userID, username string, params map[string]string) (*Ticket, error) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	// generate a random ticket ID (16 bytes)
	b := make([]byte, 16)
	if _, err := randRead(b); err != nil {
		return nil, err
	}
	ticketID := hex.EncodeToString(b)

	ticket := &Ticket{
		ID:        ticketID,
		UserID:    userID,
		Username:  username,
		Params:    params,
		ExpiresAt: time.Now().Add(5 * time.Minute),
		Consumed:  false,
	}

	tm.tickets[ticketID] = ticket
	// The ID is a live, one-time credential until consumed; never emit it to logs.
	log.Printf("Ticket generated for user %s", username)

	return ticket, nil
}

// ValidateTicket validates and consumes the ticket (single use)
func (tm *TicketManager) ValidateTicket(ticketID string) (*Ticket, bool) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	ticket, exists := tm.tickets[ticketID]
	if !exists {
		return nil, false
	}

	ticket.mu.Lock()
	defer ticket.mu.Unlock()

	// check whether it has already been consumed
	if ticket.Consumed {
		return nil, false
	}

	// check whether it has expired
	if time.Now().After(ticket.ExpiresAt) {
		delete(tm.tickets, ticketID)
		return nil, false
	}

	// mark as consumed
	ticket.Consumed = true

	return ticket, true
}

// cleanupLoop periodically cleans up expired tickets
func (tm *TicketManager) cleanupLoop() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		tm.mu.Lock()
		now := time.Now()
		for id, ticket := range tm.tickets {
			if now.After(ticket.ExpiresAt) {
				delete(tm.tickets, id)
			}
		}
		tm.mu.Unlock()
	}
}

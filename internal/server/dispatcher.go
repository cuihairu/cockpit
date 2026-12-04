package server

import (
	"log"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// handleMessage Agent -> Server message dispatch
func (s *Server) handleMessage(agent *Agent, msg *protocol.Message) {
	switch msg.Type {
	case protocol.MessageTypeHeartbeat:
		s.handleHeartbeat(agent, msg)
	case protocol.MessageTypeRPCResponse:
		s.handleRPCResponse(msg)
	case protocol.MessageTypeProxyData:
		s.handleProxyData(agent, msg)
	case protocol.MessageTypeProxyClose:
		s.handleProxyClose(agent, msg)
	case protocol.MessageTypeProxyError:
		s.handleProxyError(agent, msg)
	case protocol.MessageTypeProbeReport:
		s.handleProbeReport(agent, msg)
	case protocol.MessageTypeLivenessReport:
		s.handleLivenessReport(agent, msg)
	case protocol.MessageTypeExecLog:
		s.handleExecLogReport(agent, msg)
	default:
		log.Printf("Unknown message type: %s from agent %s", msg.Type, agent.ID)
	}
}

// handleHeartbeat handles heartbeat
func (s *Server) handleHeartbeat(agent *Agent, msg *protocol.Message) {
	agent.Heartbeat()

	// DB last_seen write-back: the basis for expiry judgement (D-2026-10-08-3 root cause 1: previously it was only
	// persisted on register/disconnect, so after a server restart there was no way to judge stale "online" rows). nil-db guard as below.
	if s.db != nil {
		if err := s.db.TouchAgentLastSeen(agent.ID, time.Now()); err != nil {
			log.Printf("Agent %s last_seen update failed: %v", agent.ID, err)
		}
	}

	// Typed decoding of the heartbeat payload; ignore errors (the agent may send an empty payload)
	if hb, err := protocol.DecodeHeartbeat(msg); err == nil {
		if hb.SystemInfo != nil {
			s.handleSystemInfo(agent.ID, hb.SystemInfo)
		}
		// Start time + service surface: in-memory refresh + persistence (heartbeat is the only 30s-level refresh channel)
		if hb.StartedAt > 0 || hb.Services != nil {
			var startedAt time.Time
			if hb.StartedAt > 0 {
				startedAt = time.Unix(hb.StartedAt, 0)
			}
			var services []storage.AgentService
			if hb.Services != nil {
				services = AgentServicesFromPayload(hb.Services)
			}
			agent.UpdatePresence(startedAt, services)
			if s.db != nil {
				if err := s.db.UpdateAgentPresence(agent.ID, startedAt, services); err != nil {
					log.Printf("Agent %s presence update failed: %v", agent.ID, err)
				}
			}
		}
	}

	// Send ACK
	resp := protocol.NewMessage(protocol.MessageTypeHeartbeat, map[string]interface{}{
		"status":     "ack",
		"serverTime": time.Now().Unix(),
	})
	resp.ID = msg.ID // correlate request ID

	if err := agent.SendMessage(resp); err != nil {
		log.Printf("Agent %s heartbeat ack: %v", agent.ID, err)
	}
}

// handleRPCResponse handles RPC responses
func (s *Server) handleRPCResponse(msg *protocol.Message) {
	if ch, exists := s.registry.GetPendingResponse(msg.ID); exists {
		select {
		case ch <- msg:
		default:
			log.Printf("Response channel full for message %s", msg.ID)
		}
		s.registry.UnregisterPendingResponse(msg.ID)
	}
}

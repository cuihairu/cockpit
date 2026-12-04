package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"github.com/cuihairu/cockpit/internal/protocol"
)

// Live log tailing (see logs-design.md F4/F5):
//
//	POST /api/agents/{id}/logs/follow   body same as query params, NDJSON streaming response
//
// The data plane is pushed by the agent over proxy_data (proxyId="logs:<followId>"); this handler writes it into the HTTP stream;
// termination (agent process exit / cap / stop) arrives over proxy_close and is turned into an eof frame. Client disconnect
// (fetch abort) is sensed via r.Context().Done(), which then sends logs.follow.stop.
// Browse-type operations are not audited (F8, same discipline as queries D9).

const (
	// logsFollowMaxGlobal / logsFollowMaxPerAgent server-side follow caps (F5)
	logsFollowMaxGlobal   = 8
	logsFollowMaxPerAgent = 2
	logsFollowChanBuffer  = 256 // line buffer: absorbs bursty output, frames are dropped when full (does not stall the agent WS read loop)
	logsFollowProxyPrefix = "logs:"
)

// logsFollower one in-progress tailing stream (same registry pattern as terminalSessions)
type logsFollower struct {
	agentID string
	ch      chan string // lines pushed by the agent (including newline)
	done    chan string // termination reason (buffered 1, the close path never blocks)
	once    sync.Once
}

var (
	logsFollowersMu     sync.Mutex
	logsFollowers       = map[string]*logsFollower{}
	logsFollowsPerAgent = map[string]int{}
)

// registerLogsFollower cap check + registration (must happen before CallAgent follow.start,
// otherwise after start returns, agent backfill lines arriving before registration would drop frames)
func registerLogsFollower(followID, agentID string) (*logsFollower, bool) {
	logsFollowersMu.Lock()
	defer logsFollowersMu.Unlock()
	if len(logsFollowers) >= logsFollowMaxGlobal || logsFollowsPerAgent[agentID] >= logsFollowMaxPerAgent {
		return nil, false
	}
	f := &logsFollower{
		agentID: agentID,
		ch:      make(chan string, logsFollowChanBuffer),
		done:    make(chan string, 1),
	}
	logsFollowers[followID] = f
	logsFollowsPerAgent[agentID]++
	return f, true
}

// removeLogsFollower deregisters and returns the follower (nil if absent, idempotent)
func removeLogsFollower(followID string) *logsFollower {
	logsFollowersMu.Lock()
	defer logsFollowersMu.Unlock()
	f := logsFollowers[followID]
	if f != nil {
		delete(logsFollowers, followID)
		logsFollowsPerAgent[f.agentID]--
		if logsFollowsPerAgent[f.agentID] <= 0 {
			delete(logsFollowsPerAgent, f.agentID)
		}
	}
	return f
}

// HandleLogsFollowData server.go proxy_data dispatch entry (proxyId="logs:<followId>")
func (s *Server) HandleLogsFollowData(proxyID string, data []byte) {
	followID := strings.TrimPrefix(proxyID, logsFollowProxyPrefix)
	logsFollowersMu.Lock()
	f := logsFollowers[followID]
	logsFollowersMu.Unlock()
	if f == nil {
		return // stream already gone/absent: drop silently, the agent-side cap cleans itself up
	}
	select {
	case f.ch <- string(data):
	default:
		// backpressure drop: blocking would starve the agent message read loop, the 256-line buffer suffices for personal use
	}
}

// HandleLogsFollowClose server.go proxy_close dispatch entry: termination reason turned into an eof frame
func (s *Server) HandleLogsFollowClose(proxyID, reason string) {
	followID := strings.TrimPrefix(proxyID, logsFollowProxyPrefix)
	f := removeLogsFollower(followID)
	if f == nil {
		return
	}
	f.once.Do(func() {
		select {
		case f.done <- reason:
		default:
		}
	})
}

// handleAgentLogsFollow POST /api/agents/{id}/logs/follow (F4/F5/F6)
func (s *Server) handleAgentLogsFollow(w http.ResponseWriter, r *http.Request, agentID string) {
	var payload logsQueryPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}
	// Validation uses exactly the same rules as query (F6); since_minutes is meaningless for following and is ignored
	if err := validateLogsQuery(&payload); err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	followID := protocol.GenerateIDWithPrefix("logf")
	f, ok := registerLogsFollower(followID, agentID)
	if !ok {
		s.handleError(w, r, http.StatusTooManyRequests, "too many active log follows")
		return
	}

	stopAgent := func() {
		_, _ = s.CallAgent(agentID, "logs.follow.stop", map[string]interface{}{"followId": followID})
	}

	resp, err := s.CallAgent(agentID, "logs.follow.start", map[string]interface{}{
		"followId": followID,
		"type":     payload.Type,
		"source":   payload.Source,
		"tail":     payload.Tail,
		"grep":     payload.Grep,
	})
	if err == nil {
		var rpcResp protocol.RPCResponsePayload
		rpcResp, err = protocol.DecodeRPCResponse(resp)
		if err == nil && rpcResp.Status == "error" {
			msg := rpcResp.Error
			if msg == "" {
				msg = "agent rejected the follow"
			}
			err = &agentFollowError{msg}
		}
	}
	if err != nil {
		removeLogsFollower(followID)
		if _, isFollowErr := err.(*agentFollowError); isFollowErr {
			s.handleError(w, r, http.StatusBadGateway, err.Error())
		} else {
			s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		}
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		removeLogsFollower(followID)
		stopAgent()
		s.handleError(w, r, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	defer func() {
		// client disconnect or eof finish: make sure the agent-side process is stopped and the tables are cleaned
		if removeLogsFollower(followID) != nil {
			stopAgent()
		}
	}()

	enc := json.NewEncoder(w)
	writeFrame := func(frame map[string]interface{}) bool {
		if err := enc.Encode(frame); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	for {
		select {
		case line := <-f.ch:
			if !writeFrame(map[string]interface{}{"data": line}) {
				return
			}
		case reason := <-f.done:
			// drain already-buffered data frames before finishing: backfill lines and the exit close may become
			// ready together (select picks done at random), not draining would lose the tail data
			for {
				select {
				case line := <-f.ch:
					if !writeFrame(map[string]interface{}{"data": line}) {
						return
					}
				default:
					_ = writeFrame(map[string]interface{}{"eof": true, "reason": reason})
					return
				}
			}
		case <-r.Context().Done():
			return // defer sends follow.stop
		}
	}
}

// agentFollowError the agent refused the follow (distinct from unreachable; the original error message is passed through)
type agentFollowError struct{ msg string }

func (e *agentFollowError) Error() string { return e.msg }

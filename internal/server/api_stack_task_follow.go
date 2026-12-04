package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"github.com/cuihairu/cockpit/internal/protocol"
)

// Streaming push of deployment task logs (stack-deploy-design.md P2 ②, same architecture as logs-design.md F4):
//
//	POST /api/stacks/agents/{id}/tasks/{taskId}/follow   NDJSON streaming response
//
// The data-plane agent pushes log increments via proxy_data (proxyId="stacktask:<followId>"),
// written here into the HTTP stream; the task's terminal state is turned into an eof frame via proxy_close (reason=terminal state).
// Client disconnects are sensed via r.Context().Done(), which then sends stack.task.follow.stop.
// Browsing-type requests are not audited (same as the log-tailing discipline F8).

const (
	// stackTaskFollowMaxGlobal / stackTaskFollowMaxPerAgent server-side quotas
	stackTaskFollowMaxGlobal   = 8
	stackTaskFollowMaxPerAgent = 4
	stackTaskFollowChanBuffer  = 256 // frame buffer: drop frames when full (never blocks the agent WS read loop)
	stackTaskFollowProxyPrefix = "stacktask:"
)

// stackTaskFollower one in-progress task log stream (same registry pattern as logsFollower)
type stackTaskFollower struct {
	agentID string
	ch      chan string // log increments pushed by the agent
	done    chan string // termination reason (terminal state or stopped, buffered 1)
	once    sync.Once
}

var (
	stackTaskFollowersMu     sync.Mutex
	stackTaskFollowers       = map[string]*stackTaskFollower{}
	stackTaskFollowsPerAgent = map[string]int{}
)

// registerStackTaskFollower limit check + registration (must happen before the CallAgent follow,
// otherwise after start returns the agent's backfill snapshot can arrive before registration and frames are lost)
func registerStackTaskFollower(followID, agentID string) (*stackTaskFollower, bool) {
	stackTaskFollowersMu.Lock()
	defer stackTaskFollowersMu.Unlock()
	if len(stackTaskFollowers) >= stackTaskFollowMaxGlobal ||
		stackTaskFollowsPerAgent[agentID] >= stackTaskFollowMaxPerAgent {
		return nil, false
	}
	f := &stackTaskFollower{
		agentID: agentID,
		ch:      make(chan string, stackTaskFollowChanBuffer),
		done:    make(chan string, 1),
	}
	stackTaskFollowers[followID] = f
	stackTaskFollowsPerAgent[agentID]++
	return f, true
}

// removeStackTaskFollower unregisters and returns the follower (nil if absent, idempotent)
func removeStackTaskFollower(followID string) *stackTaskFollower {
	stackTaskFollowersMu.Lock()
	defer stackTaskFollowersMu.Unlock()
	f := stackTaskFollowers[followID]
	if f != nil {
		delete(stackTaskFollowers, followID)
		stackTaskFollowsPerAgent[f.agentID]--
		if stackTaskFollowsPerAgent[f.agentID] <= 0 {
			delete(stackTaskFollowsPerAgent, f.agentID)
		}
	}
	return f
}

// HandleStackTaskFollowData server.go proxy_data dispatch entry (proxyId="stacktask:<id>")
func (s *Server) HandleStackTaskFollowData(proxyID string, data []byte) {
	followID := strings.TrimPrefix(proxyID, stackTaskFollowProxyPrefix)
	stackTaskFollowersMu.Lock()
	f := stackTaskFollowers[followID]
	stackTaskFollowersMu.Unlock()
	if f == nil {
		return // stream already broken/absent: drop silently, the agent-side cap will wrap up on its own
	}
	select {
	case f.ch <- string(data):
	default:
		// drop on backpressure: blocking would stall the agent message read loop; 256 frames of buffer suffice for single-user scenarios
	}
}

// HandleStackTaskFollowClose server.go proxy_close dispatch entry: termination reason becomes an eof frame
func (s *Server) HandleStackTaskFollowClose(proxyID, reason string) {
	followID := strings.TrimPrefix(proxyID, stackTaskFollowProxyPrefix)
	f := removeStackTaskFollower(followID)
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

// handleStackTaskFollow POST /api/stacks/agents/{agentId}/tasks/{taskId}/follow
func (s *Server) handleStackTaskFollow(w http.ResponseWriter, r *http.Request, agentID, taskID string) {
	followID := protocol.GenerateIDWithPrefix("stackf")
	f, ok := registerStackTaskFollower(followID, agentID)
	if !ok {
		s.handleError(w, r, http.StatusTooManyRequests, "too many active task follows")
		return
	}

	// stop is fire-and-forget: wrap-up paths (client disconnect/write failure/streaming unsupported) must not wait for the
	// agent's reply — without a reply the CallAgent 30s timeout would hold up the handler's return
	stopAgent := func() {
		go func() {
			_, _ = s.CallAgent(agentID, "stack.task.follow.stop", map[string]interface{}{"followId": followID})
		}()
	}

	resp, err := s.CallAgent(agentID, "stack.task.follow", map[string]interface{}{
		"taskId":   taskID,
		"followId": followID,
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
		removeStackTaskFollower(followID)
		if _, isFollowErr := err.(*agentFollowError); isFollowErr {
			// agent-side rejection: task-not-found maps to 404, everything else passes through
			if strings.Contains(err.Error(), "not found") {
				s.handleError(w, r, http.StatusNotFound, err.Error())
			} else {
				s.handleError(w, r, http.StatusBadGateway, err.Error())
			}
		} else {
			s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		}
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		removeStackTaskFollower(followID)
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
		// client disconnect or eof wrap-up: make sure the agent-side session is stopped and the table cleared
		if removeStackTaskFollower(followID) != nil {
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
		case chunk := <-f.ch:
			if !writeFrame(map[string]interface{}{"data": chunk}) {
				return
			}
		case reason := <-f.done:
			// drain buffered data frames before wrapping up: the backfill snapshot and the terminal-state close may
			// become ready simultaneously (select picks done at random); without draining, tail logs are lost
			for {
				select {
				case chunk := <-f.ch:
					if !writeFrame(map[string]interface{}{"data": chunk}) {
						return
					}
				default:
					_ = writeFrame(map[string]interface{}{"eof": true, "reason": reason})
					return
				}
			}
		case <-r.Context().Done():
			return // defer sends the follow.stop
		}
	}
}

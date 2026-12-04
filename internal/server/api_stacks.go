package server

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Compose Stack API: REST facade forwarding Agent RPC (design in docs/guide/stack-deploy-design.md).
//
//	GET    /api/stacks                                     aggregate stack list across all agents (including offline cache)
//	GET    /api/stacks/agents/{agentId}                    single agent's stack list
//	GET    /api/stacks/agents/{agentId}/{name}             stack status detail
//	GET    /api/stacks/agents/{agentId}/{name}/compose     read compose/.env
//	PUT    /api/stacks/agents/{agentId}/{name}/compose     save compose/.env (validated agent-side first)
//	POST   /api/stacks/agents/{agentId}/{name}/up|down     deploy/stop (returns taskId, async)
//	GET    /api/stacks/agents/{agentId}/{name}/logs        compose logs
//	GET    /api/stacks/agents/{agentId}/tasks/{taskId}     task status polling
//	DELETE /api/stacks/agents/{agentId}/{name}             delete stack (async: down first, then remove the directory)
const stacksAPIPrefix = "/api/stacks/"

// stackTasksSegment reserved route segment: the stack name regex does not match it, but parsing must still check it before {name}
const (
	stackTasksSegment      = "tasks"
	stackTaskFollowSegment = "follow" // POST /tasks/{taskId}/follow (P2 ② streaming logs)
)

// stackGitSegment git reserved route segment (P2 ① Git-to-deploy): "git" itself satisfies
// the stack name regex, likewise it must be checked before {name}.
//
//	GET  /api/stacks/agents/{agentId}/git          stacks repo connection status + drift
//	POST /api/stacks/agents/{agentId}/git/pull     pull remote (first time = onboarding, body may carry remote/branch)
const stackGitSegment = "git"

// stackAggregateTimeout overall wait budget for the aggregate view (per-agent CallAgent internal timeout 30s)
const stackAggregateTimeout = 10 * time.Second

func (s *Server) registerStacksAPI(mux *http.ServeMux) {
	mux.HandleFunc(stacksAPIPrefix, func(w http.ResponseWriter, r *http.Request) {
		s.authService().Middleware(s.handleStacks)(w, r)
	})
	// webhook: the forge callback has no login session, the exact route is registered separately (ServeMux
	// longest match wins, ahead of the /api/stacks/ auth prefix), the token is the credential (P2 ②)
	mux.HandleFunc("POST /api/stacks/webhook", s.handleStackWebhook)
}

func (s *Server) handleStacks(w http.ResponseWriter, r *http.Request) {
	segments := splitStacksPath(r.URL.Path)
	if len(segments) == 0 {
		if r.Method == http.MethodGet {
			s.handleStacksAll(w, r)
			return
		}
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if segments[0] != "agents" || len(segments) < 2 {
		s.handleError(w, r, http.StatusBadRequest, "expected /api/stacks/agents/{agentId}/...")
		return
	}

	agentID, err := pathSegment(segments[1])
	if err != nil || agentID == "" {
		s.handleError(w, r, http.StatusBadRequest, "invalid agent id")
		return
	}

	// /api/stacks/agents/{agentId}
	if len(segments) == 2 {
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleAgentStacks(w, r, agentID)
		return
	}

	// /api/stacks/agents/{agentId}/tasks/{taskId}[/follow]
	if segments[2] == stackTasksSegment && (len(segments) == 4 ||
		(len(segments) == 5 && segments[4] == stackTaskFollowSegment)) {
		if len(segments) == 5 {
			// streaming push of deploy logs (P2 ②): NDJSON, replacing polling while the task runs
			if r.Method != http.MethodPost {
				s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			taskID, err := pathSegment(segments[3])
			if err != nil || taskID == "" {
				s.handleError(w, r, http.StatusBadRequest, "invalid task id")
				return
			}
			s.handleStackTaskFollow(w, r, agentID, taskID)
			return
		}
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		taskID, err := pathSegment(segments[3])
		if err != nil || taskID == "" {
			s.handleError(w, r, http.StatusBadRequest, "invalid task id")
			return
		}
		s.handleStackTask(w, r, agentID, taskID)
		return
	}

	// /api/stacks/agents/{agentId}/git[/pull] (stacks root-directory level, unrelated to a single stack)
	if segments[2] == stackGitSegment {
		switch {
		case len(segments) == 3 && r.Method == http.MethodGet:
			s.handleStackRPC(w, r, agentID, "stack.git.status", map[string]interface{}{}, "")
		case len(segments) == 4 && segments[3] == "pull" && r.Method == http.MethodPost:
			params, err := requestParams(r)
			if err != nil {
				s.handleError(w, r, http.StatusBadRequest, err.Error())
				return
			}
			s.handleStackRPC(w, r, agentID, "stack.git.pull", params, audit.ActionStackGitPull)
		default:
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	name, err := pathSegment(segments[2])
	if err != nil || name == "" {
		s.handleError(w, r, http.StatusBadRequest, "invalid stack name")
		return
	}

	if len(segments) == 3 {
		switch r.Method {
		case http.MethodGet:
			s.handleStackRPC(w, r, agentID, "stack.status", map[string]interface{}{"name": name}, "")
		case http.MethodDelete:
			s.handleStackRPC(w, r, agentID, "stack.remove", map[string]interface{}{"name": name}, audit.ActionStackRemove)
		default:
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	if len(segments) != 4 {
		s.handleError(w, r, http.StatusBadRequest, "unsupported stacks route")
		return
	}

	switch segments[3] {
	case "compose":
		if r.Method == http.MethodGet {
			s.handleStackRPC(w, r, agentID, "stack.file.get", map[string]interface{}{"name": name}, "")
		} else if r.Method == http.MethodPut {
			params, err := requestParams(r)
			if err != nil {
				s.handleError(w, r, http.StatusBadRequest, err.Error())
				return
			}
			params["name"] = name
			// records stack_update; when the agent returns created=true, auditStackAction upgrades it to stack_create
			s.handleStackRPC(w, r, agentID, "stack.file.save", params, audit.ActionStackUpdate)
		} else {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "up":
		if r.Method == http.MethodPost {
			s.handleStackRPC(w, r, agentID, "stack.up", map[string]interface{}{"name": name}, audit.ActionStackUp)
		} else {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "down":
		if r.Method == http.MethodPost {
			s.handleStackRPC(w, r, agentID, "stack.down", map[string]interface{}{"name": name}, audit.ActionStackDown)
		} else {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "restart":
		if r.Method == http.MethodPost {
			s.handleStackRPC(w, r, agentID, "stack.restart", map[string]interface{}{"name": name}, audit.ActionStackRestart)
		} else {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "pull":
		if r.Method == http.MethodPost {
			s.handleStackRPC(w, r, agentID, "stack.pull", map[string]interface{}{"name": name}, audit.ActionStackPull)
		} else {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "history":
		if r.Method == http.MethodGet {
			s.handleStackHistory(w, r, agentID, name)
		} else {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "logs":
		if r.Method == http.MethodGet {
			params := map[string]interface{}{"name": name}
			setQueryString(params, r, "service")
			setQueryString(params, r, "tail")
			s.handleStackRPC(w, r, agentID, "stack.logs", params, "")
		} else {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	default:
		s.handleError(w, r, http.StatusBadRequest, "unsupported stack action")
	}
}

// requireStackAgent checks that the agent exists and has the docker capability
func (s *Server) requireStackAgent(agentID string) bool {
	agent, ok := s.registry.Get(agentID)
	if !ok {
		return false
	}
	return agent.HasCapability("docker-api") || agent.HasCapability("docker")
}

// handleStackRPC forwards the RPC and maps error codes by stack semantics;
// records an audit when auditAction is non-empty (.env content and deploy output do not go into the audit).
func (s *Server) handleStackRPC(w http.ResponseWriter, r *http.Request, agentID, method string, params map[string]interface{}, auditAction string) {
	if !s.requireStackAgent(agentID) {
		s.handleError(w, r, http.StatusNotFound, "Agent not found or docker capability not available")
		return
	}

	resp, err := s.CallAgent(agentID, method, params)
	if err != nil {
		status := http.StatusBadGateway
		if err == ErrAgentNotFound {
			status = http.StatusNotFound
		} else if strings.Contains(err.Error(), "busy") {
			status = http.StatusConflict
		} else if strings.Contains(err.Error(), "conflict") {
			// git pull refused to merge over local changes/divergence (--ff-only); the frontend treats the 409 as a cue to resolve drift first
			status = http.StatusConflict
		} else if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		} else if strings.Contains(err.Error(), "timeout") {
			status = http.StatusGatewayTimeout
		}
		s.handleError(w, r, status, err.Error())
		return
	}

	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "Invalid agent response")
		return
	}
	if rpcResp.Status == "error" {
		status := http.StatusBadGateway
		if strings.Contains(rpcResp.Error, "busy") {
			status = http.StatusConflict
		} else if strings.Contains(rpcResp.Error, "conflict") {
			status = http.StatusConflict
		} else if strings.Contains(rpcResp.Error, "not found") {
			status = http.StatusNotFound
		}
		s.handleError(w, r, status, rpcResp.Error)
		return
	}

	if auditAction != "" {
		s.auditStackAction(r, auditAction, agentID, stackString(params, "name"), rpcResp.Data)
		// after a launch-type action gets a taskId, record deployment history and track the terminal state in the background
		if data, ok := rpcResp.Data.(map[string]interface{}); ok {
			if taskID := stackString(data, "taskId"); taskID != "" {
				s.startStackDeployment(agentID, stackString(params, "name"), auditAction, taskID)
			}
		}
	}
	s.writeJSON(w, http.StatusOK, rpcResp.Data)
}

// stackTrackingActions launch-type actions that spawn async tasks (deployment history must be recorded)
var stackTrackingActions = map[string]string{
	audit.ActionStackUp:      "up",
	audit.ActionStackDown:    "down",
	audit.ActionStackRestart: "restart",
	audit.ActionStackPull:    "pull",
	audit.ActionStackRemove:  "remove",
	// up tasks triggered by the webhook (P2 ②): history record action is the same as up, the source is visible in audit
	audit.ActionStackWebhookDeploy: "up",
}

// stackTaskTrackInterval polling interval for background tracking of a task's terminal state;
// stackTaskTrackTimeout tracking timeout: past it the task is marked failed (prevents a goroutine polling forever).
// Package-level vars only so tests can inject; the defaults are the production values.
var (
	stackTaskTrackInterval = 2 * time.Second
	stackTaskTrackTimeout  = 15 * time.Minute
)

// startStackDeployment writes the running history record and starts background terminal-state tracking
func (s *Server) startStackDeployment(agentID, stackName, auditAction, taskID string) {
	action, ok := stackTrackingActions[auditAction]
	if !ok || stackName == "" {
		return
	}
	rec := &storage.StackDeployment{
		AgentID:   agentID,
		StackName: stackName,
		Action:    action,
		Status:    "running",
		TaskID:    taskID,
		StartedAt: time.Now().Unix(),
	}
	if err := s.db.CreateStackDeployment(rec); err != nil {
		fmt.Printf("create stack deployment %s/%s: %v\n", agentID, stackName, err)
		return
	}
	s.goBg(func() { s.trackStackTask(agentID, taskID, rec.ID) })
}

// trackStackTask polls the agent task status until terminal state/timeout/server shutdown, then backfills the history.
// Agent offline (ErrAgentNotFound) does not terminate: after reconnecting it can still get the real terminal state.
func (s *Server) trackStackTask(agentID, taskID string, recID uint) {
	deadline := time.Now().Add(stackTaskTrackTimeout)
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(stackTaskTrackInterval):
		}

		status, finishedAt, done := s.pollStackTask(agentID, taskID)
		if !done {
			if time.Now().After(deadline) {
				status, finishedAt = "failed", time.Now().Unix()
				done = true
			} else {
				continue
			}
		}
		if err := s.db.FinishStackDeployment(taskID, status, finishedAt); err != nil {
			fmt.Printf("finish stack deployment %s (rec %d): %v\n", taskID, recID, err)
		}
		return
	}
}

// pollStackTask queries the task status once, returning (status, finishedAt, whether terminal).
// unknown task (agent restart lost the task state) is treated as a failed terminal state.
func (s *Server) pollStackTask(agentID, taskID string) (string, int64, bool) {
	resp, err := s.CallAgent(agentID, "stack.task.get", map[string]interface{}{"taskId": taskID})
	if err == ErrAgentNotFound {
		// agent offline: task state unknown, stay running and wait for reconnection
		return "", 0, false
	}
	if err != nil {
		return "", 0, false
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		return "", 0, false
	}
	if rpcResp.Status == "error" {
		if strings.Contains(rpcResp.Error, "not found") {
			return "failed", time.Now().Unix(), true
		}
		return "", 0, false
	}
	data, ok := rpcResp.Data.(map[string]interface{})
	if !ok {
		return "", 0, false
	}
	switch stackString(data, "status") {
	case "success":
		return "success", stackInt64(data, "finishedAt"), true
	case "failed":
		return "failed", stackInt64(data, "finishedAt"), true
	}
	return "", 0, false
}

func stackInt64(m map[string]interface{}, key string) int64 {
	v, _ := m[key].(float64)
	return int64(v)
}

// handleStackHistory deployment history (recorded server-side, queryable even when the agent is offline)
func (s *Server) handleStackHistory(w http.ResponseWriter, r *http.Request, agentID, name string) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.db.ListStackDeployments(agentID, name, limit)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "query stack history: "+err.Error())
		return
	}
	// gorm Find on an empty table always returns a non-nil empty slice, no fallback needed
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"deployments": list})
}

// auditStackAction records a stack audit event
func (s *Server) auditStackAction(r *http.Request, action, agentID, name string, data interface{}) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	details := map[string]interface{}{"agentId": agentID}
	// distinguish create/update events when the save result carries the created flag
	if m, ok := data.(map[string]interface{}); ok {
		if v, ok := m["created"].(bool); ok && v && action == audit.ActionStackUpdate {
			action = audit.ActionStackCreate
		}
	}
	details["result"] = data
	// repo-level actions like git pull have no stack name; the resource records the agentID itself
	resource := agentID
	if name != "" {
		resource = agentID + "/" + name
	}
	s.audit.LogResource(username, action, audit.ResourceStack, resource, details, s.getClientIP(r), r.UserAgent())
}

func stackString(params map[string]interface{}, key string) string {
	v, _ := params[key].(string)
	return v
}

// handleStackTask task polling (read-only, not audited)
func (s *Server) handleStackTask(w http.ResponseWriter, r *http.Request, agentID, taskID string) {
	s.handleStackRPC(w, r, agentID, "stack.task.get", map[string]interface{}{"taskId": taskID}, "")
}

// ============ aggregate view ============

// stackView aggregate view entry (agent list passed through as-is + server-side metadata)
type stackView struct {
	AgentID        string                   `json:"agentId"`
	AgentName      string                   `json:"agentName"`
	Name           string                   `json:"name"`
	Running        int                      `json:"running"`
	Total          int                      `json:"total"`
	LastAction     string                   `json:"lastAction"`
	LastStatus     string                   `json:"lastStatus"`
	LastDeployedAt int64                    `json:"lastDeployedAt"`
	Online         bool                     `json:"online"`
	Services       []map[string]interface{} `json:"services,omitempty"`
}

// handleAgentStacks single agent's stack list (also refreshes that agent's cache)
func (s *Server) handleAgentStacks(w http.ResponseWriter, r *http.Request, agentID string) {
	if !s.requireStackAgent(agentID) {
		s.handleError(w, r, http.StatusNotFound, "Agent not found or docker capability not available")
		return
	}
	agent, _ := s.registry.Get(agentID)

	resp, err := s.CallAgent(agentID, "stack.list", map[string]interface{}{})
	if err != nil {
		status := http.StatusBadGateway
		if err == ErrAgentNotFound {
			status = http.StatusNotFound
		} else if strings.Contains(err.Error(), "timeout") {
			status = http.StatusGatewayTimeout
		}
		s.handleError(w, r, status, err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "Invalid agent response")
		return
	}
	// when the agent reports an explicit error (e.g. stacks directory unreadable), pass the reason through instead of a generic message;
	// when list fails the self-check info is still fetched — the dirError of directory-type failures rides along with info in the error body
	// (the error field stays as-is; clients that only read error are unaffected)
	if rpcResp.Status != "success" {
		s.writeJSON(w, http.StatusBadGateway, map[string]interface{}{
			"error": rpcResp.Error,
			"info":  s.fetchStackInfo(agentID),
		})
		return
	}

	items, _ := rpcResp.Data.([]interface{})
	views := make([]stackView, 0, len(items))
	keepStacks := make(map[string]bool)
	for _, raw := range items {
		item, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		views = append(views, s.stackViewFromItem(agent, item, true))
		s.cacheStack(agent.ID, item)
		keepStacks[mapString(item, "name")] = true
	}
	s.pruneStackServices(agent.ID, keepStacks)
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"stacks": views,
		"info":   s.fetchStackInfo(agentID),
	})
}

// fetchStackInfo fetches the agent-side self-check info (directory writability/compose version); returns nil on failure
func (s *Server) fetchStackInfo(agentID string) map[string]interface{} {
	resp, err := s.CallAgent(agentID, "stack.info", map[string]interface{}{})
	if err != nil {
		return nil
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil || rpcResp.Status != "success" {
		return nil
	}
	if m, ok := rpcResp.Data.(map[string]interface{}); ok {
		return m
	}
	return nil
}

// handleStacksAll aggregates the stack lists of all agents with the docker capability;
// agents whose fetch fails fall back to the database cache (shown gray with online=false).
func (s *Server) handleStacksAll(w http.ResponseWriter, r *http.Request) {
	agents := make([]*Agent, 0)
	for _, ag := range s.registry.List() {
		if ag.HasCapability("docker-api") || ag.HasCapability("docker") {
			agents = append(agents, ag)
		}
	}

	type fetchResult struct {
		agent *Agent
		items []map[string]interface{}
		info  map[string]interface{}
	}
	results := make(chan fetchResult, len(agents))
	var wg sync.WaitGroup
	for _, ag := range agents {
		wg.Add(1)
		go func(ag *Agent) {
			defer wg.Done()
			resp, err := s.CallAgent(ag.ID, "stack.list", map[string]interface{}{})
			if err != nil {
				results <- fetchResult{agent: ag}
				return
			}
			rpcResp, err := protocol.DecodeRPCResponse(resp)
			if err != nil || rpcResp.Status != "success" {
				// when list fails the self-check info is still fetched: directory-type failures (dirError) must reach the list page's directory alert,
				// and with the agent offline fetchStackInfo naturally returns nil (no self-check to fetch)
				results <- fetchResult{agent: ag, info: s.fetchStackInfo(ag.ID)}
				return
			}
			items := make([]map[string]interface{}, 0)
			if list, ok := rpcResp.Data.([]interface{}); ok {
				for _, raw := range list {
					if item, ok := raw.(map[string]interface{}); ok {
						items = append(items, item)
					}
				}
			}
			results <- fetchResult{agent: ag, items: items, info: s.fetchStackInfo(ag.ID)}
		}(ag)
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	views := make([]stackView, 0)
	agentInfo := make(map[string]interface{})
	onlineAgents := make(map[string]bool)
	stackKeep := make(map[string]map[string]bool)
	deadline := time.After(stackAggregateTimeout)
loop:
	for {
		select {
		case res, ok := <-results:
			if !ok {
				break loop
			}
			onlineAgents[res.agent.ID] = true
			if res.info != nil {
				agentInfo[res.agent.ID] = res.info
			}
			if res.items != nil {
				// reconcile only when the list succeeded (items nil = agent probe failed, its ledger rows stay untouched)
				keep := make(map[string]bool)
				for _, item := range res.items {
					keep[mapString(item, "name")] = true
				}
				stackKeep[res.agent.ID] = keep
			}
			for _, item := range res.items {
				views = append(views, s.stackViewFromItem(res.agent, item, true))
				s.cacheStack(res.agent.ID, item)
			}
		case <-deadline:
			break loop
		}
	}
	for agentID, keep := range stackKeep {
		s.pruneStackServices(agentID, keep)
	}

	// offline/failed agents are filled in from cache as gray state
	cached, err := s.db.ListStacks()
	if err == nil {
		for _, st := range cached {
			if onlineAgents[st.AgentID] {
				continue
			}
			views = append(views, stackView{
				AgentID:        st.AgentID,
				AgentName:      s.stackAgentName(st.AgentID),
				Name:           st.Name,
				Running:        st.Running,
				Total:          st.Total,
				LastAction:     st.LastAction,
				LastStatus:     st.LastStatus,
				LastDeployedAt: st.LastDeployedAt,
				Online:         false,
			})
		}
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"stacks":    views,
		"agentInfo": agentInfo,
	})
}

// stackViewFromItem converts an agent's stack.list entry into an aggregate view
func (s *Server) stackViewFromItem(agent *Agent, item map[string]interface{}, online bool) stackView {
	view := stackView{
		AgentID:        agent.ID,
		AgentName:      agent.Hostname,
		Name:           mapString(item, "name"),
		Running:        mapInt(item, "running"),
		Total:          mapInt(item, "total"),
		LastAction:     mapString(item, "lastAction"),
		LastStatus:     mapString(item, "lastStatus"),
		LastDeployedAt: mapInt64(item, "lastDeployedAt"),
		Online:         online,
	}
	if services, ok := item["services"].([]interface{}); ok {
		view.Services = make([]map[string]interface{}, 0, len(services))
		for _, svc := range services {
			if m, ok := svc.(map[string]interface{}); ok {
				view.Services = append(view.Services, m)
			}
		}
	}
	return view
}

// cacheStack writes the agent-reported stack entry into the cache table and syncs its port ledger rows
func (s *Server) cacheStack(agentID string, item map[string]interface{}) {
	err := s.db.UpsertStack(&storage.Stack{
		AgentID:        agentID,
		Name:           mapString(item, "name"),
		Running:        mapInt(item, "running"),
		Total:          mapInt(item, "total"),
		LastAction:     mapString(item, "lastAction"),
		LastStatus:     mapString(item, "lastStatus"),
		LastDeployedAt: mapInt64(item, "lastDeployedAt"),
	})
	if err != nil {
		fmt.Printf("cache stack %s/%s: %v\n", agentID, mapString(item, "name"), err)
	}
	s.syncStackServices(agentID, mapString(item, "name"), item)
}

// ============ inventory linkage (P2 ③, stack-deploy-design.md) ============

// stackCMDBSourceLabel the labels.source value of stack-sourced ledger rows (the reconciliation criterion,
// same as the dns- precedent); rows declared by inventory or registered manually do not carry this label and are never touched by reconciliation
const stackCMDBSourceLabel = "stack"

// syncStackServices syncs a stack's published ports into CMDB Service ledger rows: the container
// ports the agent reports are the source of truth, and probes run on schedule against the ledger rows (Type=tcp → CheckTCP,
// zero changes on the probe side). Only tcp is accepted (probe implements TCP/HTTP probing only); the host is the agent
// IP, and a missing IP means no row is created — there is no probing target. Deterministic IDs (same as the dns- precedent) let a vanished
// port be located and deleted without a reverse lookup. The linkage is best-effort: failures only log and do not affect the stack cache.
func (s *Server) syncStackServices(agentID, stackName string, item map[string]interface{}) {
	host := s.stackAgentIP(agentID)
	if host == "" {
		return
	}
	expected := make(map[string]bool)
	if services, ok := item["services"].([]interface{}); ok {
		for _, raw := range services {
			svc, ok := raw.(map[string]interface{})
			if !ok {
				continue
			}
			ports, ok := svc["ports"].([]interface{})
			if !ok {
				continue
			}
			for _, rawPort := range ports {
				pm, ok := rawPort.(map[string]interface{})
				if !ok {
					continue
				}
				hostPort := mapInt(pm, "hostPort")
				if mapString(pm, "proto") != "tcp" || hostPort <= 0 {
					continue // unpublished/non-tcp ports are unreachable by probes, no row created
				}
				agentIDCopy := agentID
				id := fmt.Sprintf("stackport-%s-%s-%d-tcp", agentID, stackName, hostPort)
				expected[id] = true
				if err := s.db.UpsertServiceTarget(&storage.Service{
					ID:      id,
					Name:    fmt.Sprintf("%s-%d", stackName, hostPort),
					AgentID: &agentIDCopy,
					Type:    "tcp",
					URL:     fmt.Sprintf("tcp://%s:%d", host, hostPort),
					Labels: map[string]string{
						"source":   stackCMDBSourceLabel,
						"agent_id": agentID,
						"stack":    stackName,
					},
				}); err != nil {
					log.Printf("stack service sync %s: %v", id, err)
				}
			}
		}
	}
	// port reconciliation: among this stack's source=stack rows, delete any not in this round's set
	// (after a port goes offline / container rebuild changes ports, orphan rows are no longer probed in vain)
	existing, err := s.db.ListServices()
	if err != nil {
		log.Printf("stack service sync %s/%s: %v", agentID, stackName, err)
		return
	}
	for _, svc := range existing {
		l := svc.Labels
		if l["source"] != stackCMDBSourceLabel || l["agent_id"] != agentID || l["stack"] != stackName {
			continue
		}
		if expected[svc.ID] {
			continue
		}
		// delete failures are neither logged nor repaired: reconciliation self-heals and retries on every list sync
		_ = s.db.DeleteService(svc.ID)
	}
}

// pruneStackServices clears ledger rows for stacks of this agent that have disappeared (full-list reconciliation:
// agent online and list succeeded but a stack is no longer reported → its row goes offline with it). Only called after
// a full-list success; agent probe failure/offline skips reconciliation (unreachable ≠ deleted).
func (s *Server) pruneStackServices(agentID string, keep map[string]bool) {
	existing, err := s.db.ListServices()
	if err != nil {
		log.Printf("stack service prune %s: %v", agentID, err)
		return
	}
	for _, svc := range existing {
		l := svc.Labels
		if l["source"] != stackCMDBSourceLabel || l["agent_id"] != agentID || keep[l["stack"]] {
			continue
		}
		// delete failures are neither logged nor repaired: reconciliation self-heals and retries on every list sync
		_ = s.db.DeleteService(svc.ID)
	}
}

// stackAgentIP probing target host for ledger rows: registry first, falls back to the DB record when offline
func (s *Server) stackAgentIP(agentID string) string {
	if agent, ok := s.registry.Get(agentID); ok {
		return agent.IP
	}
	if st, err := s.db.GetAgent(agentID); err == nil {
		return st.IP
	}
	return ""
}

// stackAgentName fills the agent hostname into cache entries (registry may miss it when the agent is offline)
func (s *Server) stackAgentName(agentID string) string {
	if agent, ok := s.registry.Get(agentID); ok {
		return agent.Hostname
	}
	if st, err := s.db.GetAgent(agentID); err == nil {
		return st.Hostname
	}
	return agentID
}

// splitStacksPath splits the path after /api/stacks/ by "/".
// Also handles the trailing-slash-less /api/stacks (ServeMux redirects it with 301, but direct calls can still parse).
func splitStacksPath(path string) []string {
	rest := strings.TrimPrefix(path, stacksAPIPrefix)
	if rest == path {
		rest = strings.TrimPrefix(path, "/api/stacks")
	}
	trimmed := strings.Trim(rest, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

func mapString(m map[string]interface{}, key string) string {
	v, _ := m[key].(string)
	return v
}

func mapInt(m map[string]interface{}, key string) int {
	if v, ok := m[key].(float64); ok {
		return int(v)
	}
	return 0
}

func mapInt64(m map[string]interface{}, key string) int64 {
	if v, ok := m[key].(float64); ok {
		return int64(v)
	}
	return 0
}

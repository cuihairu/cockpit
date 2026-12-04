package server

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// stacks webhook triggers deployment (stack-deploy-design.md P2 ②):
//
//	POST /api/stacks/webhook   header X-Cockpit-Token == configured stacks.webhook_token
//
// Called back by the forge after a git repo push, cannot go through the logged-in session — an independent exact route
// (registered before the /api/stacks/ auth prefix; ServeMux longest match wins). Empty token = endpoint closed
// (off by default, explicitly configured to enable, same red-line convention as notification). The webhook only triggers
// "pull from the already-connected origin + deploy changed stacks" and does not accept a remote parameter (never redirects origin).
// body is optional {"agentId":"...","branch":"..."}: targets a single agent; by default it fans out to all online
// agents (an agent not connected to the repo gets an RPC remote required error → failure only lands in logs).
// Execution is async: the response returns the acceptance result; deployment results are seen in deployment history and audit (username=webhook).

// handleStackWebhook webhook entry point (no auth middleware, the token is the credential)
func (s *Server) handleStackWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	token := ""
	if s.cfg != nil && s.cfg.Stacks != nil {
		token = s.cfg.Stacks.WebhookToken
	}
	if token == "" {
		s.handleError(w, r, http.StatusNotFound, "stack webhook disabled")
		return
	}
	got := r.Header.Get("X-Cockpit-Token")
	if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
		fmt.Printf("stack webhook rejected: bad token from %s\n", s.getClientIP(r))
		s.handleError(w, r, http.StatusUnauthorized, "invalid token")
		return
	}

	// body is optional: empty body = full fan-out + current branch
	params := map[string]interface{}{}
	if r.Body != nil {
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body != nil {
			params = body
		}
	}
	// remote is never accepted: origin is determined by the agent-side .git/config;
	// the webhook does not redirect the pull source (guards against injected content rewriting the deploy source)
	delete(params, "remote")

	rpcParams := map[string]interface{}{}
	if b := stackString(params, "branch"); b != "" {
		rpcParams["branch"] = b
	}

	var targets []string
	if agentID := stackString(params, "agentId"); agentID != "" {
		if _, ok := s.registry.Get(agentID); !ok {
			s.handleError(w, r, http.StatusNotFound, "Agent not found")
			return
		}
		targets = []string{agentID}
	} else {
		for _, a := range s.registry.List() {
			if a.IsOnline(s.registry.timeouts.Heartbeat) {
				targets = append(targets, a.ID)
			}
		}
	}

	triggered := make([]string, 0, len(targets))
	for _, agentID := range targets {
		triggered = append(triggered, agentID)
		s.goBg(func() { s.runStackWebhookDeploy(agentID, rpcParams) })
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"triggered": triggered})
}

// runStackWebhookDeploy async pull+deploy for a single agent: results land in audit and deployment history
func (s *Server) runStackWebhookDeploy(agentID string, params map[string]interface{}) {
	resp, err := s.CallAgent(agentID, "stack.git.deploy", params)
	if err != nil {
		fmt.Printf("stack webhook deploy %s: %v\n", agentID, err)
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil || rpcResp.Status == "error" {
		msg := "invalid agent response"
		if err == nil {
			msg = rpcResp.Error
		}
		fmt.Printf("stack webhook deploy %s: %s\n", agentID, msg)
		return
	}
	data, _ := rpcResp.Data.(map[string]interface{})
	s.audit.LogResource("webhook", audit.ActionStackWebhookDeploy, audit.ResourceStack, agentID,
		map[string]interface{}{"agentId": agentID, "result": data}, "", "")
	for _, e := range stackDeployedEntries(data) {
		s.startStackDeployment(agentID, e.name, audit.ActionStackWebhookDeploy, e.taskID)
	}
}

// stackDeployedEntry one entry (stack, taskId) in result.deployed
type stackDeployedEntry struct {
	name   string
	taskID string
}

// stackDeployedEntries extracts the (stack, taskId) pairs from result.deployed
func stackDeployedEntries(data map[string]interface{}) []stackDeployedEntry {
	out := []stackDeployedEntry{}
	raw, ok := data["deployed"].([]interface{})
	if !ok {
		return out
	}
	for _, item := range raw {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		name := stackString(m, "stack")
		taskID := stackString(m, "taskId")
		if name != "" && taskID != "" {
			out = append(out, stackDeployedEntry{name: name, taskID: taskID})
		}
	}
	return out
}

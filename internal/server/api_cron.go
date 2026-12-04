package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Scheduled task management API (see docs/guide/cron-design.md for the design).
// Mounted under /api/agents/{id}/cron/... (the /agents/ branch of serveAPI forwards here).
//
//	GET    /api/agents/{id}/cron/status        overview (running user + entry counts)
//	GET    /api/agents/{id}/cron/jobs          cockpit-owned jobs + external entries verbatim
//	GET    /api/agents/{id}/cron/users         system user enumeration (cron-design M4)
//	GET    /api/agents/{id}/cron/timers        systemd timer read-only list (cron-design M3)
//	PUT    /api/agents/{id}/cron/jobs/{name}   apply a job (audited as cron_apply)
//	DELETE /api/agents/{id}/cron/jobs/{name}   delete a job (audited as cron_delete)
//
// All endpoints except timers/users support an optional ?user= multi-user view (M4 D21-D23).
//
// The server purely forwards without persisting (D9): crontab is the single source of truth. Parameter validation
// follows the same rules as the agent (defense on both ends); agent-side errors are passed through verbatim.

// Validation rules exactly matching agent-side CronJob.validate (same rules on both ends)
var cronJobNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// cronUserRe is the username whitelist for multi-user crontabs (M4 D21, same rules as agent cronUserRe)
var cronUserRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// cronUserQuery extracts and validates the optional ?user= query parameter; empty = the current running user (default)
func cronUserQuery(r *http.Request) (string, error) {
	user := strings.TrimSpace(r.URL.Query().Get("user"))
	if user == "" {
		return "", nil
	}
	if !cronUserRe.MatchString(user) {
		return "", fmt.Errorf("invalid user name %q", user)
	}
	return user, nil
}

// userParams assembles RPC params: user is included only when non-empty (default semantics go through the agent-side empty value)
func userParams(user string) map[string]interface{} {
	if user == "" {
		return nil
	}
	return map[string]interface{}{"user": user}
}

// cronPayload is the request body for applying a job
type cronPayload struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	Enabled  bool   `json:"enabled"`
}

// validateCronExpr is the server-side cron expression validation (same rules as agent validateCronExpr)
func validateCronExpr(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return fmt.Errorf("schedule is required")
	}
	if strings.HasPrefix(expr, "@") {
		switch expr {
		case "@reboot", "@hourly", "@daily", "@weekly", "@monthly", "@yearly", "@annually":
			return nil
		}
		return fmt.Errorf("unsupported @extension %q", expr)
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return fmt.Errorf("schedule must have 5 fields (min hour dom mon dow), got %d", len(fields))
	}
	ranges := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, f := range fields {
		lo, hi := ranges[i][0], ranges[i][1]
		for _, part := range strings.Split(f, ",") {
			if !cronFieldPattern.MatchString(part) {
				return fmt.Errorf("invalid schedule field %d: %q", i+1, part)
			}
			base := part
			if idx := strings.Index(part, "/"); idx >= 0 {
				step, err := strconv.Atoi(part[idx+1:])
				if err != nil || step < 1 || step > hi {
					return fmt.Errorf("invalid step in schedule field %d", i+1)
				}
				base = part[:idx]
			}
			tok := base
			neg := ""
			if idx := strings.Index(base, "-"); idx > 0 {
				tok, neg = base[:idx], base[idx+1:]
			}
			for _, t := range []string{tok, neg} {
				if t == "" || t == "*" {
					continue
				}
				n, err := strconv.Atoi(t)
				if err != nil || n < lo || n > hi {
					return fmt.Errorf("schedule field %d value %s out of range [%d,%d]", i+1, t, lo, hi)
				}
			}
		}
	}
	return nil
}

// cronFieldPattern matches a single field: digits/asterisk + optional range and step (same as agent cronFieldRe)
var cronFieldPattern = regexp.MustCompile(`^(\*|[0-9]+)(-[0-9]+)?(/[0-9]+)?$`)

// validateCronJob validates job parameters (same rules as the agent)
func validateCronJob(j *cronPayload) error {
	if !cronJobNameRe.MatchString(j.Name) {
		return fmt.Errorf("invalid job name %q", j.Name)
	}
	if err := validateCronExpr(j.Schedule); err != nil {
		return err
	}
	if j.Command == "" {
		return fmt.Errorf("command is required")
	}
	if len(j.Command) > 4*1024 {
		return fmt.Errorf("command too large (max %d bytes)", 4*1024)
	}
	if strings.ContainsAny(j.Command, "\r\n") {
		return fmt.Errorf("command must not contain newlines (crontab is line-based)")
	}
	return nil
}

// handleAgentCronAPI dispatches /api/agents/{id}/cron/{sub}
// rest is the part after "/agents/" (of the form "{agentID}/cron/jobs")
func (s *Server) handleAgentCronAPI(w http.ResponseWriter, r *http.Request, rest string) {
	const suffix = "/cron/"
	idx := strings.Index(rest, suffix)
	if idx <= 0 {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	agentID := rest[:idx]
	sub := rest[idx+len(suffix):]
	if agentID == "" || sub == "" {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	if _, ok := s.registry.Get(agentID); !ok {
		s.handleError(w, r, http.StatusServiceUnavailable, "agent offline")
		return
	}

	user, err := cronUserQuery(r)
	if err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	switch {
	case sub == "status" && r.Method == http.MethodGet:
		s.forwardCronRPC(w, r, agentID, "cron.status", userParams(user), "", nil)
	case sub == "jobs" && r.Method == http.MethodGet:
		s.forwardCronRPC(w, r, agentID, "cron.jobs", userParams(user), "", nil)
	case sub == "users" && r.Method == http.MethodGet:
		// System user enumeration (M4 D22/D23): pure forwarding without audit, same policy as timers
		s.forwardCronRPC(w, r, agentID, "cron.users", nil, "", nil)
	case sub == "timers" && r.Method == http.MethodGet:
		// systemd timer read-only list (M3 D20): pure forwarding, read-only without audit
		s.forwardCronRPC(w, r, agentID, "cron.timers", nil, "", nil)
	case sub == "jobs/" || strings.HasPrefix(sub, "jobs/"):
		name := strings.TrimPrefix(sub, "jobs/")
		s.handleCronJob(w, r, agentID, name, user)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// handleCronJob handles the two jobs/{name} endpoints (user is the already-validated optional target user)
func (s *Server) handleCronJob(w http.ResponseWriter, r *http.Request, agentID, name, user string) {
	if !cronJobNameRe.MatchString(name) {
		s.handleError(w, r, http.StatusBadRequest, "invalid job name")
		return
	}
	switch r.Method {
	case http.MethodPut:
		var payload cronPayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
			return
		}
		// The name in the URL and body must match
		if payload.Name != name {
			s.handleError(w, r, http.StatusBadRequest, "job name in URL and body must match")
			return
		}
		if err := validateCronJob(&payload); err != nil {
			s.handleError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		details := map[string]interface{}{
			"schedule": payload.Schedule,
			"command":  payload.Command,
			"enabled":  payload.Enabled,
		}
		if user != "" {
			// Record the target user in the audit (D23: only when explicitly specified; the default leaves it empty to preserve historical semantics)
			details["user"] = user
		}
		params := map[string]interface{}{"job": payload}
		if user != "" {
			params["user"] = user
		}
		s.forwardCronRPC(w, r, agentID, "cron.job.apply", params, name, details)
	case http.MethodDelete:
		params := map[string]interface{}{"name": name}
		details := map[string]interface{}{}
		if user != "" {
			params["user"] = user
			details["user"] = user
		}
		s.forwardCronRPC(w, r, agentID, "cron.job.delete", params, name, details)
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// forwardCronRPC forwards the RPC and passes the result through
func (s *Server) forwardCronRPC(w http.ResponseWriter, r *http.Request, agentID, method string,
	params map[string]interface{}, jobName string, details map[string]interface{}) {

	resp, err := s.CallAgent(agentID, method, params)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "agent returned invalid response")
		return
	}
	if rpcResp.Status == "error" {
		// Agent errors are passed through verbatim (e.g. details of external-entry self-check failures)
		msg := rpcResp.Error
		if msg == "" {
			msg = "agent rejected the operation"
		}
		s.handleError(w, r, http.StatusBadGateway, msg)
		return
	}
	data, _ := rpcResp.Data.(map[string]interface{})
	if data == nil {
		data = map[string]interface{}{}
	}

	if details != nil {
		username := "unknown"
		if userInfo, ok := auth.GetUserFromContext(r); ok {
			username = userInfo.Username
		}
		details["agent"] = agentID
		action := audit.ActionCronApply
		if r.Method == http.MethodDelete {
			action = audit.ActionCronDelete
		}
		s.audit.LogResource(username, action, audit.ResourceCronJob, jobName,
			details, s.getClientIP(r), r.UserAgent())
	}
	s.writeJSON(w, http.StatusOK, data)
}

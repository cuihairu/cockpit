package rpc

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Job Provider: the control plane's unified execution channel (design in docs/guide/jobs-design.md).
//
// Currently exec only: run one command with a timeout on the agent host, returning the exit code and the
// output tail (truncation limit aligned with the server-side Job row). Both non-zero exit codes and execution
// failures are returned as business fields (exit_code / error); the RPC layer does not treat them as protocol
// errors — the server derives job state from them (exit 0 → success, otherwise failed, output still returned).
type JobProvider struct {
	mu       sync.Mutex            // guards sessions
	sessions map[string]jobSession // jobId → ctx cancel; held during exec, unregistered when done
}

type jobSession struct {
	cancel context.CancelFunc
}

// NewJobProvider creates the Job Provider (exec is platform-agnostic, registered unconditionally)
func NewJobProvider() *JobProvider { return &JobProvider{sessions: make(map[string]jobSession)} }

func (p *JobProvider) Type() string { return "job" }

// Call dispatches <job>.<action>; currently exec and cancel (M2c)
func (p *JobProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "exec":
		return p.Exec(params)
	case "cancel":
		return p.Cancel(params)
	default:
		return nil, fmt.Errorf("unknown action: %s", action)
	}
}

const (
	// jobExecMaxTimeout command timeout cap (seconds), prevents misconfig from hanging the agent
	jobExecMaxTimeout = 300
	// jobExecMaxCommand command length cap
	jobExecMaxCommand = 16 * 1024
	// jobExecMaxOutput retained-output cap: keep the tail only (aligned with storage.JobMaxOutput)
	jobExecMaxOutput = 64 * 1024
)

// ExecParams input params: command (required), timeout_s (optional, default 60, cap
// jobExecMaxTimeout). Other fields are ignored (reserved for future job.* actions).
type ExecParams struct {
	Command  string `json:"command"`
	TimeoutS int    `json:"timeout_s"`
	// ID is the unique job identifier (required with job.exec from the server, used by cancel to
	// locate the handle). Older servers may omit it; without an id no handle registers, cancel is an idempotent no-op.
	ID string `json:"id,omitempty"`
}

// Exec result: exit_code (-1 = start failure/killed on timeout), output (truncated tail),
// truncated, error (failure description, empty on success), duration_ms
func (p *JobProvider) Exec(params map[string]interface{}) (interface{}, error) {
	var ep ExecParams
	if v, ok := params["command"].(string); ok {
		ep.Command = v
	}
	// timeout_s decodes as float64 over RPC JSON; direct-call tests pass int. Accept both
	if v, ok := params["timeout_s"].(float64); ok {
		if v > 0 {
			ep.TimeoutS = int(v)
		}
	} else if v, ok := params["timeout_s"].(int); ok {
		if v > 0 {
			ep.TimeoutS = v
		}
	}
	// id is provided by the server; its presence is not a hard dependency (old calls without id are also valid)
	if v, ok := params["id"].(string); ok {
		ep.ID = v
	}

	ep.Command = strings.TrimSpace(ep.Command)
	if ep.Command == "" {
		return nil, fmt.Errorf("command is required")
	}
	if len(ep.Command) > jobExecMaxCommand {
		return nil, fmt.Errorf("command too large (max %d bytes)", jobExecMaxCommand)
	}
	if ep.TimeoutS > jobExecMaxTimeout {
		return nil, fmt.Errorf("timeout too large (max %ds)", jobExecMaxTimeout)
	}
	if ep.TimeoutS == 0 {
		ep.TimeoutS = 60
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ep.TimeoutS)*time.Second)
	// The WithTimeout timer must be released. Even after cmd has returned, not canceling keeps
	// the timer alive for the full per-job timeout (G7).
	defer cancel()

	// register the handle by id (used to find the cancel signal); no id or a registration conflict never blocks the main flow
	p.registerSession(ep.ID, cancel)

	cmd := newJobCmd(ctx, ep.Command)

	start := time.Now()
	out, err := cmd.CombinedOutput()
	duration := time.Since(start)

	// unregister the handle (success/failure/timeout alike). Note: do not call cancel before unregistering, cmd has
	// already terminated the context; unregistering is LIFO (first registered → first unregistered)
	p.unregisterSession(ep.ID)

	// truncate to the tail (keep the last 64KB — error info is usually at the tail)
	truncated := false
	if len(out) > jobExecMaxOutput {
		out = out[len(out)-jobExecMaxOutput:]
		truncated = true
	}

	res := map[string]interface{}{
		"exit_code":   -1,
		"output":      string(out),
		"truncated":   truncated,
		"error":       "",
		"duration_ms": duration.Milliseconds(),
	}
	if err != nil {
		exitCode := -1
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		}
		res["exit_code"] = exitCode
		switch {
		case ctx.Err() == context.DeadlineExceeded || ctx.Err() == context.Canceled:
			res["error"] = fmt.Sprintf("timed out after %ds", ep.TimeoutS)
		default:
			res["error"] = trimExecErr(err.Error())
		}
		return res, nil
	}
	// on normal completion CombinedOutput may be empty; exit code 0
	res["exit_code"] = 0
	return res, nil
}

// Cancel terminates an in-flight job (C1-C5): find the ctx cancel by id and trigger it (process-group SIGKILL);
// an unknown id returns a successful no-op (idempotent semantics, C5) — the server cannot tell "just stopped" from "long finished".
func (p *JobProvider) Cancel(params map[string]interface{}) (interface{}, error) {
	id, _ := params["id"].(string)
	if id == "" {
		return map[string]interface{}{"cancelled": false}, nil
	}
	p.mu.Lock()
	sess, ok := p.sessions[id]
	p.mu.Unlock()
	if !ok {
		// already unregistered (exec finished naturally) or never registered (old calls without id); idempotent success
		return map[string]interface{}{"cancelled": false}, nil
	}
	sess.cancel()
	return map[string]interface{}{"cancelled": true}, nil
}

// registerSession injects the exec ctx cancel into the handle table (thread-safe); empty or duplicate id is ignored.
func (p *JobProvider) registerSession(id string, cancel context.CancelFunc) {
	if id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.sessions[id]; !exists {
		p.sessions[id] = jobSession{cancel: cancel}
	}
}

// unregisterSession removes the handle table entry (called after exec finishes).
func (p *JobProvider) unregisterSession(id string) {
	if id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.sessions, id)
}

// trimExecErr slims the error string (exec errors may carry the full original command and path noise)
func trimExecErr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 512 {
		return s[:512] + "..."
	}
	return s
}

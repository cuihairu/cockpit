// Workflow acceptance view/polling layer (split out of main.go by responsibility): view types, parsing, polling
// and step construction for Job/Workflow run/audit (jobView/stepTargetRun/stepRun/runView/
// auditEntry + parse*/is*Terminal/poll*/await*/getRun/jobsByRun/step/stepFan/
// wfCreate/wfRun/wfRunsCount/countAuditByAction).
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// ---------- Job view and polling ----------

type jobView struct {
	ID         string                 `json:"id"`
	Type       string                 `json:"type"`
	Target     string                 `json:"target"`
	Actor      string                 `json:"actor"`
	Status     string                 `json:"status"`
	Parameters map[string]interface{} `json:"parameters"`
	Output     string                 `json:"output"`
	ExitCode   int                    `json:"exitCode"`
	Error      string                 `json:"error"`
	CreatedAt  *string                `json:"createdAt"`
	StartedAt  *string                `json:"startedAt"`
	FinishedAt *string                `json:"finishedAt"`
}

func parseJobsList(raw []byte) ([]jobView, error) {
	var r struct {
		Jobs []jobView `json:"jobs"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("bad jobs list: %v", err)
	}
	return r.Jobs, nil
}

func parseJob(raw []byte) (*jobView, error) {
	var v jobView
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("bad job view: %v", err)
	}
	return &v, nil
}

func isJobTerminal(status string) bool {
	return status == "success" || status == "failed" || status == "cancelled"
}

// pollJob polls a single Job until the condition holds; after W1's async conversion the creation response is always pending,
// and both terminal and in-flight states are obtained by polling the ledger
func pollJob(id string, cond func(*jobView) bool, timeout time.Duration) (*jobView, error) {
	deadline := time.Now().Add(timeout)
	var last *jobView
	for {
		code, raw := reqJSON(http.MethodGet, *apiBase+"/api/jobs/"+id, nil)
		if code == 200 {
			if v, err := parseJob(raw); err == nil {
				last = v
				if cond(v) {
					return v, nil
				}
			}
		}
		if time.Now().After(deadline) {
			if last != nil {
				return last, fmt.Errorf("job %s 未在 %s 内满足条件（最后 status=%s）", id, timeout, last.Status)
			}
			return nil, fmt.Errorf("job %s 未在 %s 内满足条件", id, timeout)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// awaitJob polls until terminal state
func awaitJob(id string, timeout time.Duration) (*jobView, error) {
	return pollJob(id, func(v *jobView) bool { return isJobTerminal(v.Status) }, timeout)
}

// jobsByRun is the run's associated Job ledger (each step is a Job: the orchestrator creates a real Job row per step)
func jobsByRun(runID string) ([]jobView, error) {
	code, raw := reqJSON(http.MethodGet,
		*apiBase+"/api/jobs?workflow_run_id="+runID, nil)
	if code != 200 {
		return nil, fmt.Errorf("HTTP %d: %s", code, truncate(string(raw), 200))
	}
	return parseJobsList(raw)
}

// pollJobsByRun polls the run's associated Job ledger until the condition holds (the run's step snapshot is only
// written back on step terminal states; in-flight states are observed via the Job ledger)
func pollJobsByRun(runID string, cond func([]jobView) bool, timeout time.Duration) ([]jobView, error) {
	deadline := time.Now().Add(timeout)
	var last []jobView
	for {
		jobs, err := jobsByRun(runID)
		if err == nil {
			last = jobs
			if cond(jobs) {
				return jobs, nil
			}
		}
		if time.Now().After(deadline) {
			return last, fmt.Errorf("run %s 的 Job 台账未在 %s 内满足条件", runID, timeout)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// ---------- Workflow view and polling ----------

// stepTargetRun is a fan-out step's per-target result (M2b F6): Status uses the JobStatus vocabulary
type stepTargetRun struct {
	AgentID    string `json:"agentId"`
	Status     string `json:"status"`
	JobID      string `json:"jobId"`
	Attempts   int    `json:"attempts"`
	StopReason string `json:"stopReason"`
}

type stepRun struct {
	Name       string          `json:"name"`
	Type       string          `json:"type"`
	Target     string          `json:"target"`
	Targets    []stepTargetRun `json:"targets"` // fan-out step per target (always empty for single-target steps)
	Status     string          `json:"status"`
	JobID      string          `json:"jobId"`
	Attempts   int             `json:"attempts"`
	StopReason string          `json:"stopReason"`
}

type runView struct {
	ID           string    `json:"id"`
	WorkflowID   string    `json:"workflowId"`
	WorkflowName string    `json:"workflowName"`
	Status       string    `json:"status"`
	Actor        string    `json:"actor"`
	Steps        []stepRun `json:"steps"`
	CreatedAt    *string   `json:"createdAt"`
	FinishedAt   *string   `json:"finishedAt"`
}

func parseRun(raw []byte) (*runView, error) {
	var v runView
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("bad run view: %v", err)
	}
	return &v, nil
}

func isRunTerminal(status string) bool {
	return status == "success" || status == "failed" || status == "cancelled"
}

func getRun(runID string) (*runView, error) {
	code, raw := reqJSON(http.MethodGet, *apiBase+"/api/workflow-runs/"+runID, nil)
	if code != 200 {
		return nil, fmt.Errorf("HTTP %d: %s", code, truncate(string(raw), 200))
	}
	return parseRun(raw)
}

// pollRun polls a run until the condition holds
func pollRun(runID string, cond func(*runView) bool, timeout time.Duration) (*runView, error) {
	deadline := time.Now().Add(timeout)
	var last *runView
	for {
		rv, err := getRun(runID)
		if err == nil {
			last = rv
			if cond(rv) {
				return rv, nil
			}
		}
		if time.Now().After(deadline) {
			if last != nil {
				return last, fmt.Errorf("run %s 未在 %s 内满足条件（最后 status=%s）", runID, timeout, last.Status)
			}
			return nil, fmt.Errorf("run %s 未在 %s 内满足条件", runID, timeout)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// step is a step definition (type/target are always agent.exec/online targets; extra carries retry/
// timeout_s/continue_on_error into parameters—the server-side stepOptionsFromParams
// only recognizes orchestration meta-parameters inside parameters)
func step(name, target, command string, extra map[string]interface{}) map[string]interface{} {
	params := map[string]interface{}{"name": name, "command": command}
	for k, v := range extra {
		params[k] = v
	}
	return map[string]interface{}{
		"type": "agent.exec", "target": target, "parameters": params,
	}
}

// stepFan is a fan-out step definition (M2b: targets carries multiple targets, mutually exclusive with target; the rest is the same as step)
func stepFan(name string, targets []string, command string, extra map[string]interface{}) map[string]interface{} {
	params := map[string]interface{}{"name": name, "command": command}
	for k, v := range extra {
		params[k] = v
	}
	return map[string]interface{}{
		"type": "agent.exec", "targets": targets, "parameters": params,
	}
}

// wfCreate creates a definition and returns its id (non-201 is treated as an environment fault and goes fatal—without a
// definition all subsequent scenarios lose their baseline)
func wfCreate(name string, steps []map[string]interface{}) string {
	code, raw := reqJSON(http.MethodPost, *apiBase+"/api/workflows", map[string]interface{}{
		"name": name, "steps": steps})
	if code != http.StatusCreated {
		fatal("建定义 %s 失败 HTTP %d: %s", name, code, truncate(string(raw), 200))
	}
	var v struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &v) != nil || v.ID == "" {
		fatal("建定义 %s 响应无 id: %s", name, truncate(string(raw), 200))
	}
	return v.ID
}

// wfRun triggers a run (non-201 is fatal) and returns the run view plus the raw response (kept as evidence)
func wfRun(wfID string) (*runView, []byte) {
	code, raw := reqJSON(http.MethodPost, *apiBase+"/api/workflows/"+wfID+"/run", nil)
	if code != http.StatusCreated {
		fatal("触发 run 失败 HTTP %d: %s", code, truncate(string(raw), 200))
	}
	rv, err := parseRun(raw)
	if err != nil || rv.ID == "" {
		fatal("run 响应无 id: %s", truncate(string(raw), 200))
	}
	return rv, raw
}

// wfRunsCount returns the number of run ledger rows for this definition (W7 asserts 503 does not create a run)
func wfRunsCount(wfID string) (int, error) {
	code, raw := reqJSON(http.MethodGet, *apiBase+"/api/workflows/"+wfID+"/runs", nil)
	if code != 200 {
		return 0, fmt.Errorf("HTTP %d: %s", code, truncate(string(raw), 200))
	}
	var r struct {
		Runs []json.RawMessage `json:"runs"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return 0, fmt.Errorf("bad runs list: %v", err)
	}
	return len(r.Runs), nil
}

// ---------- audit parsing ----------

type auditEntry struct {
	Username   string `json:"username"`
	Action     string `json:"action"`
	Resource   string `json:"resource"`
	ResourceID string `json:"resource_id"`
	Details    string `json:"details"`
}

func parseAuditEntries(raw []byte) ([]auditEntry, error) {
	var r struct {
		Data []auditEntry `json:"data"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("bad audit list: %v", err)
	}
	return r.Data, nil
}

// countAuditByAction counts entries by action
func countAuditByAction(entries []auditEntry, action string) int {
	n := 0
	for _, e := range entries {
		if e.Action == action {
			n++
		}
	}
	return n
}

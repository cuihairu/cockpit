package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Workflow orchestration API (design see docs/guide/workflow-design.md).
//
//	GET|POST /api/workflows                 definition list/create
//	GET|PUT|DELETE /api/workflows/{id}      definition details/update/delete
//	POST /api/workflows/{id}/run            create a run and advance it in the background (W8 re-entrancy 409)
//	GET  /api/workflows/{id}/runs           run ledger for this definition
//	GET  /api/workflow-runs/{rid}           run details (with step snapshots)
//	POST /api/workflow-runs/{rid}/cancel    cancel a run (W3: stop advancing subsequent steps)
//
// Steps are Jobs (W5): each step creates a real Job in the unified ledger, the orchestrator is just a server-side
// goroutine state machine, waiting on the same RPC as an individual Job.
type workflowPayload struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Steps       []jobCreatePayload `json:"steps"`
}

// workflowStepRun step run-state snapshot (persisted in the run.Steps JSON)
type workflowStepRun struct {
	Name            string                  `json:"name"`
	Type            string                  `json:"type"`
	Target          string                  `json:"target"`
	Targets         []workflowStepTargetRun `json:"targets,omitempty"` // per-machine results of a fan-out step (M2b F6, always empty for single-target steps)
	Status          string                  `json:"status"`
	JobID           string                  `json:"jobId,omitempty"`
	Attempts        int                     `json:"attempts"`
	StopReason      string                  `json:"stopReason,omitempty"`
	ContinueOnError bool                    `json:"continueOnError,omitempty"`
}

// workflowStepTargetRun single-machine result of a fan-out step (M2b F6): Status uses the same
// vocabulary as JobStatus* (pending=not reached yet, cancelled=a target not reached when the run was cancelled)
type workflowStepTargetRun struct {
	AgentID    string `json:"agentId"`
	Status     string `json:"status"`
	JobID      string `json:"jobId,omitempty"`
	Attempts   int    `json:"attempts"`
	StopReason string `json:"stopReason,omitempty"`
}

// workflowStepStatusSkipped skipped-step snapshot status (M2e G4): a new step-level vocabulary state —
// truthfully states "did not run", distinguished from pending (not yet reached); the JobStatus vocabulary is not extended
const workflowStepStatusSkipped = "skipped"

type stepOptions struct {
	TimeoutS        int
	ContinueOnError bool
	Retry           int
}

// handleWorkflowAPI dispatches /api/workflows[/{id}[/run|/runs]] and /api/workflow-runs/{rid}[/cancel]
// (mounted on the api.go central dispatcher, authentication handled uniformly by the outer /api/ middleware)
func (s *Server) handleWorkflowAPI(w http.ResponseWriter, r *http.Request, path string) {
	if strings.HasPrefix(path, "/workflow-runs") {
		s.handleWorkflowRunsAPI(w, r, path)
		return
	}
	s.handleWorkflowsAPI(w, r, path)
}

// handleWorkflowsAPI dispatches /api/workflows[/{id}[/run|/runs]]
func (s *Server) handleWorkflowsAPI(w http.ResponseWriter, r *http.Request, path string) {
	switch {
	case path == "/workflows" && r.Method == http.MethodGet:
		s.handleWorkflowList(w, r)
	case path == "/workflows" && r.Method == http.MethodPost:
		s.handleWorkflowCreate(w, r)
	case strings.HasPrefix(path, "/workflows/"):
		rest := strings.TrimPrefix(path, "/workflows/")
		if rest == "" {
			s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
			return
		}
		if rest == "/run" || rest == "/runs" {
			s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
			return
		}
		switch {
		case strings.HasSuffix(rest, "/run") && r.Method == http.MethodPost:
			s.handleWorkflowRun(w, r, strings.TrimSuffix(rest, "/run"))
		case strings.HasSuffix(rest, "/runs") && r.Method == http.MethodGet:
			s.handleWorkflowRunsList(w, r, strings.TrimSuffix(rest, "/runs"))
		case strings.HasSuffix(rest, "/run") || strings.HasSuffix(rest, "/runs"):
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		case r.Method == http.MethodGet:
			s.handleWorkflowGet(w, r, rest)
		case r.Method == http.MethodPut:
			s.handleWorkflowUpdate(w, r, rest)
		case r.Method == http.MethodDelete:
			s.handleWorkflowDelete(w, r, rest)
		default:
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// handleWorkflowRunsAPI dispatches /api/workflow-runs/{rid}[/cancel]
func (s *Server) handleWorkflowRunsAPI(w http.ResponseWriter, r *http.Request, path string) {
	rest := strings.TrimPrefix(path, "/workflow-runs/")
	if rest == "" {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	if id, ok := strings.CutSuffix(rest, "/cancel"); ok && id != "" {
		if r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleWorkflowRunCancel(w, r, id)
		return
	}
	if r.Method == http.MethodGet {
		s.handleWorkflowRunGet(w, r, rest)
		return
	}
	s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
}

// stepOutputRefRe step output reference {{steps.NAME.output}} (M2a V1). NAME is the step name;
// only this token form participates in substitution, all other {{...}} are kept verbatim (V6).
var stepOutputRefRe = regexp.MustCompile(`\{\{steps\.([A-Za-z0-9_-]+)\.output\}\}`)

// collectStepRefs recursively collects output reference names from string values in the parameter tree
func collectStepRefs(v interface{}, into map[string]bool) {
	switch t := v.(type) {
	case string:
		for _, m := range stepOutputRefRe.FindAllStringSubmatch(t, -1) {
			into[m[1]] = true
		}
	case map[string]interface{}:
		for _, vv := range t {
			collectStepRefs(vv, into)
		}
	case []interface{}:
		for _, vv := range t {
			collectStepRefs(vv, into)
		}
	}
}

// validateWorkflowPayload definition validation: name <=64, steps 1-20 each passing Job validation
// (type allowlist/target/command/timeout follow the P1 limits, W12); step.name unique within the workflow; output
// references and depends_on must both point to earlier steps (M2a V2/M2e G2 — under sequential-chain semantics forward/self
// references would get empty or meaningless values at run time, so they are rejected at save time)
func validateWorkflowPayload(p *workflowPayload) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return fmt.Errorf("name is required")
	}
	if len(p.Name) > 64 {
		return fmt.Errorf("name too long (max 64)")
	}
	if len(p.Steps) == 0 {
		return fmt.Errorf("steps must not be empty")
	}
	if len(p.Steps) > storage.WorkflowMaxSteps {
		return fmt.Errorf("too many steps (max %d)", storage.WorkflowMaxSteps)
	}
	seen := make(map[string]bool, len(p.Steps))
	for i := range p.Steps {
		step := &p.Steps[i]
		if err := validateJobPayload(step); err != nil {
			return fmt.Errorf("steps[%d]: %w", i, err)
		}
		if err := validateStepTargets(step); err != nil {
			return fmt.Errorf("steps[%d]: %w", i, err)
		}
		// name extraction must use a type assertion — fmt.Sprint(missing key) yields "<nil>" and would slip past validation
		_, name := stepOptionsFromParams(step)
		if name == "" {
			return fmt.Errorf("steps[%d]: parameters.name is required", i)
		}
		if seen[name] {
			return fmt.Errorf("steps[%d]: duplicate step name %q", i, name)
		}
		refs := map[string]bool{}
		collectStepRefs(step.Parameters, refs)
		for ref := range refs {
			if !seen[ref] {
				return fmt.Errorf("steps[%d]: unknown or forward step reference %q", i, ref)
			}
		}
		if err := validateStepDependsOn(step, seen); err != nil {
			return fmt.Errorf("steps[%d]: %w", i, err)
		}
		seen[name] = true
	}
	return nil
}

// stepOptionsFromParams extracts step optional parameters (timeout_s/continue_on_error/retry/name)
// workflowMaxTargets upper limit of fan-out target count (M2b F1): a sanity gate for personal infra scale,
// an anti-misuse boundary of the same order as WorkflowMaxSteps
const workflowMaxTargets = 20

// validateStepTargets fan-out target array validation (M2b F1): mutually exclusive with target, non-empty entries,
// deduplicated, <=20 machines. Single-target steps (without targets) always pass.
func validateStepTargets(step *jobCreatePayload) error {
	if len(step.Targets) == 0 {
		return nil
	}
	if strings.TrimSpace(step.Target) != "" {
		return fmt.Errorf("target and targets are mutually exclusive")
	}
	if len(step.Targets) > workflowMaxTargets {
		return fmt.Errorf("too many targets (max %d)", workflowMaxTargets)
	}
	seen := make(map[string]bool, len(step.Targets))
	for i := range step.Targets {
		step.Targets[i] = strings.TrimSpace(step.Targets[i])
		if step.Targets[i] == "" {
			return fmt.Errorf("targets[%d] is empty", i)
		}
		if seen[step.Targets[i]] {
			return fmt.Errorf("duplicate target %q", step.Targets[i])
		}
		seen[step.Targets[i]] = true
	}
	return nil
}

// validateStepDependsOn dependency declaration validation (M2e G1/G2): entries non-empty after trim, deduplicated within
// the list, may only point to earlier already-declared names (seen accumulates with the loop, so self-reference is naturally
// absent) — array order is topological order, zero change to the orchestrator's loop order; forward/unknown references
// rejected with the M2a V2 output-reference wording, cycles impossible by construction, no runtime detection. No depends_on always passes.
func validateStepDependsOn(step *jobCreatePayload, seen map[string]bool) error {
	if len(step.DependsOn) == 0 {
		return nil
	}
	deps := make(map[string]bool, len(step.DependsOn))
	for i := range step.DependsOn {
		step.DependsOn[i] = strings.TrimSpace(step.DependsOn[i])
		if step.DependsOn[i] == "" {
			return fmt.Errorf("depends_on[%d] is empty", i)
		}
		if deps[step.DependsOn[i]] {
			return fmt.Errorf("duplicate dependency %q", step.DependsOn[i])
		}
		if !seen[step.DependsOn[i]] {
			return fmt.Errorf("unknown or forward step reference %q", step.DependsOn[i])
		}
		deps[step.DependsOn[i]] = true
	}
	return nil
}

func stepOptionsFromParams(p *jobCreatePayload) (stepOptions, string) {
	opts := stepOptions{}
	name := ""
	if p.Parameters != nil {
		if t, ok := p.Parameters["timeout_s"].(float64); ok {
			opts.TimeoutS = int(t)
		}
		if c, ok := p.Parameters["continue_on_error"].(bool); ok {
			opts.ContinueOnError = c
		}
		if rt, ok := p.Parameters["retry"].(float64); ok {
			opts.Retry = int(rt)
		}
		if n, ok := p.Parameters["name"].(string); ok {
			name = strings.TrimSpace(n)
		}
	}
	return opts, name
}

// sanitizeStepParams strips orchestration meta-parameters (name/continue_on_error/retry), leaving only
// Job-type parameters to be dispatched to the agent
func sanitizeStepParams(params map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(params))
	for k, v := range params {
		switch k {
		case "name", "continue_on_error", "retry":
		default:
			out[k] = v
		}
	}
	return out
}

// workflowView definition view: Steps is parsed into an object and returned
type workflowView struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Steps       []jobCreatePayload `json:"steps"`
	CreatedBy   string             `json:"createdBy"`
	CreatedAt   time.Time          `json:"createdAt"`
	UpdatedAt   time.Time          `json:"updatedAt"`
}

func toWorkflowView(wf *storage.Workflow) workflowView {
	v := workflowView{
		ID:          wf.ID,
		Name:        wf.Name,
		Description: wf.Description,
		Steps:       []jobCreatePayload{},
		CreatedBy:   wf.CreatedBy,
		CreatedAt:   wf.CreatedAt,
		UpdatedAt:   wf.UpdatedAt,
	}
	if wf.Steps != "" {
		var steps []jobCreatePayload
		if json.Unmarshal([]byte(wf.Steps), &steps) == nil {
			v.Steps = steps
		}
	}
	return v
}

// workflowRunView run view: the Steps snapshot is parsed into an object and returned
type workflowRunView struct {
	ID           string            `json:"id"`
	WorkflowID   string            `json:"workflowId"`
	WorkflowName string            `json:"workflowName"`
	Status       string            `json:"status"`
	Actor        string            `json:"actor"`
	Steps        []workflowStepRun `json:"steps"`
	CreatedAt    time.Time         `json:"createdAt"`
	FinishedAt   *time.Time        `json:"finishedAt,omitempty"`
}

func toWorkflowRunView(run *storage.WorkflowRun) workflowRunView {
	v := workflowRunView{
		ID:           run.ID,
		WorkflowID:   run.WorkflowID,
		WorkflowName: run.WorkflowName,
		Status:       run.Status,
		Actor:        run.Actor,
		Steps:        []workflowStepRun{},
		CreatedAt:    run.CreatedAt,
		FinishedAt:   run.FinishedAt,
	}
	if run.Steps != "" {
		var steps []workflowStepRun
		if json.Unmarshal([]byte(run.Steps), &steps) == nil {
			v.Steps = steps
		}
	}
	return v
}

func (s *Server) handleWorkflowList(w http.ResponseWriter, r *http.Request) {
	wfs, err := s.db.ListWorkflows()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to list workflows")
		return
	}
	out := make([]workflowView, 0, len(wfs))
	for i := range wfs {
		out = append(out, toWorkflowView(&wfs[i]))
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"workflows": out})
}

func (s *Server) handleWorkflowGet(w http.ResponseWriter, r *http.Request, id string) {
	wf, err := s.db.GetWorkflow(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "workflow not found")
		return
	}
	s.writeJSON(w, http.StatusOK, toWorkflowView(wf))
}

// decodeWorkflowPayload shared request decoding (used by both create and update)
func (s *Server) decodeWorkflowPayload(w http.ResponseWriter, r *http.Request) (*workflowPayload, bool) {
	var payload workflowPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return nil, false
	}
	if err := validateWorkflowPayload(&payload); err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return nil, false
	}
	return &payload, true
}

func (s *Server) handleWorkflowCreate(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.decodeWorkflowPayload(w, r)
	if !ok {
		return
	}
	username := actorName(r)
	stepsJSON, _ := json.Marshal(payload.Steps)
	now := time.Now()
	wf := &storage.Workflow{
		ID:          protocol.GenerateID(),
		Name:        payload.Name,
		Description: payload.Description,
		Steps:       string(stepsJSON),
		CreatedBy:   username,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.db.CreateWorkflow(wf); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to create workflow")
		return
	}
	s.audit.LogResource(username, audit.ActionWorkflowCreate, audit.ResourceWorkflow, wf.ID,
		map[string]interface{}{"name": wf.Name, "steps": len(payload.Steps)},
		s.getClientIP(r), r.UserAgent())
	s.writeJSON(w, http.StatusCreated, toWorkflowView(wf))
}

func (s *Server) handleWorkflowUpdate(w http.ResponseWriter, r *http.Request, id string) {
	payload, ok := s.decodeWorkflowPayload(w, r)
	if !ok {
		return
	}
	wf, err := s.db.GetWorkflow(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "workflow not found")
		return
	}
	// The definition must not change while an active run is in flight (the advancing orchestrator reads its own snapshot, but
	// ledger consistency requires the definition to be frozen for the duration of the run)
	if active, err := s.db.ActiveWorkflowRun(id); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to check active run")
		return
	} else if active != nil {
		s.handleError(w, r, http.StatusConflict, "workflow has an active run; wait for it to finish")
		return
	}
	username := actorName(r)
	stepsJSON, _ := json.Marshal(payload.Steps)
	wf.Name = payload.Name
	wf.Description = payload.Description
	wf.Steps = string(stepsJSON)
	wf.UpdatedAt = time.Now()
	if err := s.db.UpdateWorkflow(wf); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to update workflow")
		return
	}
	s.audit.LogResource(username, audit.ActionWorkflowUpdate, audit.ResourceWorkflow, wf.ID,
		map[string]interface{}{"name": wf.Name, "steps": len(payload.Steps)},
		s.getClientIP(r), r.UserAgent())
	s.writeJSON(w, http.StatusOK, toWorkflowView(wf))
}

func (s *Server) handleWorkflowDelete(w http.ResponseWriter, r *http.Request, id string) {
	wf, err := s.db.GetWorkflow(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "workflow not found")
		return
	}
	if active, err := s.db.ActiveWorkflowRun(id); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to check active run")
		return
	} else if active != nil {
		s.handleError(w, r, http.StatusConflict, "workflow has an active run; wait for it to finish")
		return
	}
	if err := s.db.DeleteWorkflow(id); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to delete workflow")
		return
	}
	username := actorName(r)
	s.audit.LogResource(username, audit.ActionWorkflowDelete, audit.ResourceWorkflow, id,
		map[string]interface{}{"name": wf.Name}, s.getClientIP(r), r.UserAgent())
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"deleted": true})
}

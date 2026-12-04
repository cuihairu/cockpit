import axios from 'axios'
import { logger } from '@/utils/logger'

// Workflow orchestration API (docs/guide/workflow-design.md): linear step chain,
// each step is a real Job (agent.exec). Definition CRUD + run control (run/cancel);
// run state machine running → success | failed | cancelled.

export interface WorkflowStep {
  type: 'agent.exec'
  /** Single target host (mutually exclusive with targets, one or the other) */
  target?: string
  /** Multi-target fan-out (M2b: full execution per host, ≤20 hosts, mutually exclusive with target) */
  targets?: string[]
  /** Dependency gating (M2e: may only reference the name of an earlier step; the step is skipped when a dependency is not success) */
  depends_on?: string[]
  parameters: {
    /** Step name, unique within one workflow (≤64) */
    name: string
    /** Command to execute (shell form, ≤16KB) */
    command: string
    /** Execution timeout in seconds (1-300, default 60) */
    timeout_s?: number
    /** Whether to continue subsequent steps on failure (default false=stop on failure) */
    continue_on_error?: boolean
    /** Retry count on failure (0-3, default 0; fixed 5s interval) */
    retry?: number
  }
}

export interface WorkflowDef {
  id: string
  name: string
  description?: string
  steps: WorkflowStep[]
  createdBy: string
  createdAt: string
  updatedAt: string
}

/** Per-host result of a fan-out step (M2b F6): Status uses the JobStatus vocabulary */
export interface WorkflowRunStepTarget {
  agentId: string
  status: string
  jobId?: string
  attempts: number
  stopReason?: string
}

export interface WorkflowRunStep {
  name: string
  type: string
  target: string
  /** Per-host results of a fan-out step (M2b); single-target steps have no such key */
  targets?: WorkflowRunStepTarget[]
  status: string
  jobId?: string
  attempts: number
  stopReason?: string
  continueOnError?: boolean
}

export type WorkflowRunStatus = 'running' | 'success' | 'failed' | 'cancelled'

export interface WorkflowRun {
  id: string
  workflowId: string
  workflowName: string
  status: WorkflowRunStatus
  actor: string
  steps: WorkflowRunStep[]
  createdAt: string
  finishedAt?: string
}

export interface WorkflowRunListFilters {
  status?: WorkflowRunStatus
}

const workflowClient = axios.create({
  baseURL: '/api',
  timeout: 30000,
  headers: {
    'Content-Type': 'application/json',
  },
})

workflowClient.interceptors.request.use(
  (config) => {
    const token = localStorage.getItem('token')
    if (token) {
      config.headers.Authorization = `Bearer ${token}`
    }
    return config
  },
  (error) => Promise.reject(error)
)

workflowClient.interceptors.response.use(
  (response) => response.data,
  (error) => {
    if (error.response?.status === 401) {
      localStorage.removeItem('token')
      localStorage.removeItem('username')
      window.location.href = '/login'
    }
    logger.error('Workflow API Error:', error)
    return Promise.reject(error)
  }
)

/** List definitions */
export async function listWorkflows(): Promise<WorkflowDef[]> {
  const response = await workflowClient.get<unknown, { workflows: WorkflowDef[] }>('/workflows')
  return response.workflows ?? []
}

/** Definition detail */
export async function getWorkflow(id: string): Promise<WorkflowDef> {
  return workflowClient.get<unknown, WorkflowDef>(`/workflows/${encodeURIComponent(id)}`)
}

/** Create a definition (≤20 steps, step names unique) */
export async function createWorkflow(req: {
  name: string
  description?: string
  steps: WorkflowStep[]
}): Promise<WorkflowDef> {
  return workflowClient.post<unknown, WorkflowDef>('/workflows', req)
}

/** Update a definition (409 while an active run is in flight) */
export async function updateWorkflow(
  id: string,
  req: { name: string; description?: string; steps: WorkflowStep[] },
): Promise<WorkflowDef> {
  return workflowClient.put<unknown, WorkflowDef>(`/workflows/${encodeURIComponent(id)}`, req)
}

/** Delete a definition (historical run records are kept) */
export async function deleteWorkflow(id: string): Promise<void> {
  await workflowClient.delete(`/workflows/${encodeURIComponent(id)}`)
}

/** Trigger a run (W8: re-entry on the same definition is 409) — returns the running view; terminal state is read via polling */
export async function runWorkflow(id: string): Promise<WorkflowRun> {
  return workflowClient.post<unknown, WorkflowRun>(`/workflows/${encodeURIComponent(id)}/run`)
}

/** Run records of a definition (descending) */
export async function listWorkflowRuns(
  id: string,
  filters?: WorkflowRunListFilters,
): Promise<WorkflowRun[]> {
  const response = await workflowClient.get<unknown, { runs: WorkflowRun[] }>(
    `/workflows/${encodeURIComponent(id)}/runs`,
    { params: filters },
  )
  return response.runs ?? []
}

/** Run detail (with step snapshot) */
export async function getWorkflowRun(runId: string): Promise<WorkflowRun> {
  return workflowClient.get<unknown, WorkflowRun>(`/workflow-runs/${encodeURIComponent(runId)}`)
}

/** Cancel a run: stops advancing subsequent steps; the in-flight step finishes naturally (W3) */
export async function cancelWorkflowRun(runId: string): Promise<WorkflowRun> {
  return workflowClient.post<unknown, WorkflowRun>(
    `/workflow-runs/${encodeURIComponent(runId)}/cancel`,
  )
}

/** Whether a run is terminal (polling stop condition) */
export function isRunTerminal(status: WorkflowRunStatus): boolean {
  return status !== 'running'
}

/** Whether a step status is terminal */
export function isStepTerminal(status: string): boolean {
  return status === 'success' || status === 'failed' || status === 'cancelled'
}

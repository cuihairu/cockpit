import axios from 'axios'
import { logger } from '@/utils/logger'
import type { Approval } from './approvals'

// Job execution API (docs/guide/jobs-design.md + workflow-design.md W1): creation
// is async -- POST returns a 201 pending view immediately, the server dispatches
// in the background, final states are read via ledger polling. pending is cancellable (W3: revocable before dispatch).

export type JobStatus = 'pending' | 'running' | 'success' | 'failed' | 'cancelled'

export interface JobParameters {
  /** agent.exec: command to run (shell form, <=16KB) */
  command?: string
  /** Execution timeout in seconds (1-300, default 60) */
  timeout_s?: number
  [key: string]: unknown
}

export interface Job {
  id: string
  type: string
  target: string
  actor: string
  status: JobStatus
  parameters?: JobParameters
  /** Tail of execution output (<=64KB, final states only) */
  output?: string
  /** Non-zero exit code (final states only) */
  exitCode?: number
  error?: string
  /** Owning Workflow run (only for orchestration step Jobs) */
  workflowRunId?: string
  createdAt: string
  startedAt?: string
  finishedAt?: string
}

export interface JobCreateRequest {
  type: 'agent.exec'
  target: string
  parameters: JobParameters
}

export interface JobListFilters {
  status?: JobStatus
  target?: string
  type?: string
  workflow_run_id?: string
}

const jobsClient = axios.create({
  baseURL: '/api/jobs',
  timeout: 30000,
  headers: {
    'Content-Type': 'application/json',
  },
})

jobsClient.interceptors.request.use(
  (config) => {
    const token = localStorage.getItem('token')
    if (token) {
      config.headers.Authorization = `Bearer ${token}`
    }
    return config
  },
  (error) => Promise.reject(error)
)

jobsClient.interceptors.response.use(
  (response) => response.data,
  (error) => {
    if (error.response?.status === 401) {
      localStorage.removeItem('token')
      localStorage.removeItem('username')
      window.location.href = '/login'
    }
    logger.error('Jobs API Error:', error)
    return Promise.reject(error)
  }
)

/** Recent Job list (newest first, server hardcodes limit 50; filterable by status/target/type/run) */
export async function listJobs(filters?: JobListFilters): Promise<Job[]> {
  const response = await jobsClient.get<unknown, { jobs: Job[] }>('', { params: filters })
  return response.jobs ?? []
}

/** Create a Job (async: returns a pending view; final state via ledger polling) */
export async function createJob(req: JobCreateRequest): Promise<Job> {
  return jobsClient.post<unknown, Job>('', {
    type: req.type,
    target: req.target,
    parameters: req.parameters,
  })
}

/** Submit a high-risk Job that needs approval (M2d: 202 returns an approval view; dispatched only after approval) */
export async function createJobWithApproval(req: Omit<JobCreateRequest, 'type'>): Promise<Approval> {
  return jobsClient.post<unknown, Approval>('', {
    type: 'agent.exec',
    target: req.target,
    parameters: req.parameters,
    approval: 'required',
  })
}

/** Single Job detail */
export async function getJob(id: string): Promise<Job> {
  return jobsClient.get<unknown, Job>(`/${encodeURIComponent(id)}`)
}

/** Cancel a pending Job (already-dispatched/final states return 409) */
export async function cancelJob(id: string): Promise<Job> {
  return jobsClient.post<unknown, Job>(`/${encodeURIComponent(id)}/cancel`)
}

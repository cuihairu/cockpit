import axios from 'axios'
import { logger } from '@/utils/logger'

// Approval gate API (docs/guide/workflow-design.md M2d): high-risk Jobs land in approval first,
// dispatched only after approval. Pending state lives in the server DB (survives restart); expired undecided can only be resubmitted.

export type ApprovalStatus = 'pending' | 'approved' | 'rejected' | 'expired'

export interface Approval {
  id: string
  kind: string
  target: string
  actor: string
  status: ApprovalStatus
  /** Command summary (agent.exec command truncated; identifiable in list view without expanding) */
  summary?: string
  /** Full input params (the approver must see what will run) */
  parameters?: Record<string, unknown>
  expiresAt?: string
  decidedBy?: string
  decidedAt?: string
  /** Job dispatched after approval (for reconciliation) */
  jobId?: string
  createdAt: string
}

const approvalsClient = axios.create({
  baseURL: '/api/approvals',
  timeout: 30000,
  headers: {
    'Content-Type': 'application/json',
  },
})

approvalsClient.interceptors.request.use(
  (config) => {
    const token = localStorage.getItem('token')
    if (token) {
      config.headers.Authorization = `Bearer ${token}`
    }
    return config
  },
  (error) => Promise.reject(error)
)

approvalsClient.interceptors.response.use(
  (response) => response.data,
  (error) => {
    if (error.response?.status === 401) {
      localStorage.removeItem('token')
      localStorage.removeItem('username')
      window.location.href = '/login'
    }
    logger.error('Approvals API Error:', error)
    return Promise.reject(error)
  }
)

/** Approval ledger (newest first; status filter, server lazily sweeps expired) */
export async function listApprovals(status?: ApprovalStatus): Promise<Approval[]> {
  const response = await approvalsClient.get<unknown, { approvals: Approval[] }>('', {
    params: status ? { status } : undefined,
  })
  return response.approvals ?? []
}

/** Approve and dispatch (duplicate decision / already-expired returns 409) */
export async function approveApproval(id: string): Promise<Approval> {
  return approvalsClient.post<unknown, Approval>(`/${encodeURIComponent(id)}/approve`)
}

/** Reject (terminal state, no dispatch) */
export async function rejectApproval(id: string): Promise<Approval> {
  return approvalsClient.post<unknown, Approval>(`/${encodeURIComponent(id)}/reject`)
}

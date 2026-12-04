// ========== App deployment (Compose Stack) ==========
// A single published port mapping (unpublished ports with hostPort=0 never appear in the list)
export interface StackPort {
  hostPort: number
  containerPort: number
  proto: string // tcp / udp / sctp
}

// Info about a single service inside a Stack
export interface StackService {
  name: string
  image: string
  state: string // running / exited etc. (docker state)
  status: string // human-readable status string, e.g. "Up 2 hours"
  containerId: string
  ports?: StackPort[] // published ports (the inventory integration folds them into CMDB ledger rows)
}

// Stack list view (aggregated across all agents; entries from an offline agent have online=false and no services)
export interface StackView {
  agentId: string
  agentName: string
  name: string
  running: number
  total: number
  lastAction: string // most recent deploy action, e.g. up / down
  lastStatus: string // most recent deploy result, e.g. success / failed
  lastDeployedAt: number // Unix timestamp in seconds, 0 = no deployment record
  online: boolean
  services?: StackService[]
}

// Stack detail (a single Stack on a single agent)
export interface StackDetail {
  name: string
  running: number
  total: number
  services: StackService[]
}

// compose.yml and .env contents of a Stack
export interface StackCompose {
  name: string
  compose: string
  env: string
  composeFile: string // actual file path on the server
  modifiedAt: number // Unix timestamp in seconds
}

// Response of saving a compose file
export interface StackComposeSaveResponse {
  status: string // "saved"
  created: boolean // whether this is a newly created Stack
}

// Stack async task start response (up / down / delete)
export interface StackTaskStartResponse {
  taskId: string
  status: string // "started"
}

// Stack async task state
export interface StackTask {
  id: string
  stack: string
  action: string // up / down / delete
  status: 'running' | 'success' | 'failed'
  log: string
  startedAt: number // Unix timestamp in seconds
  finishedAt: number // Unix timestamp in seconds, 0 = not finished
}

// Agent-side self-check info for the stacks directory (M1.5)
export interface StackInfo {
  dir: string
  dirWritable: boolean
  dirError?: string
  composeVersion?: string
}

// Stack deployment history (recorded on the server side; still queryable while the agent is offline)
export interface StackDeployment {
  id: number
  agentId: string
  stackName: string
  action: string // up / down / restart / pull / remove
  status: 'running' | 'success' | 'failed'
  taskId: string
  startedAt: number // Unix timestamp in seconds
  finishedAt: number // Unix timestamp in seconds, 0 = not finished
}

// Git integration state of the Stacks directory (P2 ① Git-to-deploy)
// When enabled=false, reason: git-unavailable / not-a-repo (not integrated is the normal state, not an error)
export interface StackGitChange {
  code: string // porcelain XY code: M / ?? / A etc.
  path: string
}

export interface StackGitStatus {
  enabled: boolean
  reason?: string
  remote?: string
  branch?: string
  head?: string // short SHA of local HEAD; empty = no commits
  remoteHead?: string // short SHA of origin/<branch> (as of the last fetch)
  ahead: number
  behind: number
  changes?: StackGitChange[] // drift: local changes vs the repo (.cockpit/ already filtered out)
}

// git pull response (first pull = integration): post-integration snapshot with the same shape as StackGitStatus
export interface StackGitPullResponse {
  enabled: boolean
  remote?: string
  branch?: string
  head?: string
  remoteHead?: string
  ahead: number
  behind: number
  changes?: StackGitChange[]
}

// Anti-drift detection (see docs/guide/drift-design.md)
export interface DriftCheckItem {
  kind: 'nginx' | 'traefik' | 'cron' | 'stack'
  name: string
  status: 'ok' | 'drifted' | 'missing' | 'no_baseline' | 'error' | 'none'
  baseline_sha: string
  current_sha: string
}

export interface DriftCheckResult {
  items: DriftCheckItem[]
  checked_at: number
}

// Drift diff: full text on both sides of one object (the cron side is pretty-printed JSON; see drift-design.md M3)
export interface DriftDiffResult {
  expected: string
  current: string
  baseline_updated_at: number
}

// Patrol configuration (server-side scheduled drift.check + drift alerts; 0 = disabled)
export interface DriftScanConfig {
  scan_interval_seconds: number
  min: number
  max: number
  default: number
}

// CMDB consistency (M6, drift-design.md D28-D30): inventory declarations vs agent-reported facts
export type ConsistencyStatus = 'ok' | 'mismatch' | 'unregistered' | 'undeclared'

export interface ConsistencyFieldMismatch {
  field: 'hostname' | 'ip'
  declared: string
  actual: string
}

export interface ConsistencyAgentFacts {
  hostname?: string
  ip?: string
}

export interface AgentConsistency {
  id: string
  status: ConsistencyStatus
  declared?: ConsistencyAgentFacts
  actual?: ConsistencyAgentFacts
  mismatch?: ConsistencyFieldMismatch[]
}

export interface ConsistencyReport {
  agents: AgentConsistency[]
  summary: {
    total: number
    ok: number
    mismatch: number
    unregistered: number
    undeclared: number
  }
}

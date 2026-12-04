// ========== Service health probes and self-healing (see docs/guide/service-health-design.md) ==========

// Single probe definition (server storage = payload sent down; numeric field 0 treated as unset)
export interface HealthProbe {
  id: string
  type: 'http' | 'tcp' | 'systemd'
  target: string
  expectStatus?: number // http only, 0 treated as 200
  intervalSec?: number // 5-3600, default 30
  timeoutSec?: number // 1-30, default 5
  failThreshold?: number // 1-60, default 3
  heal?: boolean // self-heal switch (target must be in the whitelist)
  unit?: string // self-heal target; for the systemd type defaults to target
  backoffWindowSec?: number // 60-86400, default 600
  maxRestartsInWindow?: number // 1-10, default 3
}

// Probe config record (with audit metadata)
export interface HealthConfigRecord {
  probes: HealthProbe[]
  whitelist: string[]
  updatedAt?: number
  updatedBy?: string
}

// Fault window (mirror of agent-side core/healthprobe.Window, P6 three semantics): startedAt/
// endedAt are RFC3339 strings; endedAt as the zero-value string (0001-01-01T00:00:00Z) ⟺ still
// faulting (time.Time's omitempty is ineffective; both ends judge open/closed by the zero value)
export interface HealthWindow {
  target: string
  semantics?: 'liveness' | 'readiness' | 'heartbeat'
  startedAt: string
  endedAt?: string
  lastError?: string
}

// Most recent self-heal decision
export interface HealthHealRec {
  time: number
  unit: string
  result: string // restarted / failed / blocked / backoff
  detail: string
  durationMs: number
}

// Single probe runtime state
export interface HealthStateEntry {
  status: string // ok / fail / unknown (latest probe result, not the judged state)
  semantics?: 'liveness' | 'readiness' | 'heartbeat' // judged semantics (P6)
  lastCheck?: number
  consecutiveFails?: number
  lastError?: string
  lastHeal?: HealthHealRec | null
  openWindow?: HealthWindow | null // non-null ⟺ faulting while being judged
  recentWindows?: HealthWindow[] // recently closed fault windows (agent-side ring cap 64)
}

// GET /agents/{id}/health overview (fetched live when online, falls back to the cached gray state when offline)
export interface HealthOverview {
  config: HealthConfigRecord | null
  states: Record<string, HealthStateEntry>
  online: boolean
}

// PUT save result (offline save succeeds but pushed=false; pushed retroactively on register-online)
export interface HealthConfigSaveResult {
  applied: number
  pushed: boolean
}

// Immediate probe result (passed through from service.health.now)
export interface HealthProbeCheckResult {
  probe: string
  status: string
  consecutiveFails?: number
  lastError?: string
}

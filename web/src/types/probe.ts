// Probe config (probe interval is configurable)
export interface ProbeConfig {
  interval_seconds: number
  fail_threshold: number
  disk_percent: number
  memory_percent: number
  cert_warn_days: number
  cert_info_days: number
  min_interval_seconds: number
  max_interval_seconds: number
  min_fail_threshold: number
  max_fail_threshold: number
  min_percent: number
  max_percent: number
}

// Probe history records (heartbeat bar data source, see docs/guide/probe-enhance-design.md M2)
export interface ProbeResult {
  id: string
  resourceType: string
  resourceId: string
  name: string
  status: string // up / down / degraded / active / valid / expiring / expired / error
  latencyMs: number
  message: string
  checkedAt: string
}

// Probe agent (cockpit-probe-agent) target observation snapshot (service detection agent B5/B6):
// latest value per agent+target, state three-way matches core/healthprobe
export interface ProbeTargetSnapshot {
  id: string
  agentId: string
  target: string
  state: string // unknown (cold zone) / healthy / faulty
  since: string
  lastChecked: string
  lastError: string
  updatedAt: string
}

// Failure window reported by the probe agent: endedAt null means still failing
export interface ProbeWindow {
  id: string
  agentId: string
  target: string
  startedAt: string
  endedAt: string | null
  lastError: string
  updatedAt: string
}

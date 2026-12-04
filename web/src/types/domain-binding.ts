// ========== Service domain binding (see domain-binding-design.md) ==========

// One binding: the single source of truth for "domain -> target service on the agent", apply follows the three auto* linked steps
export interface DomainBinding {
  id: number
  domain: string
  agentId: string
  target: string // host:port or docker://service-name
  enabled: boolean
  autoDns: boolean
  autoProxy: boolean
  autoCert: boolean
  lastApplyStatus: string // never / ok / failed
  lastError: string
  appliedAt: number // Unix seconds, 0 = never
  createdAt: string
  updatedAt: string
}

// Registration input (POST /api/domains; the server defaults * to true when empty)
export interface DomainBindingInput {
  domain: string
  agentId: string
  target: string
  enabled?: boolean
  autoDns?: boolean
  autoProxy?: boolean
  autoCert?: boolean
}

// Single-path link drift (D6 three-way: ok / missing|mismatch|foreign / error)
export interface DomainDriftCheck {
  checked: boolean
  ok: boolean
  status?: string
  expected?: string
  actual?: string
  error?: string
}

export interface DomainDriftReport {
  domain: string
  enabled: boolean
  dns: DomainDriftCheck
  proxy: DomainDriftCheck
  cert: DomainDriftCheck
}

export interface DomainDriftResponse {
  items: DomainDriftReport[]
  checkedAt: number
}

// Result of a single apply link step
export interface DomainApplyStep {
  name: string // dns / proxy / cert
  ok: boolean
  error?: string
}

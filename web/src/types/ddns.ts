// ========== DDNS (dynamic domain name resolution, see ddns-design.md) ==========

// One DDNS config (stored by the server; during patrol the bound agent probes the public IP and writes Cloudflare)
export interface DDNSConfig {
  id: number
  agentId: string
  zoneId: string
  zoneName: string
  recordName: string // full record name, e.g. home.example.com
  type: 'A' | 'AAAA'
  enabled: boolean
  lastIP: string
  lastStatus: 'never' | 'ok' | 'failed'
  lastError: string
  checkedAt: number // Unix seconds, 0 = never
  createdAt: string
  updatedAt: string
}

// DDNS config create/update input
export interface DDNSConfigInput {
  agentId: string
  zoneId: string
  zoneName: string
  recordName: string
  type: 'A' | 'AAAA'
  enabled: boolean
}

// Immediate check result
export interface DDNSCheckResult {
  ip: string
  changed: boolean
  status: string
  error: string
}

// Patrol config (server periodic sync; 0 = disabled)
export interface DDNSScanConfig {
  scan_interval_seconds: number
  min: number
  max: number
  default: number
}

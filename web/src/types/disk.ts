// ========== Disk health (SMART, see disk-health-design.md) ==========

// smart.status devices[] element (whitelisted fields, omitted when unavailable)
export interface SmartDevice {
  name: string
  model?: string
  serial?: string
  sizeBytes?: number
  health: 'passed' | 'failed' | 'unknown'
  temperatureC?: number
  powerOnHours?: number
  reallocatedSectors?: number
  pendingSectors?: number
  mediaErrors?: number
  percentUsed?: number
  error?: string
}

// smart.status return value
export interface SmartStatus {
  available: boolean
  devices: SmartDevice[]
}

// Patrol configuration (server-side scheduled smart.status + disk alerts; 0 = disabled)
export interface SmartScanConfig {
  scan_interval_seconds: number
  min: number
  max: number
  default: number
}

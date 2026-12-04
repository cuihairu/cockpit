// ============ systemd service management (see docs/guide/service-design.md) ============

// Observed snapshot of one *.service unit
export interface ServiceUnit {
  name: string
  description: string
  loadState: string
  activeState: string
  subState: string
  unitFileState: string // enabled/disabled/static/... (autostart state)
  preset: string
}

// service.list result
export interface ServiceListResult {
  services: ServiceUnit[]
}

// service.status: overview
export interface ServiceStatus {
  systemState: string
  total: number
  active: number
  failed: number
  enabled: number
}

// Service management actions (whitelist, same rules on both sides; mask/unmask only for the systemd backend)
export type ServiceActionName = 'start' | 'stop' | 'restart' | 'reload' | 'enable' | 'disable' | 'mask' | 'unmask'

// service.unitfile result (D13): effective view of systemctl cat
export interface ServiceUnitFile {
  name: string
  fragmentPath: string
  content: string
}

// service.unitsave result: when saving a package-managed file, path is the /etc override location
export interface ServiceUnitFileSaveResult {
  name: string
  path: string
  reloaded: boolean
}

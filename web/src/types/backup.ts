// ========== Backup Management ==========

// Backup task config (backups run locally on the Agent side, see docs/guide/backup-design.md)
export interface BackupConfig {
  id: number
  agent_id: string
  name: string // Backup file name prefix
  sources: string[] // Source path list
  sources_ok?: boolean // S10: false when sources JSON is corrupt, surfaced explicitly by the view
  sources_err?: string
  dest_dir: string
  schedule: string // manual / daily@HH:mm / every:Nh
  retention: number // Number of copies to keep, 0 = no cleanup
  remote_dest?: string // rclone remote destination remote:path, empty = offsite disabled (M2 D20)
  pre_hook?: string // Database hot-backup command run before packaging, empty = skip (M3 D26)
  enabled: boolean
  last_run_at: number
  next_run_at: number // always 0 for manual
  last_status: string // "" / running / success / failed
  created_at: number
}

// Backup config create/update request
export interface BackupConfigInput {
  agent_id: string
  name: string
  sources: string[]
  dest_dir: string
  schedule: string
  retention: number
  remote_dest?: string // empty = offsite disabled
  pre_hook?: string // Database hot-backup command run before packaging, empty = skip
  enabled: boolean
}

// Backup single run record
export interface BackupRun {
  id: number
  configId: number
  taskId: string
  status: 'running' | 'success' | 'failed' | 'timeout'
  file: string
  size: number
  error?: string
  remoteStatus?: '' | 'ok' | 'failed' // Offsite push result, empty = not enabled (M2 D20)
  remoteError?: string
  startedAt: number
  finishedAt: number
}

// Artifact files under the Agent backup directory
export interface BackupFile {
  name: string
  size: number
  mtime: number
}

// Agent-side task status (restore etc., server forwards without persisting)
export interface BackupTask {
  taskId: string
  action: 'backup' | 'restore'
  status: 'running' | 'success' | 'failed'
  error?: string
  file?: string
  size?: number
  startedAt?: number
  finishedAt?: number
  log?: string
}

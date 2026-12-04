// Session recording and server-side backup domain types
// Session recording metadata (content lives in server-side .cast files, see recording-design.md)
export interface TerminalRecording {
  id: number
  sessionId: string
  username: string
  agentId: string
  host: string
  port: number
  protocol: string
  /** Recording content form: cast (asciinema terminal stream, default) | guac (Guacamole session stream) */
  format?: string
  startedAt: string
  durationMs: number // 0 = in progress
  bytes: number
}

// Recording config (recording M2 D19: toggle/retention/offsite archive target; empty remote_dest = no push)
export interface RecordingConfig {
  enabled: boolean
  retention_days: number // 0 = forever
  remote_dest?: string // rclone remote:path
  rclone_available?: boolean // whether the server host has rclone installed (probed live)
  max_retention_days: number
}

// The Server's own database backup (VACUUM INTO output, the directory is the source of truth, see server-backup-design.md)
export interface ServerBackupFile {
  name: string
  size: number
  modTime: string
}

export interface ServerBackupConfig {
  interval_hours: number
  retention_days: number
  remote_dest?: string // rclone remote:path (empty = no offsite push)
  rclone_available?: boolean // whether the server host has rclone installed (probed live)
  max_interval_hours: number
  max_retention_days: number
}

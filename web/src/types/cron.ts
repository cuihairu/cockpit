// ============ Scheduled jobs (crontab management) ============

// cron.status: overview
export interface CronStatus {
  user: string
  cockpitCount: number
  externalCount: number
}

// A scheduled job owned by cockpit (next_run previews the next trigger as unix seconds;
// 0 when disabled/@reboot/unparseable; see docs/guide/cron-design.md M2)
export interface CronJob {
  name: string
  schedule: string
  command: string
  enabled: boolean
  next_run?: number
}

// cron.jobs response: cockpit job list + external entries verbatim (read-only)
export interface CronJobsResult {
  jobs: CronJob[]
  external: string
}

// A system user enumerated by cron.users (cron-design.md M4 D22: no nologin filtering,
// because service users are exactly the crontab owners)
export interface CronUserEntry {
  name: string
  uid: number
  shell?: string
}

// A read-only snapshot of one systemd timer unit (cron-design.md M3: the schedule keeps the
// OnCalendar/OnBootUSec raw text without semantic parsing; times are unix seconds, 0 when missing/
// unparseable; template units and other show failures carry only the unit name, other fields empty)
export interface SystemdTimer {
  unit: string
  description: string
  schedule: string
  state: string
  unitFileState: string
  last_trigger: number
  next_run: number
}

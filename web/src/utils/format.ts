// Generic formatting: bytes/duration/percentage. The single implementation site-wide; pages must not redefine locally
// (rules: B as integer, KB/MB one decimal, GB/TB two decimals).

export function formatBytes(n: number): string {
  if (!n) return '0 B'
  if (n < 1024) return `${n} B`
  if (n < 1024 ** 2) return `${(n / 1024).toFixed(1)} KB`
  if (n < 1024 ** 3) return `${(n / 1024 ** 2).toFixed(1)} MB`
  if (n < 1024 ** 4) return `${(n / 1024 ** 3).toFixed(2)} GB`
  return `${(n / 1024 ** 4).toFixed(2)} TB`
}

// Milliseconds -> compact duration (35s / 12m05s / 1h30m). Zero-value semantics (e.g. "in progress") are handled by the caller.
export function formatDuration(ms: number): string {
  const s = Math.round(ms / 1000)
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m${s % 60}s`
  return `${Math.floor(m / 60)}h${m % 60}m`
}

// Seconds -> Chinese uptime label (e.g. 3 days 4 hours / 5 hours 12 minutes)
export function formatUptime(seconds: number): string {
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor((seconds % 86400) / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  if (days > 0) return `${days}天 ${hours}小时`
  if (hours > 0) return `${hours}小时 ${minutes}分钟`
  return `${minutes}分钟`
}

export function formatPercent(value: number): string {
  return `${value.toFixed(1)}%`
}

// Unix seconds (Agent.lastSeen) -> offline duration (e.g. 1 minute / 3 hours / 2 days).
// Just-offline starts at 1 minute (never "0 minutes"); missing/zero lastSee returns an empty string,
// and the caller decides whether to append it after the "offline" label.
export function formatOfflineDuration(lastSeen: number | undefined): string {
  // Number() normalization: tolerate string timestamps ('0' string is truthy, cannot use !lastSeen)
  const ts = Number(lastSeen)
  if (!ts) return ''
  const seconds = Math.max(0, Date.now() / 1000 - ts)
  const minutes = Math.max(1, Math.floor(seconds / 60))
  if (minutes < 60) return `${minutes} 分钟`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours} 小时`
  return `${Math.floor(hours / 24)} 天`
}

// Offline-cleanup threshold: free-form spec (30m / 2h / 7d, also accepts Chinese unit words).
// Empty = no threshold, all offline entries get cleaned; number with unit -> minutes; anything else = invalid.
// Integers require a unit: a bare number ("2") is too ambiguous (minutes or hours?), so it is invalid.
export type OfflineThreshold =
  | { kind: 'all' }                        // empty input: all offline
  | { kind: 'minutes'; minutes: number }   // offline for more than N minutes
  | { kind: 'invalid' }

export function parseOfflineThreshold(input: string): OfflineThreshold {
  const s = input.trim()
  if (!s) return { kind: 'all' }
  const m = /^(\d+)\s*(分钟|小时|天|d|h|m)$/i.exec(s)
  if (!m) return { kind: 'invalid' }
  const n = Number(m[1])
  const unit = m[2].toLowerCase()
  if (unit === 'm' || unit === '分钟') return { kind: 'minutes', minutes: n }
  if (unit === 'h' || unit === '小时') return { kind: 'minutes', minutes: n * 60 }
  return { kind: 'minutes', minutes: n * 1440 }
}

// Threshold minutes -> display text: 0 = all offline; prefer whole days/hours, else minutes.
// Shared by the button note and the dialog live hint (input is the parsed minute count).
export function formatOfflineThreshold(minutes: number): string {
  if (minutes <= 0) return '全部离线'
  if (minutes % 1440 === 0) return `${minutes / 1440} 天`
  if (minutes % 60 === 0) return `${minutes / 60} 小时`
  return `${minutes} 分钟`
}

// Notification domain types
// Notification channel summary (no token/secret credentials)
export interface NotificationChannelSummary {
  channel: string // herald / ntfy / webhook / telegram
  target: string
}

// Notification event toggles (pass-through of config.yaml notification.events)
export interface NotificationEventRow {
  type: string // service.down / service.up / certificate.expired ...
  enabled: boolean
}

// Notification service status
export interface NotificationStatus {
  enabled: boolean
  channels: NotificationChannelSummary[]
  events: NotificationEventRow[]
}

// Delivery result for a single channel
export interface NotificationSendResult {
  channel: string
  target?: string
  ok: boolean
  error?: string
}

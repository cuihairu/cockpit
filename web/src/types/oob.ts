// ========== Out-of-band fallback redirect orchestration (oob-openwrt-bootstrap.md section C,
// fields aligned with internal/server/api_oob_redirect.go and internal/oob/redirect) ==========

/** Redirect rule spec to push down (server oobRedirectSpec / agent redirect.Spec). */
export interface OobRedirectSpec {
  label: string
  proto: string
  src_zone: string
  dst_zone: string
  src_ip?: string
  dst_ip: string
  src_port?: number
  dst_port: number
  ttl_seconds: number
}

/** Successful apply response: rule name and expiry generated agent-side (expiry encoded into the rule name). */
export interface OobRedirectApplyResult {
  name: string
  expiry: number
  ttl_seconds: number
}

/** Redirect rules currently on the device (ubus fields as-is; name is the display and teardown anchor). */
export interface OobRedirectRule {
  name: string
  [key: string]: unknown
}

export interface OobRedirectListResult {
  redirects: OobRedirectRule[]
}

/** Sweep response: names of cockpit rules actually removed. */
export interface OobRedirectSweepResult {
  removed: string[]
}

// ========== ACME certificate auto-issuance (see acme-design.md) ==========

// A single certificate issuance config (list/detail response view: PEM fields
// never appear in the response; hasPrivateKey marks whether the private key is stored)
export interface AcmeCertView {
  id: number
  domains: string[]
  primaryDomain: string
  caDirectory: 'staging' | 'production'
  status: 'pending' | 'issued' | 'failed'
  hasPrivateKey: boolean
  expiresAt: string
  renewBeforeDays: number
  autoRenew: boolean
  lastRenewAt: number
  lastStatus: 'never' | 'ok' | 'failed'
  lastError: string
  checkedAt: number
  // Deploy targets and status (D14 multi-target, D-2026-10-12-3)
  deployTargets: AcmeDeployTargetView[]
  createdAt: string
  updatedAt: string
}

export interface AcmeDeployTargetView {
  id: number
  certId: number
  agentId: string
  certPath: string
  keyPath: string
  lastDeployAt: number
  lastDeployError: string
}

// Issuance config create/update input params
export interface AcmeCertInput {
  domains: string[]
  caDirectory: 'staging' | 'production'
  autoRenew: boolean
  renewBeforeDays: number
  deployTargets?: { agentId: string; certPath: string; keyPath: string }[]
}

// ACME account info
export interface AcmeAccount {
  registered: boolean
  email?: string
  caDirectory?: string
  registrationURI?: string
}

// DNS provider status from the ACME perspective (D13: semantics diverge from the DNS management page's Cloudflare-only judgment)
export interface AcmeDnsStatus {
  provider: 'cloudflare' | 'dnspod' | 'alidns'
  configured: boolean
}

// Renewal inspection config (server periodically re-signs; 0 = disabled)
export interface AcmeScanConfig {
  scan_interval_seconds: number
  min: number
  max: number
  default: number
  dns?: AcmeDnsStatus
}

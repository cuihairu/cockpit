// ========== DNS management (Cloudflare, see dns-design.md) ==========

// DNS config probe (returns booleans only, no token)
export interface DNSStatus {
  configured: boolean
  provider: string
}

// DNS hosted zones (in_cmdb = whether registered under "Resources -> Domains")
export interface DNSZone {
  id: string
  name: string
  status: string
  name_servers: string[]
  in_cmdb: boolean
}

// Orphan ledger-row summary (dns-design M3 D20): DNS-sourced Domain ledger rows
// whose zone left the provider list; handled by the user via "Remove Registration"
export interface DNSOrphan {
  id: string
  domain: string
  zone_id: string
}

// zones endpoint payload (data + reverse-reconciled orphans)
export interface DNSZonesResult {
  zones: DNSZone[]
  orphans: DNSOrphan[]
}

// DNS records
export interface DNSRecord {
  id: string
  type: string
  name: string
  content: string
  ttl: number
  proxied: boolean
  locked: boolean
}

// Create/update inputs
export interface DNSRecordInput {
  type: string
  name: string
  content: string
  ttl: number
  proxied: boolean
}

// Record paginated result
export interface DNSRecordsPage {
  records: DNSRecord[]
  page: number
  total_pages: number
}

// Batch export result (dns-design M4 D22: portable RecordInput shape, no provider
// id/locked; file feeds directly back as import input, zone set by request URL)
export interface DNSExport {
  zone_id: string
  provider: string
  count: number
  records: DNSRecordInput[]
}

// Per-record import failure detail (M4 D24: with index; one failure does not abort the batch)
export interface DNSImportFailedItem {
  index: number
  name: string
  error: string
}

// Batch import result (created/updated/skipped/failed buckets)
export interface DNSImportResult {
  total: number
  created: number
  updated: number
  skipped: number
  failed: DNSImportFailedItem[]
}

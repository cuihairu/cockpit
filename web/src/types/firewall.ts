// ========== Firewall observation (iptables/nftables read-only snapshot, see firewall-design.md) ==========

// firewall.status rule (allowlist summary: human-readable text + counters)
export interface FirewallRule {
  handle?: number
  text: string
  packets?: number
  bytes?: number
  ownedByCockpit: boolean
}

export interface FirewallChain {
  name: string
  policy?: string
  rules: FirewallRule[]
}

// The nft backend family is inet/ip/ip6; the iptables backend is ipv4/ipv6
export interface FirewallTable {
  family: string
  name: string
  chains: FirewallChain[]
}

// firewall.status return: when available=false, tables is empty and error carries the reason;
// when available=true, error can still be non-empty (best-effort IPv6 failure, over-limit note)
export interface FirewallStatus {
  available: boolean
  backend: string
  backendVersion?: string
  iptablesVariant?: string
  totalRules: number
  tables: FirewallTable[]
  truncated: boolean
  error?: string
}

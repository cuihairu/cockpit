// ========== Overlay networking observation (see overlay-design.md) ==========

// Networking peer node (each tool provides its available field subset)
export interface OverlayPeer {
  id: string
  name?: string
  virtualIps?: string[]
  version?: string
  latencyMs?: number
  online: boolean
  endpoint?: string
  relay?: string
  role?: string
  lastHandshake?: string
}

// Networks joined locally (ZeroTier/Tailscale)
export interface OverlayNetwork {
  id: string
  name?: string
  status?: string
  type?: string
  dev?: string
  online?: boolean
  ips?: string[]
}

// WireGuard interface
export interface OverlayWGInterface {
  name: string
  listenPort?: string
  peerCount: number
  peers: OverlayPeer[]
}

// Observation snapshot of a single networking tool
export interface OverlayTool {
  tool: 'zerotier' | 'tailscale' | 'wireguard' | 'frp'
  status: 'ok' | 'degraded' | 'error' | 'unavailable'
  version?: string
  error?: string
  networks?: OverlayNetwork[]
  peers?: OverlayPeer[]
  interfaces?: OverlayWGInterface[]
  extra?: Record<string, unknown>
}

// overlay.status return
export interface OverlayStatus {
  tools: OverlayTool[]
}

// ========== Overlay local-side management (M3, see overlay-design.md D21-D30) ==========

// Per-tool daemon/systemd unit state (D27); unit field absent on non-systemd platforms
export interface OverlayDaemonTool {
  tool: 'zerotier' | 'tailscale'
  installed: boolean
  missingGuide?: string
  unitExists?: boolean
  active?: boolean
  enabled?: boolean
  version?: string
}

// overlay.daemon return
export interface OverlayDaemonStatus {
  tools: OverlayDaemonTool[]
}

// ========== Overlay cloud management plane (M2, see overlay-design.md D13/D17) ==========

// Virtual-network identity reported by the agent (overlay capability metadata.identity, D15/D16)
export interface OverlayAgentIdentity {
  // zerotier section
  nodeId?: string
  networks?: { id: string; name?: string; status?: string; addresses?: string[] }[]
  // tailscale section
  id?: string
  hostName?: string
  dnsName?: string
  addresses?: string[]
}

// overlay.join/leave response (D26: carries the refreshed status snapshot and
// identity, sparing the frontend a second request)
export interface OverlayChangeResult {
  status: OverlayStatus
  identity?: OverlayAgentIdentity
}

// overlay.service response
export interface OverlayServiceResult {
  tool: string
  unit: string
  action: string
}

// Cloud member (ZeroTier Central); managed = an agent reported the same id identity within the panel (D17)
export interface OverlayCloudMember {
  id: string
  name?: string
  authorized: boolean
  online: boolean
  ips?: string[]
  version?: string
  lastSeen?: string
  managed: boolean
}

// Cloud network and its members
export interface OverlayCloudNetwork {
  id: string
  name?: string
  members: OverlayCloudMember[]
}

// Cloud devices (Tailscale)
export interface OverlayCloudDevice {
  id: string
  name?: string
  addresses?: string[]
  user?: string
  os?: string
  authorized: boolean
  online: boolean
  keyExpiry?: string
  lastSeen?: string
  managed: boolean
}

// GET /api/overlay/cloud return (unconfigured section configured:false, failed section error non-empty)
export interface OverlayCloudStatus {
  zerotier: { configured: boolean; error?: string; networks?: OverlayCloudNetwork[] }
  tailscale: { configured: boolean; tailnet?: string; error?: string; devices?: OverlayCloudDevice[] }
}

// Agent and capability-probe domain types
// Location info: the backend always serializes region/zone at the top level
// (storage.Agent/ComputeInstance); empty string/default = not reported, display side falls back on its own

// Locally open service surface reported by the agent (SSH/RDP/VNC/telnet…)
export interface AgentService {
  protocol: string
  host?: string
  port: number
  name?: string
  running: boolean
  authMethods?: string[]
  detectedAt?: number
}

// Server tags (persisted on the server side)
export interface AgentTagRef {
  id: string
  name: string
  color: string
}

// Agent state
export interface Agent {
  id: string
  region?: string
  zone?: string
  capabilities: Capability[]
  hostname: string
  ip: string
  status: 'online' | 'offline'
  lastSeen: number // Unix seconds (backend LastSeen.Unix())
  // Virtualization info
  virtType?: string  // kvm, vmware, qemu, docker, none
  virtRole?: string  // guest (virtual machine), host (physical machine)
  // Labels (complex types supported)
  labels?: Record<string, unknown>
  // Meta info columns (added 2026-10-02)
  version?: string
  startedAt?: number // Unix seconds, when the agent process started
  osName?: string
  osVersion?: string
  arch?: string
  services?: AgentService[]
  tags?: AgentTagRef[]
}

// Result of one-click offline-agent cleanup (POST /agents/cleanup)
export interface AgentCleanupResult {
  status: string
  removed: string[]
  count: number
}

// Capability definition
export interface Capability {
  type: string
  endpoint?: string
  version?: string
  metadata?: Record<string, unknown>
}

// Docker container info (fields aligned with backend internal/docker/client.go ContainerInfo)
// Note: Go json serialization keeps capitalized-abbreviation naming; Created is a Unix-second timestamp
export interface ContainerInfo {
  ID: string
  Name: string
  Image: string
  ImageID: string
  State: string // running / paused / exited / created etc.
  Status: string // readable status string, e.g. "Up 2 hours"
  Labels: Record<string, string>
  Created: number // Unix-second timestamp
}

// Docker image info (fields aligned with backend internal/docker/client.go ImageInfo)
export interface ImageInfo {
  ID: string
  RepoTags: string[]
  Size: number // bytes
  Created: number // Unix-second timestamp
}

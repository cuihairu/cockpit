// ========== NAS storage observation (see nas-design.md) ==========

// Storage pools: mdadm (/proc/mdstat), ZFS (zpool), LVM (vgs), DSM/TrueNAS vendor pools
export interface NasPool {
  name: string
  kind: 'mdadm' | 'zfs' | 'lvm' | 'dsm' | 'truenas' | 'omv'
  state: 'healthy' | 'degraded' | 'resync' | 'failed' | 'unknown'
  totalGB?: number
  usedGB?: number
  devices?: string[]
  detail?: string
  host?: string // source device: network NAS (M2) fills the target name, empty for local observation
}

// Mount point capacity (df allowlist: real block devices ≥1GB; DSM volumes come from load_info)
export interface NasMount {
  device: string
  mountPath: string
  fsType: string
  totalGB?: number
  usedGB?: number
  host?: string
}

// Network shares (SMB testparm / NFS exportfs / DSM shared folders marked smb)
export interface NasShare {
  protocol: 'smb' | 'nfs'
  name: string
  path: string
  comment?: string
  hosts?: string
  host?: string
}

// nas.status response (agent-local read-only observation, M1 source = linux)
export interface NasStatus {
  available: boolean
  source: string
  pools: NasPool[]
  mounts: NasMount[]
  shares: NasShare[]
}

// Scan config (server-scheduled nas.status + pool/capacity alerts; interval 0 = disabled)
export interface NasScanConfig {
  scan_interval_seconds: number
  min: number
  max: number
  default: number
  usage_warn_percent: number
  usageMin: number
  usageMax: number
}

import {
  CheckCircleOutlined,
  CloseCircleOutlined,
  CloudServerOutlined,
  DesktopOutlined,
  ExclamationCircleOutlined,
} from '@ant-design/icons'
import type * as React from 'react'
import type { Agent } from '@/types'
import type { RemoteProtocol } from '@/services/remote'

// Virtualization type display config
export const virtTypeConfig: Record<
  string,
  { label: string; icon: React.ReactNode; color: string }
> = {
  kvm: { label: 'KVM', icon: <CloudServerOutlined />, color: 'blue' },
  vmware: { label: 'VMware', icon: <CloudServerOutlined />, color: 'green' },
  qemu: { label: 'QEMU', icon: <CloudServerOutlined />, color: 'cyan' },
  xen: { label: 'Xen', icon: <CloudServerOutlined />, color: 'purple' },
  virtualbox: { label: 'VirtualBox', icon: <CloudServerOutlined />, color: 'orange' },
  hyperv: { label: 'Hyper-V', icon: <CloudServerOutlined />, color: 'blue' },
  docker: { label: 'Docker', icon: <CloudServerOutlined />, color: 'blue' },
  lxc: { label: 'LXC', icon: <CloudServerOutlined />, color: 'geekblue' },
  container: { label: '容器', icon: <CloudServerOutlined />, color: 'magenta' },
  none: { label: '物理机', icon: <DesktopOutlined />, color: 'default' },
}

// Get virtualization display info
export const getVirtDisplay = (agent: Agent) => {
  if (agent.virtRole === 'host' || agent.virtType === 'none') {
    return virtTypeConfig.none
  }
  if (agent.virtType && virtTypeConfig[agent.virtType]) {
    return virtTypeConfig[agent.virtType]
  }
  return { label: '未知', icon: <ExclamationCircleOutlined />, color: 'default' }
}

export interface RemoteService {
  protocol: RemoteProtocol
  host: string
  port: number
  name: string
  running: boolean
}

// Extract the remote services available on an Agent: prefer the server-side persisted services field,
// falling back to the capability metadata (same criteria as workbench/services.ts)
export const getRemoteServices = (agent: Agent | null): RemoteService[] => {
  if (!agent) return []
  if (agent.services && agent.services.length > 0) {
    return agent.services
      .filter((svc) => svc.running && svc.port && ['ssh', 'rdp', 'vnc', 'telnet'].includes(svc.protocol))
      .map((svc) => ({
        protocol: svc.protocol as RemoteService['protocol'],
        host: svc.host || '127.0.0.1',
        port: svc.port,
        name: svc.name || `${svc.protocol.toUpperCase()} Server`,
        running: true,
      }))
  }
  if (!agent.capabilities) return []
  const remoteCap = agent.capabilities.find((cap) => cap.type === 'remote-services')
  if (!remoteCap || !remoteCap.metadata) return []

  const services: RemoteService[] = []
  for (const [key, value] of Object.entries(remoteCap.metadata)) {
    if (typeof value === 'object' && value !== null && 'running' in value) {
      const service = value as { host: string; port: number; name: string; running: boolean }
      if (service.running && ['ssh', 'rdp', 'vnc', 'telnet'].includes(key)) {
        services.push({
          protocol: key as RemoteService['protocol'],
          host: service.host || '127.0.0.1',
          port: service.port,
          name: service.name || `${key.toUpperCase()} Server`,
          running: true,
        })
      }
    }
  }
  return services
}

// Status display config
export const statusConfig: Record<
  string,
  { icon: React.ReactNode; color: string; text: string }
> = {
  online: { icon: <CheckCircleOutlined />, color: 'success', text: '在线' },
  offline: { icon: <CloseCircleOutlined />, color: 'default', text: '离线' },
  error: { icon: <ExclamationCircleOutlined />, color: 'error', text: '异常' },
}

// Expiry check (same criteria as the server-side expireStaleAgents, D-2026-10-08-3):
// last_seen older than the threshold means expired -- status is not consulted (the server-side 30s sweep is what
// marks a falsely online agent offline; the UI does not wait for it and reads last_seen directly). expireMinutes<=0 = auto
// expiry disabled, never expires; a missing/0 last_seen counts as not expired (avoids hiding first-frame data).
export const isAgentExpired = (
  agent: Pick<Agent, 'lastSeen'>,
  expireMinutes: number,
): boolean => {
  if (!expireMinutes || expireMinutes <= 0) return false
  const ts = Number(agent.lastSeen)
  if (!ts) return false
  return Date.now() / 1000 - ts > expireMinutes * 60
}

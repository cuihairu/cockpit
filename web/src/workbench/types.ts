import type { RemoteProtocol } from '@/services/remote'

export type WorkbenchTab = 'overview' | 'ssh' | 'rdp' | 'vnc' | 'files' | 'logs'

export type RemoteService = {
  protocol: RemoteProtocol
  host: string
  port: number
  name: string
  running: boolean
  /** Auth methods supported by the SSH server (e.g. ["publickey","password"]; missing means both supported) */
  authMethods?: string[]
}

export type SessionConfig = {
  agentId: string
  host: string
  port: number
  protocol: RemoteProtocol
  title: string
  authMethods?: string[]
}

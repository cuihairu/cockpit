import { useState } from 'react'
import type { RemoteProtocol } from '@/services/remote'

// Remote connection target info
export interface RemoteTarget {
  agentId: string
  host: string
  port: number
  title: string
  protocol?: RemoteProtocol
}

// Unified management of open/close state and target info for the Terminal/Guacamole
// modals (TerminalModal: telnet + SSH fallback entry; GuacamoleModal: rdp/vnc/ssh)
export const useRemoteModals = () => {
  const [terminalVisible, setTerminalVisible] = useState(false)
  const [terminalConfig, setTerminalConfig] = useState<RemoteTarget | null>(null)
  // RDP/VNC/SSH go through the Guacamole gateway (guacd + guacamole-common-js;
  // docs/remote-access-integration-design.md D3 -- telnet keeps the agent channel)
  const [guacVisible, setGuacVisible] = useState(false)
  const [guacConfig, setGuacConfig] = useState<
    (RemoteTarget & { protocol: 'rdp' | 'vnc' | 'ssh' }) | null
  >(null)

  // Route to the matching modal based on protocol
  const open = (protocol: RemoteProtocol, agentId: string, host: string, port: number) => {
    if (protocol === 'rdp' || protocol === 'vnc' || protocol === 'ssh') {
      setGuacConfig({
        agentId,
        host,
        port,
        protocol,
        title: `${protocol.toUpperCase()} - ${host}:${port}`,
      })
      setGuacVisible(true)
    } else {
      setTerminalConfig({
        agentId,
        host,
        port,
        protocol,
        title: `${protocol.toUpperCase()} - ${host}:${port}`,
      })
      setTerminalVisible(true)
    }
  }

  return {
    terminalVisible,
    terminalConfig,
    guacVisible,
    guacConfig,
    setTerminalVisible,
    setGuacVisible,
    open,
  }
}

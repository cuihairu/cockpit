import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Button, Card, Col, Empty, Layout, Row, Space, Tabs, message } from 'antd'
import {
  CodeOutlined,
  DesktopOutlined,
  EyeOutlined,
  FileTextOutlined,
  FolderOpenOutlined,
  SettingOutlined,
} from '@ant-design/icons'
import { api } from '@/services/api'
import FileBrowser from '@/components/FileBrowser'
import TerminalModal from '@/components/TerminalModal'
import GuacamoleModal from '@/components/GuacamoleModal'
import TagManageModal from '@/components/TagManageModal'
import AgentSidebar from '@/workbench/AgentSidebar'
import ConnectionPanel from '@/workbench/ConnectionPanel'
import { PermGuard } from '@/components/PermGuard'
import LogsPanel from '@/workbench/LogsPanel'
import OverviewPanel from '@/workbench/OverviewPanel'
import { getRemoteServices } from '@/workbench/services'
import type { SessionConfig, WorkbenchTab } from '@/workbench/types'

const protocolTabs: Array<{ key: WorkbenchTab; label: string; icon: React.ReactNode }> = [
  { key: 'overview', label: '概览', icon: <SettingOutlined /> },
  { key: 'files', label: '文件', icon: <FolderOpenOutlined /> },
  { key: 'logs', label: '日志', icon: <FileTextOutlined /> },
  { key: 'ssh', label: 'SSH', icon: <CodeOutlined /> },
  { key: 'rdp', label: 'RDP', icon: <DesktopOutlined /> },
  { key: 'vnc', label: 'VNC', icon: <EyeOutlined /> },
]

const Workbench = () => {
  const [selectedAgentId, setSelectedAgentId] = useState('')
  const [query, setQuery] = useState('')
  const [activeTag, setActiveTag] = useState<string | null>(null)
  const [tab, setTab] = useState<WorkbenchTab>('overview')
  const [terminalConfig, setTerminalConfig] = useState<SessionConfig | null>(null)
  const [tagManageOpen, setTagManageOpen] = useState(false)
  // RDP/VNC/SSH go through the Guacamole gateway (guacd + guacamole-common-js, see
  // docs/remote-access-integration-design.md D3); telnet goes through TerminalModal (xterm.js),
  // and the SSH built-in-terminal-via-Agent fallback entry also goes through TerminalModal
  const [guacConfig, setGuacConfig] = useState<SessionConfig | null>(null)

  const { data: agents = [], isFetching: loading, refetch: loadAgents } = useQuery({
    queryKey: ['workbench-agents'],
    queryFn: () => api.getAgents(),
  })

  const refreshAgents = () => {
    void loadAgents()
  }

  // Search (name/ID/IP/region/tag) x tag filter, AND semantics
  const availableTags = useMemo(() => {
    const set = new Set<string>()
    agents.forEach((a) => a.tags?.forEach((t) => set.add(t.name)))
    return Array.from(set).sort()
  }, [agents])

  const filteredAgents = useMemo(() => {
    const keyword = query.trim().toLowerCase()
    return agents.filter((agent) => {
      if (activeTag && !(agent.tags || []).some((t) => t.name === activeTag)) return false
      if (!keyword) return true
      return (
        agent.id.toLowerCase().includes(keyword) ||
        (agent.hostname || '').toLowerCase().includes(keyword) ||
        (agent.ip || '').toLowerCase().includes(keyword) ||
        (agent.region || '').toLowerCase().includes(keyword) ||
        (agent.tags || []).some((t) => t.name.toLowerCase().includes(keyword))
      )
    })
  }, [agents, query, activeTag])

  const effectiveSelectedAgentId = selectedAgentId || filteredAgents[0]?.id || ''
  const selectedAgent = filteredAgents.find((agent) => agent.id === effectiveSelectedAgentId) || null
  const remoteServices = useMemo(() => getRemoteServices(selectedAgent), [selectedAgent])

  // Only show protocol buttons this machine actually exposes - buttons vanish with the heartbeat cycle once SSH/RDP/VNC are closed
  const visibleProtocolTabs = useMemo(
    () =>
      protocolTabs.filter((item) => {
        if (item.key === 'overview' || item.key === 'files' || item.key === 'logs') return true
        return remoteServices.some((svc) => svc.protocol === item.key)
      }),
    [remoteServices],
  )

  const openConnection = (protocol: WorkbenchTab) => {
    setTab(protocol)
    if (!selectedAgent) {
      message.warning('请先选择一台服务器')
      return
    }
    if (protocol === 'overview') return
    if (protocol === 'files' || protocol === 'logs') return // embedded in the tab content

    const service = remoteServices.find((item) => item.protocol === protocol)
    if (!service) {
      message.warning(`未检测到可用的 ${protocol.toUpperCase()} 服务`)
      return
    }

    // All three remote-control tabs (ssh/rdp/vnc) go through the Guacamole gateway where guacd
    // terminates the protocol; the agent only forwards TCP (no special capability needed);
    // egress policy and auditing stay on the server side (D3/D4). The WorkbenchTab parameter
    // type of openConnection does not include telnet, so there is no second branch routing to
    // TerminalModal here - telnet has an entry only on the Agents page (still via useRemoteModals)
    const config: SessionConfig = {
      agentId: selectedAgent.id,
      host: service.host,
      port: service.port,
      protocol: service.protocol,
      title: `${service.protocol.toUpperCase()} - ${selectedAgent.hostname || selectedAgent.id}`,
    }

    setGuacConfig(config)
  }

  // SSH fallback entry: when guacd is unavailable or a character-terminal experience is needed,
  // connect directly via agent-side x/crypto/ssh + xterm.js (docs/remote-access-integration-design.md D4)
  const openAgentTerminal = () => {
    if (!selectedAgent) {
      message.warning('请先选择一台服务器')
      return
    }
    const service = remoteServices.find((item) => item.protocol === 'ssh')
    if (!service) {
      message.warning('未检测到可用的 SSH 服务')
      return
    }
    setTerminalConfig({
      agentId: selectedAgent.id,
      host: service.host,
      port: service.port,
      protocol: service.protocol,
      title: `SSH (Agent) - ${selectedAgent.hostname || selectedAgent.id}`,
      authMethods: service.authMethods,
    })
  }

  return (
    <Layout style={{ minHeight: 'calc(100vh - 120px)', background: 'transparent' }}>
      <Row gutter={16} style={{ flex: 1 }}>
        <Col xs={24} lg={7} xl={6} style={{ display: 'flex' }}>
          <AgentSidebar
            agents={filteredAgents}
            loading={loading}
            query={query}
            selectedAgentId={effectiveSelectedAgentId}
            onQueryChange={setQuery}
            onRefresh={refreshAgents}
            onSelect={setSelectedAgentId}
            availableTags={availableTags}
            activeTag={activeTag}
            onTagFilter={setActiveTag}
            onManageTags={() => setTagManageOpen(true)}
          />
        </Col>

        <Col xs={24} lg={17} xl={18} style={{ display: 'flex' }}>
          <Card title={selectedAgent ? selectedAgent.hostname || selectedAgent.id : '工作台'} style={{ width: '100%' }}>
            <Space style={{ marginBottom: 16 }} wrap>
              <PermGuard perm="terminal:write">
                {visibleProtocolTabs.map((item) => (
                  <Button
                    key={item.key}
                    icon={item.icon}
                    type={tab === item.key ? 'primary' : 'default'}
                    onClick={() => openConnection(item.key)}
                  >
                    {item.label}
                  </Button>
                ))}
              </PermGuard>
            </Space>

            <Tabs
              activeKey={tab}
              onChange={(key) => setTab(key as WorkbenchTab)}
              items={[
                {
                  key: 'overview',
                  label: '概览',
                  children: <OverviewPanel agent={selectedAgent} />,
                },
                {
                  key: 'files',
                  label: '文件',
                  children: selectedAgent ? (
                    <FileBrowser agentId={selectedAgent.id} />
                  ) : (
                    <Empty description="暂无可用 Agent" />
                  ),
                },
                {
                  key: 'logs',
                  label: '日志',
                  children: selectedAgent ? (
                    <LogsPanel agentId={selectedAgent.id} />
                  ) : (
                    <Empty description="暂无可用 Agent" />
                  ),
                },
                ...(remoteServices.some((item) => item.protocol === 'ssh')
                  ? [{
                      key: 'ssh',
                      label: 'SSH',
                      children: (
                        <ConnectionPanel
                          protocol="ssh"
                          service={remoteServices.find((item) => item.protocol === 'ssh')}
                          onConnect={() => openConnection('ssh')}
                          onFallback={openAgentTerminal}
                          fallbackLabel="内置终端（经 Agent）"
                        />
                      ),
                    }]
                  : []),
                ...(remoteServices.some((item) => item.protocol === 'rdp')
                  ? [{
                      key: 'rdp',
                      label: 'RDP',
                      children: (
                        <ConnectionPanel
                          protocol="rdp"
                          service={remoteServices.find((item) => item.protocol === 'rdp')}
                          onConnect={() => openConnection('rdp')}
                        />
                      ),
                    }]
                  : []),
                ...(remoteServices.some((item) => item.protocol === 'vnc')
                  ? [{
                      key: 'vnc',
                      label: 'VNC',
                      children: (
                        <ConnectionPanel
                          protocol="vnc"
                          service={remoteServices.find((item) => item.protocol === 'vnc')}
                          onConnect={() => openConnection('vnc')}
                        />
                      ),
                    }]
                  : []),
              ]}
            />
          </Card>
        </Col>
      </Row>

      {tagManageOpen && (
        <TagManageModal visible={tagManageOpen} onClose={() => setTagManageOpen(false)} onChanged={refreshAgents} />
      )}

      {terminalConfig && (
        <TerminalModal
          visible={Boolean(terminalConfig)}
          onClose={() => setTerminalConfig(null)}
          agentId={terminalConfig.agentId}
          host={terminalConfig.host}
          port={terminalConfig.port}
          protocol={terminalConfig.protocol}
          title={terminalConfig.title}
          authMethods={terminalConfig.authMethods}
        />
      )}

      {guacConfig && (guacConfig.protocol === 'rdp' || guacConfig.protocol === 'vnc' || guacConfig.protocol === 'ssh') && (
        <GuacamoleModal
          visible={Boolean(guacConfig)}
          onClose={() => setGuacConfig(null)}
          agentId={guacConfig.agentId}
          host={guacConfig.host}
          port={guacConfig.port}
          protocol={guacConfig.protocol}
          title={guacConfig.title}
        />
      )}
    </Layout>
  )
}

export default Workbench

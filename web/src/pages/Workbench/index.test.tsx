import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import Workbench from './index'
import type { Agent } from '@/types'

// Workbench: agent selection and filtering / openConnection three-protocol dispatch /
// warning when no agent and no services / Tab panel mounting
// (AgentSidebar/FileBrowser/LogsPanel/OverviewPanel/the three Modals have their own tests, mocked as stubs)

const apiMock = vi.hoisted(() => ({ getAgents: vi.fn() }))
vi.mock('@/services/api', () => ({ api: apiMock }))
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => true }))

const opened = vi.hoisted(() => ({ titles: [] as string[] }))
vi.mock('@/components/TerminalModal', () => ({
  default: (props: { title?: string; onClose?: () => void }) => {
    opened.titles.push(`terminal:${props.title}`)
    return (
      <div data-testid="terminal-modal">
        <button onClick={props.onClose}>close-terminal</button>
      </div>
    )
  },
}))
vi.mock('@/components/GuacamoleModal', () => ({
  default: (props: { title?: string; protocol?: string; onClose?: () => void }) => {
    opened.titles.push(`guac:${props.protocol}:${props.title}`)
    return (
      <div data-testid="guac-modal">
        <button onClick={props.onClose}>close-guac</button>
      </div>
    )
  },
}))
vi.mock('@/components/FileBrowser', () => ({
  default: ({ agentId }: { agentId: string }) => <div data-testid="file-browser">{agentId}</div>,
}))
vi.mock('@/workbench/AgentSidebar', () => ({
  default: ({
    agents,
    selectedAgentId,
    onQueryChange,
    onRefresh,
    onSelect,
  }: {
    agents: Agent[]
    selectedAgentId: string
    onQueryChange: (q: string) => void
    onRefresh: () => void
    onSelect: (id: string) => void
  }) => (
    <div>
      <div data-testid="sidebar-count">{agents.length}</div>
      <div data-testid="sidebar-selected">{selectedAgentId}</div>
      <input
        aria-label="sidebar-query"
        onChange={(e) => onQueryChange(e.target.value)}
      />
      <button onClick={onRefresh}>refresh-agents</button>
      {agents.map((a) => (
        <button key={a.id} onClick={() => onSelect(a.id)}>
          pick-{a.hostname}
        </button>
      ))}
    </div>
  ),
}))
vi.mock('@/workbench/ConnectionPanel', () => ({
  default: ({
    protocol,
    onConnect,
    onFallback,
  }: {
    protocol: string
    onConnect: () => void
    onFallback?: () => void
  }) => (
    <div>
      <button onClick={onConnect} data-testid={`panel-${protocol}`}>
        connect-{protocol}
      </button>
      {onFallback && (
        <button onClick={onFallback} data-testid={`panel-${protocol}-fallback`}>
          fallback-{protocol}
        </button>
      )}
    </div>
  ),
}))
vi.mock('@/workbench/OverviewPanel', () => ({
  default: ({ agent }: { agent: Agent | null }) => (
    <div data-testid="overview">{agent?.id ?? 'none'}</div>
  ),
}))
vi.mock('@/workbench/LogsPanel', () => ({
  default: ({ agentId }: { agentId: string }) => <div data-testid="logs-panel">{agentId}</div>,
}))

const msgWarning = vi.spyOn(message, 'warning')

const agents = [
  {
    id: 'ag-1',
    hostname: 'web-01',
    ip: '10.0.0.1',
    region: 'cn-bj',
    status: 'online',
    lastSeen: '0',
    capabilities: [
      {
        type: 'remote-services',
        metadata: {
          ssh: { host: '10.0.0.1', port: 22, name: 'SSH', running: true },
          vnc: { host: '10.0.0.1', port: 5900, name: 'VNC', running: true },
        },
      },
    ],
  },
  {
    id: 'ag-2',
    hostname: 'db-01',
    ip: '10.0.0.2',
    region: 'us-la',
    status: 'online',
    lastSeen: '0',
    capabilities: [],
  },
] as unknown as Agent[]

const renderPage = (data: Agent[] = agents) => {
  apiMock.getAgents.mockResolvedValue(data)
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <Workbench />
    </QueryClientProvider>,
  )
}

describe('Workbench', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    opened.titles = []
    apiMock.getAgents.mockReset()
  })

  it('无 agent：卡片回退标题、协议入口随服务面为空而不渲染、内嵌面板 Empty', async () => {
    renderPage([])
    expect(await screen.findByText('工作台')).toBeInTheDocument()
    // no agent => empty service surface => none of the SSH/RDP/VNC buttons render (protocol entries only show
    // actually open services), leaving only the three persistent Tabs: overview/files/logs
    expect(screen.queryByRole('button', { name: /SSH/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /RDP/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /VNC/ })).not.toBeInTheDocument()
    // files/logs Tab embedded panels take the Empty branch (Tabs lazy-mount, rendered only after activation)
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /文\s*件/ }))
    })
    expect(await screen.findByText('暂无可用 Agent')).toBeInTheDocument()
  })

  it('默认选中首个 Agent：概览渲染；切文件/日志 Tab 挂载对应面板', async () => {
    renderPage()
    expect(await screen.findByText('web-01')).toBeInTheDocument() // Card title
    expect(screen.getByTestId('overview')).toHaveTextContent('ag-1')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /文\s*件/ }))
    })
    expect(await screen.findByTestId('file-browser')).toHaveTextContent('ag-1')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /日\s*志/ }))
    })
    expect(await screen.findByTestId('logs-panel')).toHaveTextContent('ag-1')
  })

  it('侧栏搜索过滤并支持切换选中', async () => {
    renderPage()
    await screen.findByText('web-01')
    fireEvent.change(screen.getByLabelText('sidebar-query'), { target: { value: 'db' } })
    expect(screen.getByTestId('sidebar-count')).toHaveTextContent('1')
    fireEvent.click(screen.getByText('pick-db-01'))
    expect(screen.getByTestId('sidebar-selected')).toHaveTextContent('ag-2')
    expect(screen.getByTestId('overview')).toHaveTextContent('ag-2')
  })

  it('SSH/VNC 有服务时分流 Guacamole Modal（三协议统一栈）；无服务协议入口不渲染', async () => {
    renderPage()
    await screen.findByText('web-01')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /SSH/ }))
    })
    await screen.findByTestId('guac-modal')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /VNC/ }))
    })
    await screen.findByTestId('guac-modal')
    expect(opened.titles).toEqual(expect.arrayContaining([
      'guac:ssh:SSH - web-01',
      'guac:vnc:VNC - web-01',
    ]))
    // ag-1 service surface only has ssh/vnc: the RDP button is filtered out by protocol entries, not clickable at all,
    // so it can never open a guac modal either (the click-time "no available RDP service" warning was replaced by
    // the visibleProtocolTabs pre-filter; the same warning inside openConnection remains as defense only)
    expect(screen.queryByRole('button', { name: /RDP/ })).not.toBeInTheDocument()
    expect(opened.titles.filter((t) => t.startsWith('guac:rdp:'))).toEqual([])
  })

  it('概览/文件/日志按钮只切 Tab 不弹窗', async () => {
    renderPage()
    await screen.findByText('web-01')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /概\s*览/ }))
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /日\s*志/ }))
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /文\s*件/ }))
    })
    expect(msgWarning).not.toHaveBeenCalled()
    expect(document.querySelector('.ant-tabs-tab-active')?.textContent).toContain('文件')
  })

  it('侧栏刷新重查 Agent；Tabs 栏切换走 onChange', async () => {
    renderPage()
    await screen.findByText('web-01')
    const before = apiMock.getAgents.mock.calls.length
    fireEvent.click(screen.getByText('refresh-agents'))
    await waitFor(() => expect(apiMock.getAgents.mock.calls.length).toBeGreaterThan(before))
    // click the Tabs bar directly (onChange -> setTab)
    fireEvent.click(screen.getByRole('tab', { name: '日志' }))
    expect(document.querySelector('.ant-tabs-tab-active')?.textContent).toContain('日志')
  })

  it('搜索按 id/ip/region 命中；缺 hostname/ip 的 agent 不炸', async () => {
    renderPage([
      {
        id: 'ag-1', hostname: 'web-01', ip: '10.0.0.1', region: 'cn-bj', status: 'online', lastSeen: '0',
        capabilities: [],
      },
      {
        id: 'special-id', status: 'online', lastSeen: '0', capabilities: [],
      },
    ] as unknown as Agent[])
    await screen.findByText('web-01')
    // matched by id (case normalized)
    fireEvent.change(screen.getByLabelText('sidebar-query'), { target: { value: 'SPECIAL' } })
    expect(screen.getByTestId('sidebar-count')).toHaveTextContent('1')
    // matched by ip
    fireEvent.change(screen.getByLabelText('sidebar-query'), { target: { value: '10.0.0' } })
    expect(screen.getByTestId('sidebar-count')).toHaveTextContent('1')
    // matched by region
    fireEvent.change(screen.getByLabelText('sidebar-query'), { target: { value: 'cn-bj' } })
    expect(screen.getByTestId('sidebar-count')).toHaveTextContent('1')
    // no match
    fireEvent.change(screen.getByLabelText('sidebar-query'), { target: { value: 'zzz' } })
    expect(screen.getByTestId('sidebar-count')).toHaveTextContent('0')
  })

  it('RDP 有服务时开 GuacamoleModal；面板 connect 按钮分流三协议；关闭各自 Modal', async () => {
    renderPage([
      {
        id: 'ag-1',
        hostname: '', // empty hostname -> title/session name falls back to id
        ip: '10.0.0.1',
        region: 'cn-bj',
        status: 'online',
        lastSeen: '0',
        capabilities: [
          {
            type: 'remote-services',
            metadata: {
              ssh: { host: '10.0.0.1', port: 22, name: 'SSH', running: true },
              rdp: { host: '10.0.0.1', port: 3389, name: 'RDP', running: true },
              vnc: { host: '10.0.0.1', port: 5900, name: 'VNC', running: true },
            },
          },
          // unknown/legacy capability has no effect on entries (web does no capability pre-blocking)
          { type: 'rdp-client' },
        ],
      },
    ] as unknown as Agent[])
    // empty hostname falls back to agent id as the card title
    await waitFor(() =>
      expect(document.querySelector('.ant-card-head-title')?.textContent).toContain('ag-1'))
    await screen.findByTestId('overview')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /RDP/ }))
    })
    await screen.findByTestId('guac-modal')
    expect(opened.titles).toEqual(expect.arrayContaining(['guac:rdp:RDP - ag-1']))
    fireEvent.click(screen.getByText('close-guac'))
    await waitFor(() => expect(screen.queryByTestId('guac-modal')).toBeNull())
    // connect button of the RDP Tab panel (ConnectionPanel onConnect -> openConnection('rdp'))
    await act(async () => {
      fireEvent.click(screen.getByTestId('panel-rdp'))
    })
    await screen.findByTestId('guac-modal')
    fireEvent.click(screen.getByText('close-guac'))
    await waitFor(() => expect(screen.queryByTestId('guac-modal')).toBeNull())
    // SSH/VNC panel connect buttons (mounted after switching Tabs): the SSH main entry goes through Guacamole,
    // the fallback entry (via Agent) goes through TerminalModal
    fireEvent.click(screen.getByRole('tab', { name: 'SSH' }))
    await act(async () => {
      fireEvent.click(await screen.findByTestId('panel-ssh'))
    })
    await screen.findByTestId('guac-modal')
    fireEvent.click(screen.getByText('close-guac'))
    await waitFor(() => expect(screen.queryByTestId('guac-modal')).toBeNull())
    await act(async () => {
      fireEvent.click(await screen.findByTestId('panel-ssh-fallback'))
    })
    await screen.findByTestId('terminal-modal')
    expect(opened.titles).toEqual(expect.arrayContaining(['terminal:SSH (Agent) - ag-1']))
    fireEvent.click(screen.getByText('close-terminal'))
    await waitFor(() => expect(screen.queryByTestId('terminal-modal')).toBeNull())
    fireEvent.click(screen.getByRole('tab', { name: 'VNC' }))
    await act(async () => {
      fireEvent.click(await screen.findByTestId('panel-vnc'))
    })
    await screen.findByTestId('guac-modal')
    fireEvent.click(screen.getByText('close-guac'))
    await waitFor(() => expect(screen.queryByTestId('guac-modal')).toBeNull())
    expect(msgWarning).not.toHaveBeenCalled()
  })

  it('RDP 入口走 GuacamoleModal（guacd 终结协议，agent 无需特殊 capability）', async () => {
    msgWarning.mockClear()
    renderPage([
      {
        id: 'ag-stub',
        hostname: 'stub-host',
        ip: '10.0.0.1',
        region: 'cn-bj',
        status: 'online',
        lastSeen: '0',
        capabilities: [
          {
            type: 'remote-services',
            metadata: {
              rdp: { host: '10.0.0.1', port: 3389, name: 'RDP', running: true },
            },
          },
          // agent lacking a special capability does not affect the entry either: connect capability lives on the guacd side
        ],
      },
    ] as unknown as Agent[])
    // wait for the agent list to be ready (otherwise selectedAgent is empty and the "select a server first" branch runs)
    await waitFor(() => expect(screen.getByTestId('overview')).toHaveTextContent('ag-stub'))
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /RDP/ }))
    })
    // Guacamole path: the protocol is terminated by guacd, so the agent-side shape check no longer pre-blocks
    expect(msgWarning).not.toHaveBeenCalled()
    await screen.findByTestId('guac-modal')
  })
})

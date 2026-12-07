import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import Firewall from './index'
import type { Agent, FirewallChain, FirewallStatus, FirewallTable } from '@/types'

// Firewall (observability): three render states (no-capability empty state / available=false explainer /
// normal overview + rule detail), truncated Alert, default policy badges, cockpit rule tagging

const apiMock = vi.hoisted(() => ({
  getAgents: vi.fn(),
  getFirewallStatus: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

const mkAgent = (id: string, hostname: string, fw = true): Agent =>
  ({
    id,
    hostname,
    ip: '1.2.3.4',
    status: 'online',
    lastSeen: '0',
    capabilities: fw ? [{ type: 'firewall' }] : [{ type: 'files' }],
  }) as unknown as Agent

const nftStatus: FirewallStatus = {
  available: true,
  backend: 'nftables',
  backendVersion: 'nft 1.0.9',
  totalRules: 2,
  tables: [
    {
      family: 'inet',
      name: 'filter',
      chains: [
        {
          name: 'input',
          policy: 'accept',
          rules: [
            { handle: 12, text: 'tcp dport 9000 accept', packets: 123, bytes: 4567, ownedByCockpit: false },
            { handle: 13, text: 'tcp dport 22 accept # cockpit:allow-ssh', ownedByCockpit: true },
          ],
        },
        { name: 'forward', policy: 'drop', rules: [] },
      ],
    },
  ],
  truncated: false,
}

const renderPage = (statusImpl?: (id: string) => Promise<FirewallStatus>, agents?: Agent[]) => {
  apiMock.getAgents.mockResolvedValue(agents ?? [mkAgent('ag-1', 'web-01')])
  apiMock.getFirewallStatus.mockImplementation(
    statusImpl ?? (() => Promise.resolve(nftStatus)),
  )
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <Firewall />
    </QueryClientProvider>,
  )
}

// overview rows render after async fetch: wait for the row before doing sync assertions
const panelHeader = (name: string) =>
  Array.from(document.querySelectorAll('.ant-collapse-header')).find(
    (h) => h.textContent === name) as HTMLElement

describe('Firewall', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('正常态：总览行（后端/版本/规则数/默认策略徽标），truncated=false 无告警', async () => {
    renderPage()
    // overview row appears (after the async query resolves); web-01 shows in both overview row and panel header
    expect(await screen.findByText('nftables')).toBeInTheDocument()
    expect((await screen.findAllByText('web-01')).length).toBeGreaterThan(0)
    expect(screen.getByText('nft 1.0.9')).toBeInTheDocument()
    expect(screen.getByText('2')).toBeInTheDocument() // total rule count
    expect(screen.getByText('input accept')).toBeInTheDocument()
    expect(screen.getByText('forward drop')).toBeInTheDocument()
    expect(screen.getByText('正常')).toBeInTheDocument()
    // truncated=false renders no page-top alert
    expect(screen.queryByText(/规则集过大/)).toBeNull()
  })

  it('iptables 后端：变体标注 + 部分读取提示（error 非空）+ 面板规则明细', async () => {
    renderPage(() =>
      Promise.resolve({
        available: true,
        backend: 'iptables',
        iptablesVariant: 'nf_tables',
        totalRules: 1,
        tables: [
          {
            family: 'ipv4',
            name: 'filter',
            chains: [
              {
                name: 'INPUT',
                policy: 'ACCEPT',
                rules: [{ text: '-p tcp -m tcp --dport 9000 -j ACCEPT', ownedByCockpit: false }],
              },
            ],
          },
        ],
        truncated: false,
        error: 'ip6tables: exit 4',
      }),
    )
    expect(await screen.findByText('iptables')).toBeInTheDocument()
    expect(screen.getByText('nf_tables')).toBeInTheDocument()
    expect(screen.getByText('input accept')).toBeInTheDocument() // upper case normalized
    expect(screen.getByText('部分读取')).toBeInTheDocument()
    // expand panel: error explainer + rule detail
    fireEvent.click(panelHeader('web-01'))
    expect(await screen.findByText('-p tcp -m tcp --dport 9000 -j ACCEPT')).toBeInTheDocument()
    expect(await screen.findByText('ip6tables: exit 4')).toBeInTheDocument()
  })

  it('available=false：说明态（error 原因），总览状态列提示不可读', async () => {
    renderPage(() =>
      Promise.resolve({
        available: false,
        backend: 'iptables',
        totalRules: 0,
        tables: [],
        truncated: false,
        error: 'iptables-save: Permission denied (you must be root)',
      }),
    )
    // overview row status column (appears async)
    expect(await screen.findByText(/不可读/)).toBeInTheDocument()
    // panel explainer state
    fireEvent.click(panelHeader('web-01'))
    expect(await screen.findByText(/防火墙规则集不可读（iptables）/)).toBeInTheDocument()
    // Permission denied shows in both the overview status column and the panel explainer (two places)
    expect((await screen.findAllByText(/Permission denied/)).length).toBeGreaterThan(0)
  })

  it('truncated=true：页顶 Alert 提示 4MB 截断', async () => {
    renderPage(() => Promise.resolve({ ...nftStatus, truncated: true }))
    expect(await screen.findByText('web-01 规则集过大，仅显示前 4MB')).toBeInTheDocument()
  })

  it('截断 meta-only（tables 空 + error）：面板显示 error 说明而非误报规则集为空', async () => {
    renderPage(() =>
      Promise.resolve({
        available: true,
        backend: 'nftables',
        backendVersion: 'nftables 1.0.6',
        totalRules: 20000,
        tables: [],
        truncated: true,
        error: 'ruleset output 7698112 bytes exceeds 4194304 limit, summary only',
      }),
    )
    expect((await screen.findAllByText('web-01')).length).toBeGreaterThan(0)
    fireEvent.click(panelHeader('web-01'))
    expect(
      await screen.findByText(/ruleset output 7698112 bytes exceeds 4194304 limit/),
    ).toBeInTheDocument()
    expect(screen.queryByText('规则集为空（未配置任何规则）')).not.toBeInTheDocument()
  })

  it('无防火墙主机：空态且不发状态查询', async () => {
    renderPage(undefined, [mkAgent('ag-9', 'win-01', false)])
    expect(
      await screen.findByText('暂无带防火墙工具的在线主机——装有 nftables 或 iptables 的 Linux 主机运行 Agent 即可'),
    ).toBeInTheDocument()
    expect(apiMock.getFirewallStatus).not.toHaveBeenCalled()
  })

  it('cockpit 名下规则带标注', async () => {
    renderPage()
    // wait for the panel header to render before expanding
    expect((await screen.findAllByText('web-01')).length).toBeGreaterThan(0)
    fireEvent.click(panelHeader('web-01'))
    expect(await screen.findByText('cockpit')).toBeInTheDocument()
    expect(await screen.findByText('tcp dport 9000 accept')).toBeInTheDocument()
  })

  it('策略去重（跨表同名基础链取首个）/计数列/非常规策略/无基础链占位', async () => {
    // ag-a: inet/ip tables both have input -- dedup shows only the first; output queue uses the default badge;
    // rules carry counters to verify the packets/bytes column
    const dedupStatus = (): FirewallStatus => ({
      available: true,
      backend: 'nftables',
      totalRules: 1,
      tables: [
        {
          family: 'inet',
          name: 'filter',
          chains: [
            {
              name: 'input',
              policy: 'accept',
              rules: [{ text: 'tcp dport 22 accept', packets: 5, bytes: 10, ownedByCockpit: false }],
            },
            { name: 'output', policy: 'queue', rules: [] },
            { name: 'sanction', rules: [] },
          ],
        },
        { family: 'ip', name: 'filter', chains: [{ name: 'input', policy: 'drop', rules: [] }] },
      ],
      truncated: false,
    })
    // ag-b: only custom chains (prerouting has no policy) -> default policy column placeholder —
    const noBaseStatus: FirewallStatus = {
      available: true,
      backend: 'nftables',
      totalRules: 0,
      tables: [{ family: 'inet', name: 'raw', chains: [{ name: 'prerouting', rules: [] }] }],
      truncated: false,
    }
    renderPage((id) => Promise.resolve(id === 'ag-1' ? dedupStatus() : noBaseStatus), [
      mkAgent('ag-1', 'web-01'),
      mkAgent('ag-2', 'db-01'),
    ])
    // overview first: dedup / unusual policy / no-base-chain placeholder
    expect(await screen.findByText('input accept')).toBeInTheDocument()
    expect(screen.getAllByText('input accept')).toHaveLength(1) // ip/filter input drop deduped away
    expect(screen.getByText('output queue')).toBeInTheDocument()
    expect(screen.getAllByText('—').length).toBeGreaterThan(0) // ag-2 no base chain placeholder
    // counters column is inside the panel: expand ag-1
    fireEvent.click(panelHeader('web-01'))
    expect(await screen.findByText('5 / 10')).toBeInTheDocument()
  })

  it('面板获取失败提示 + available=false 无后端时的回退文案', async () => {
    renderPage(
      (id) =>
        id === 'ag-1'
          ? Promise.reject(new Error('connection refused'))
          : Promise.resolve({
              available: false,
              backend: '',
              totalRules: 0,
              tables: [],
              truncated: false,
            }),
      [mkAgent('ag-1', 'web-01'), mkAgent('ag-2', 'db-01')],
    )
    // wait for the panel header to render before expanding
    expect((await screen.findAllByText('web-01')).length).toBeGreaterThan(0)
    // panel query failed -> per-host message
    fireEvent.click(panelHeader('web-01'))
    expect(await screen.findByText('该主机防火墙状态获取失败')).toBeInTheDocument()
    // available=false and no backend/error -> generic fallback explainer
    fireEvent.click(panelHeader('db-01'))
    expect(await screen.findByText('防火墙规则集不可读')).toBeInTheDocument()
    expect(
      await screen.findByText('Agent 需以 root 运行才能读取防火墙规则集'),
    ).toBeInTheDocument()
  })

  it('空规则集/缺 chains/rules 字段回退/空规则文本占位/离线与无主机名 agent', async () => {
    // ag-1: available but tables empty -> panel empty state; includes a table missing chains, a chain missing rules, an empty text rule
    const sparse: FirewallStatus = {
      available: true,
      backend: 'iptables',
      totalRules: 1,
      tables: [
        { family: 'ipv4', name: 'mangle', chains: undefined as unknown as FirewallTable['chains'] },
        {
          family: 'ipv4',
          name: 'filter',
          chains: [{ name: 'INPUT', rules: undefined as unknown as FirewallChain['rules'] }, { name: 'FORWARD', rules: [{ text: '', ownedByCockpit: false }] }],
        },
      ],
      truncated: false,
    }
    // ag-2: offline (capability present but still excluded); ag-3: no hostname (falls back to id display)
    const offlineAgent = { ...mkAgent('ag-2', 'gone-01'), status: 'offline' } as Agent
    const noHostAgent = { ...mkAgent('ag-3', ''), status: 'online' } as Agent
    renderPage(
      (id) =>
        Promise.resolve(id === 'ag-1' ? sparse : { ...nftStatus, tables: [] }),
      [mkAgent('ag-1', 'web-01'), offlineAgent, noHostAgent],
    )
    // offline agent excluded from panel and overview
    expect(await screen.findByText('nftables')).toBeInTheDocument()
    expect(screen.queryByText('gone-01')).toBeNull()
    // agent without hostname falls back to id
    expect(screen.getAllByText('ag-3').length).toBeGreaterThan(0)
    // expand panel: empty chain placeholder and empty rule text placeholder
    fireEvent.click(panelHeader('web-01'))
    expect(await screen.findByText('0 条规则')).toBeInTheDocument() // rules missing -> 0
    expect(await screen.findByText('（无表达式）')).toBeInTheDocument()
    expect(screen.getAllByText('空链').length).toBeGreaterThan(0)
    // empty ruleset panel (tables empty -> Empty prompt)
    fireEvent.click(panelHeader('ag-3'))
    expect(await screen.findByText('规则集为空（未配置任何规则）')).toBeInTheDocument()
  })
})

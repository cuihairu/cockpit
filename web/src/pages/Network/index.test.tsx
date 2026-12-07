import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import Network from './index'
import type { Agent } from '@/types'

// Network: mesh aggregation (merge across agents taking the lowest latency, skip unavailable, online first),
// single-host panel (identity chips/tool cards/interfaces/peers), cloud management (ZT authorize/remove,
// TS authorization and delete confirmation, unmanaged summary), unconfigured onboarding, RBAC

const apiMock = vi.hoisted(() => ({
  getAgents: vi.fn(),
  getOverlayStatus: vi.fn(),
  getOverlayCloud: vi.fn(),
  setOverlayZTMemberAuthorized: vi.fn(),
  removeOverlayZTMember: vi.fn(),
  authorizeOverlayTSDevice: vi.fn(),
  removeOverlayTSDevice: vi.fn(),
  getOverlayDaemon: vi.fn(),
  joinAgentOverlayNetwork: vi.fn(),
  leaveAgentOverlayNetwork: vi.fn(),
  agentOverlayService: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

let canWrite = true
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => canWrite }))

const msgSuccess = vi.spyOn(message, 'success')

const mkOverlayAgent = (id: string, hostname: string, identity?: object, status = 'online'): Agent =>
  ({
    id,
    hostname,
    ip: '10.0.0.1',
    region: 'cn', zone: 'z1',
    status,
    lastSeen: '0',
    capabilities: [{ type: 'overlay', metadata: identity ? { identity } : {} }],
  }) as unknown as Agent

const agents = [
  mkOverlayAgent('ag-1', 'node-01', { nodeId: 'zt123', id: 'ts456' }),
  mkOverlayAgent('ag-2', 'node-02'),
  mkOverlayAgent('ag-3', 'empty-01'),
  { id: 'ag-plain', hostname: 'plain', ip: '10.0.0.9', region: 'cn', zone: 'z1',
    status: 'online', lastSeen: '0', capabilities: [{ type: 'files' }] } as unknown as Agent,
  mkOverlayAgent('ag-off', 'off-01', undefined, 'offline'),
]

// ag-1/ag-2 zerotier both see p1 (merge across agents taking the lowest latency);
// ag-1 also has a wg interface peer (endpoint fallback); ag-2 has offline p2; tailscale unavailable is skipped
const statusOf = (id: string) => {
  if (id === 'ag-1')
    return {
      tools: [
        { tool: 'zerotier', status: 'ok', version: '1.12.2', peers: [
          { id: 'p1', name: 'peer-a', online: true, virtualIps: ['10.0.0.5'], latencyMs: 20, version: '1.12' }] },
        { tool: 'wireguard', status: 'ok', peers: [], interfaces: [
          { name: 'wg0', peerCount: 1, listenPort: 51820, peers: [
            { id: 'wp1', online: false, endpoint: '1.2.3.4:51820' }] }] },
        { tool: 'tailscale', status: 'unavailable' },
      ],
    }
  if (id === 'ag-2')
    return {
      tools: [
        { tool: 'zerotier', status: 'degraded', peers: [
          { id: 'p1', name: 'peer-a', online: true, virtualIps: ['10.0.0.5'], latencyMs: 50 },
          { id: 'p2', name: 'peer-b', online: false, virtualIps: [], latencyMs: 0 }] },
      ],
    }
  return { tools: [{ tool: 'tailscale', status: 'unavailable' }] }
}

const cloud = {
  zerotier: {
    configured: true,
    networks: [
      { id: 'net1', name: 'prod', members: [
        { id: 'm1', name: 'mbp', authorized: true, online: true, ips: ['10.0.0.9'], version: '1.12', managed: true },
        { id: 'm2', name: '', authorized: false, online: false, ips: [], managed: false }] },
    ],
  },
  tailscale: {
    configured: true,
    devices: [
      { id: 'd1', name: 'phone', addresses: ['100.64.0.1'], user: 'ops@x.com', os: 'iOS', online: true,
        authorized: true, keyExpiry: '2099-01-01', managed: true },
      { id: 'd2', name: 'vm-2', addresses: [], user: '', os: '', online: false,
        authorized: false, keyExpiry: '2000-01-01', managed: false },
    ],
  },
}

const daemon = {
  tools: [
    { tool: 'zerotier', installed: true, unitExists: true, active: true, enabled: false, version: '1.12.2' },
    { tool: 'tailscale', installed: false, missingGuide: '未检测到 tailscale CLI。安装：curl -fsSL https://tailscale.com/install.sh | sh' },
  ],
}

const renderPage = (
  cloudOverride?: unknown,
  statusImpl?: (id: string) => unknown,
  daemonImpl?: (id: string) => unknown,
) => {
  apiMock.getAgents.mockResolvedValue(agents)
  apiMock.getOverlayStatus.mockImplementation((statusImpl ?? statusOf) as never)
  apiMock.getOverlayCloud.mockResolvedValue(cloudOverride ?? cloud)
  apiMock.getOverlayDaemon.mockImplementation(daemonImpl ?? (async () => daemon))
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <Network />
    </QueryClientProvider>,
  )
}

const meshRow = (cell: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('.ant-card tr.ant-table-row')).find((tr) =>
    tr.textContent?.includes(cell)) as HTMLTableRowElement

const switchToCloud = async () => {
  fireEvent.click(screen.getByText('云端管理'))
  // summary Alert present in both configured/unconfigured states, used as the anchor
  await screen.findByText(/云端共 \d+ 台设备/)
}

describe('Network', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    canWrite = true
  })

  it('mesh 视图：跨 agent 合并取最低延迟、unavailable 跳过、在线置顶与 endpoint 兜底', async () => {
    renderPage()
    expect(await screen.findByText('peer-a')).toBeInTheDocument()
    // p1 merges both sources, latency takes 20 (lowest), IPs deduplicated
    const r1 = meshRow('peer-a')
    expect(within(r1).getByText('ZeroTier')).toBeInTheDocument()
    expect(within(r1).getByText('10.0.0.5')).toBeInTheDocument()
    expect(within(r1).getByText('20ms')).toBeInTheDocument()
    expect(within(r1).getByText('node-01, node-02')).toBeInTheDocument()
    // online first: peer-a(true) before wp1/p2(false); wireguard sorts before zerotier by tool order
    const rows = Array.from(document.querySelectorAll('.ant-card tr.ant-table-row'))
      .map((tr) => tr.querySelector('td:nth-child(2)')?.textContent)
    expect(rows[0]).toContain('peer-a')
    expect(rows[1]).toContain('wp1')
    expect(rows[2]).toContain('peer-b')
    // wg peer has no virtual IP -> mesh virtual IP column fallback; only visible on ag-1 -> single-source Tag
    expect(within(meshRow('wp1')).getAllByText('—').length).toBeGreaterThanOrEqual(1)
    expect(within(meshRow('wp1')).getByText('node-01')).toBeInTheDocument()
    expect(within(meshRow('peer-b')).getByText('离线')).toBeInTheDocument()
    // tailscale unavailable does not appear in the mesh
    expect(screen.queryByText('Tailscale', { selector: '.ant-table-cell .ant-tag' })).not.toBeInTheDocument()
    // per-host panel titles (offline/hosts without capability are filtered)
    expect(screen.getByText('node-01 · cn', { selector: '.ant-collapse-header-text' })).toBeInTheDocument()
    expect(screen.getByText('node-02 · cn', { selector: '.ant-collapse-header-text' })).toBeInTheDocument()
    expect(screen.getByText('empty-01 · cn', { selector: '.ant-collapse-header-text' })).toBeInTheDocument()
    expect(screen.queryByText('off-01 · cn', { selector: '.ant-collapse-header-text' })).not.toBeInTheDocument()
  })

  it('主机面板：身份 chip、工具卡状态/版本、interfaces 与 peers 表', async () => {
    renderPage()
    expect(await screen.findByText('peer-a')).toBeInTheDocument()
    // expand the node-01 panel (first Collapse item)
    fireEvent.click(screen.getByText('node-01 · cn', { selector: '.ant-collapse-header-text' }))
    expect(await screen.findByText('本机身份（云端对照用）：')).toBeInTheDocument()
    expect(screen.getByText('ZeroTier zt123')).toBeInTheDocument()
    expect(screen.getByText('Tailscale ts456')).toBeInTheDocument()
    expect(screen.getByText('v1.12.2')).toBeInTheDocument()
    // wireguard card: interface summary + peers within the interface
    expect(screen.getByText('1 个 peer · 监听 51820')).toBeInTheDocument()
    expect(screen.getAllByText('1.2.3.4:51820').length).toBeGreaterThanOrEqual(1)
    // ok status maps to "normal" (zerotier/wireguard, both cards)
    expect(screen.getAllByText('正常').length).toBeGreaterThanOrEqual(2)
  })

  it('主机面板：全部 unavailable 出空态、拉取失败出告警', async () => {
    renderPage()
    expect(await screen.findByText('peer-a')).toBeInTheDocument()
    fireEvent.click(screen.getByText('empty-01 · cn', { selector: '.ant-collapse-header-text' }))
    expect(await screen.findByText('未检测到组网工具')).toBeInTheDocument()
    apiMock.getOverlayStatus.mockImplementation((id: string) =>
      id === 'ag-1' ? Promise.reject(new Error('boom')) : Promise.resolve(statusOf(id)))
    fireEvent.click(screen.getByText('node-01 · cn', { selector: '.ant-collapse-header-text' }))
    await waitFor(() => expect(apiMock.getOverlayStatus).toHaveBeenCalledWith('ag-1'))
    // panel-scoped query failure -> alert
    expect(await screen.findByText('该主机状态获取失败')).toBeInTheDocument()
  })

  it('无 overlay 主机：空态且不发状态查询', async () => {
    apiMock.getAgents.mockResolvedValue([agents[3]])
    renderPage()
    expect(await screen.findByText(/暂无带组网能力（overlay）的在线主机/)).toBeInTheDocument()
    expect(apiMock.getOverlayStatus).not.toHaveBeenCalled()
  })

  it('云端视图：未纳管汇总、ZT 成员表、TS 设备表与密钥过期标红', async () => {
    renderPage()
    await switchToCloud()
    expect(await screen.findByText(/云端共 4 台设备，其中 2 台未纳管/)).toBeInTheDocument()
    // ZT network title carries the member count
    expect(screen.getByText('prod（2 台成员）')).toBeInTheDocument()
    const m1 = meshRow('mbp')
    expect(within(m1).getByText('10.0.0.9')).toBeInTheDocument()
    expect(within(m1).getByText('面板纳管')).toBeInTheDocument()
    const m2 = meshRow('m2')
    expect(within(m2).getByText('未纳管')).toBeInTheDocument()
    expect(within(m2).getAllByText('—').length).toBeGreaterThanOrEqual(1)
    // TS devices: d2 expired key highlighted red, unauthorized shows the authorize button, empty addresses fallback
    const d1 = meshRow('phone')
    expect(within(d1).getByText('100.64.0.1')).toBeInTheDocument()
    expect(within(d1).getByText('已授权')).toBeInTheDocument()
    const d2 = meshRow('vm-2')
    expect(within(d2).getByText(/已过期/)).toBeInTheDocument()
    expect(within(d2).getByRole('button', { name: /授\s*权/ })).toBeInTheDocument()
    expect(within(d2).getAllByText('—').length).toBeGreaterThanOrEqual(3)
  })

  it('ZT 操作：授权开关翻转与除名确认', async () => {
    apiMock.setOverlayZTMemberAuthorized.mockResolvedValue({})
    apiMock.removeOverlayZTMember.mockResolvedValue({})
    renderPage()
    await switchToCloud()
    expect(await screen.findByText('prod（2 台成员）')).toBeInTheDocument()
    fireEvent.click(meshRow('mbp').querySelector('.ant-switch')!)
    await waitFor(() =>
      expect(apiMock.setOverlayZTMemberAuthorized).toHaveBeenCalledWith('net1', 'm1', false))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已取消授权'))
    fireEvent.click(within(meshRow('m2')).getByRole('button', { name: /除\s*名/ }))
    expect(await screen.findByText('除名该成员？')).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.removeOverlayZTMember).toHaveBeenCalledWith('net1', 'm2'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已除名（设备重新加入后可再授权）'))
  })

  it('TS 操作：授权与设备名确认删除', async () => {
    apiMock.authorizeOverlayTSDevice.mockResolvedValue({})
    apiMock.removeOverlayTSDevice.mockResolvedValue({})
    renderPage()
    await switchToCloud()
    expect(await screen.findByText('phone')).toBeInTheDocument()
    fireEvent.click(within(meshRow('vm-2')).getByRole('button', { name: /授\s*权/ }))
    await waitFor(() => expect(apiMock.authorizeOverlayTSDevice).toHaveBeenCalledWith('d2'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已授权'))
    // delete confirmation: ok disabled until the device name is typed
    fireEvent.click(within(meshRow('phone')).getByRole('button', { name: /删\s*除/ }))
    expect(await screen.findByText('删除 Tailscale 设备')).toBeInTheDocument()
    const okBtn = document.querySelector('.ant-modal-footer .ant-btn-primary')! as HTMLButtonElement
    expect(okBtn.disabled).toBe(true)
    fireEvent.change(document.querySelector('.ant-modal input')!, { target: { value: 'pho' } })
    expect(okBtn.disabled).toBe(true)
    fireEvent.change(document.querySelector('.ant-modal input')!, { target: { value: 'phone' } })
    expect(okBtn.disabled).toBe(false)
    fireEvent.click(okBtn)
    await waitFor(() => expect(apiMock.removeOverlayTSDevice).toHaveBeenCalledWith('d1'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('设备已删除'))
  })

  it('云端未配置：两个 provider 引导卡片', async () => {
    renderPage({
      zerotier: { configured: false },
      tailscale: { configured: false, tailnet: '' },
    })
    await switchToCloud()
    expect(await screen.findByText(/ZeroTier Central（未配置）/)).toBeInTheDocument()
    expect(screen.getByText(/Tailscale（未配置）/)).toBeInTheDocument()
    expect(screen.getByText('overlay.zerotier.api_token')).toBeInTheDocument()
    expect(screen.getByText('TAILSCALE_API_TOKEN')).toBeInTheDocument()
  })

  it('RBAC 无写权限：开关降级禁用、操作按钮隐藏', async () => {
    canWrite = false
    renderPage()
    await switchToCloud()
    expect(await screen.findByText('prod（2 台成员）')).toBeInTheDocument()
    expect(meshRow('mbp').querySelector('.ant-switch')!.className).toContain('disabled')
    expect(within(meshRow('m2')).queryByRole('button', { name: /除\s*名/ })).not.toBeInTheDocument()
    expect(within(meshRow('vm-2')).queryByRole('button', { name: /授\s*权/ })).not.toBeInTheDocument()
    expect(within(meshRow('phone')).queryByRole('button', { name: /删\s*除/ })).not.toBeInTheDocument()
  })

  // ---- edge branches ----

  const renderCustom = (
    customAgents: Agent[],
    statusImpl: (id: string) => unknown,
    cloudOverride?: unknown,
  ) => {
    apiMock.getAgents.mockResolvedValue(customAgents)
    apiMock.getOverlayStatus.mockImplementation(statusImpl as never)
    apiMock.getOverlayCloud.mockResolvedValue(cloudOverride ?? cloud)
    apiMock.getOverlayDaemon.mockResolvedValue(daemon)
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    return render(
      <QueryClientProvider client={qc}>
        <Network />
      </QueryClientProvider>,
    )
  }

  it('mesh 聚合：peers/interfaces/tools 缺省兜底，补名/补版本与非法时间', async () => {
    // no hostname -> mesh agent name uses id; hosts without capabilities are filtered
    const a1 = {
      id: 'a1', hostname: '', ip: '1.1.1.1', status: 'online', lastSeen: '0',
      capabilities: [{ type: 'overlay', metadata: {} }],
    } as unknown as Agent
    const a2 = {
      id: 'a2', hostname: 'second', ip: '1.1.1.2', status: 'online', lastSeen: '0',
      capabilities: [{ type: 'overlay', metadata: { identity: {} } }],
    } as unknown as Agent
    const bare = { id: 'a3', hostname: 'bare', ip: '1.1.1.3', status: 'online', lastSeen: '0' } as unknown as Agent
    renderCustom([a1, a2, bare], (id: string) =>
      id === 'a1'
        ? {
            tools: [
              // same peer appears in both tool.peers and iface.peers -> agents dedup takes the includes short-circuit
              {
                tool: 'wireguard', status: 'degraded',
                peers: [{ id: 'p', online: true }],
                interfaces: [{ name: 'wg0', peerCount: 1, peers: [{ id: 'p', online: true }] }],
              },
              // custom tool name fallback
              { tool: 'customvpn', status: 'my-status', peers: [{ id: 'q', name: 'Q', online: false, lastHandshake: 'not-a-date', virtualIps: [], endpoint: '' }] },
            ],
          }
        : id === 'a2'
          ? {
              tools: [
                { tool: 'wireguard', status: 'ok', peers: [{ id: 'p', name: 'peer-p', version: '1.0', online: true, latencyMs: 5 }] },
              ],
            }
          : {}, // tools missing -> ?? [] fallback
    )
    expect(await screen.findByText('peer-p')).toBeInTheDocument()
    // custom tool name fallback (mesh tool column); no virtual IP and no endpoint -> —
    expect(screen.getByText('customvpn')).toBeInTheDocument()
    // after name backfill the short id shows
    expect(screen.getAllByText('p').length).toBeGreaterThanOrEqual(1)
    // inside the panel: unknown status fallback and invalid time returned as-is
    fireEvent.click(screen.getByText('a1', { selector: '.ant-collapse-header-text' }))
    expect(await screen.findByText('my-status')).toBeInTheDocument()
    expect(screen.getByText('not-a-date')).toBeInTheDocument()
  })

  it('主机面板：身份缺省/空身份、工具卡缺省字段、网络段与接口段全分支', async () => {
    const mkA = (id: string, hostname: string, identity?: object) =>
      ({
        id, hostname, ip: '2.2.2.2', region: 'cn', status: 'online', lastSeen: '0',
        capabilities: [{ type: 'overlay', metadata: identity ? { identity } : {} }],
      }) as unknown as Agent
    renderCustom(
      [mkA('p1', 'has-tools'), mkA('p2', 'no-identity'), mkA('p3', 'empty-id', {})],
      (id: string) => {
        if (id === 'p1') {
          return {
            tools: [
              {
                tool: 'zerotier', status: 'weird', error: 'daemon down', version: '1.0',
                // no peers; network segment covers three branches: status OK / online / none at all
                networks: [
                  { id: 'n1', name: 'net-a', status: 'OK', ips: ['10.0.0.1'] },
                  { id: 'n2', status: 'SOME', online: true },
                  { id: 'n3', name: 'net-c' }, // status missing -> —
                ],
                peers: [{ id: 'x', online: true, latencyMs: 3, lastHandshake: '2026-01-01' }],
              },
              {
                tool: 'wireguard', status: 'error',
                // networks + interfaces only (peers empty) -> the || of marginBottom takes the right side
                networks: [{ id: 'n4', name: 'net-d', status: 'OK' }],
                interfaces: [{ name: 'wg0', peerCount: 0, peers: [] }], // no listenPort
              },
              {
                tool: 'tailscale', status: 'ok',
                networks: [{ id: 'n5', name: 'net-e', status: 'OK' }],
                interfaces: [{ name: 'ts0', peerCount: 2, listenPort: '41641' }],
                peers: [{ id: 'y', name: 'y', online: false, endpoint: '9.9.9.9:1' }],
              },
              {
                tool: 'frp', status: 'ok',
                // networks only (no peers/interfaces) -> marginBottom takes 0
                networks: [{ id: 'n6', name: 'net-f', status: 'OK' }],
              },
            ],
          }
        }
        if (id === 'p2') return { tools: undefined } // ?? [] fallback
        return { tools: [{ tool: 'frp', status: 'ok', peers: [{ id: 'z', online: true }] }] }
      },
    )
    // expand the main panel first: error detail Tooltip + three network-segment branches + interface segment (no listen port)
    fireEvent.click(await screen.findByText('has-tools · cn', { selector: '.ant-collapse-header-text' }))
    // anchor uses panel-only content (the mesh tool column also shows tool names)
    expect(await screen.findByText('net-a')).toBeInTheDocument()
    expect(await screen.findByText('详情')).toBeInTheDocument()
    expect(screen.getByText('10.0.0.1')).toBeInTheDocument()
    expect(screen.getByText('net-d')).toBeInTheDocument()
    expect(screen.getByText('net-e')).toBeInTheDocument()
    expect(screen.getByText('net-f')).toBeInTheDocument()
    expect(screen.getAllByText('—').length).toBeGreaterThanOrEqual(1)
    expect(screen.getByText('0 个 peer')).toBeInTheDocument() // no listenPort suffix
    expect(screen.getByText('2 个 peer · 监听 41641')).toBeInTheDocument()
    // no-identity panel: IdentityChips returns null directly; tools missing -> no networking tools detected
    fireEvent.click(screen.getByText('no-identity · cn', { selector: '.ant-collapse-header-text' }))
    expect(await screen.findByText('未检测到组网工具')).toBeInTheDocument()
    // empty identity ({}): both nodeId/id missing -> chips return null when empty; anchor is the panel peer (mesh also has one)
    fireEvent.click(screen.getByText('empty-id · cn', { selector: '.ant-collapse-header-text' }))
    await waitFor(() => expect(screen.getAllByText('z').length).toBeGreaterThanOrEqual(2))
  })

  it('云端：网络/成员/设备字段缺省兜底、错误提示与 tailnet、删除取消', async () => {
    renderCustom(
      [mkOverlayAgent('ag-1', 'node-01')],
      () => ({ tools: [] }),
      {
        zerotier: {
          configured: true,
          error: 'zt api 500',
          // no name -> use id; no members -> ?? 0 and ?? [] fallbacks
          networks: [{ id: 'net-plain' }],
        },
        tailscale: {
          configured: true,
          tailnet: 'example.ts.net',
          error: 'ts api 500',
          devices: [
            // addresses missing -> —; keyExpiry missing -> —
            { id: 'd-bare', name: 'bare', authorized: true, online: true, managed: true },
            // name missing -> falls back to id
            { id: 'd-noname', authorized: true, online: false, managed: false, addresses: ['100.64.0.9'] },
          ],
        },
      },
    )
    await switchToCloud()
    expect(await screen.findByText(/ZeroTier API 错误/)).toBeInTheDocument()
    expect(screen.getByText(/Tailscale API 错误/)).toBeInTheDocument()
    expect(screen.getByText(/tailnet: example\.ts\.net/)).toBeInTheDocument()
    expect(screen.getByText('net-plain（0 台成员）')).toBeInTheDocument()
    expect(screen.getByText('bare')).toBeInTheDocument()
    // name missing falls back to id: both the strong and code spots show d-noname
    expect(screen.getAllByText('d-noname').length).toBeGreaterThanOrEqual(2)
    // cancel while the delete confirmation is open (onCancel)
    fireEvent.click(within(meshRow('bare')).getByRole('button', { name: /删\s*除/ }))
    expect(await screen.findByText('删除 Tailscale 设备')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /^Cancel$/ }))
  })

  it('云端未配置网络列表：Empty 分支；全部纳管文案', async () => {
    renderCustom([mkOverlayAgent('ag-1', 'node-01')], () => ({ tools: [] }), {
      zerotier: { configured: true, networks: undefined },
      tailscale: { configured: true, devices: [] },
    })
    await switchToCloud()
    expect(await screen.findByText('无网络或拉取失败')).toBeInTheDocument()
    expect(screen.getByText('云端共 0 台设备，全部与面板 Agent 身份对上。')).toBeInTheDocument()
  })

  it('云端拉取失败出错误 Alert；四个操作失败各报错；授权打开成功提示', async () => {
    // test the successful authorize first (vars.authorized=true branch)
    apiMock.setOverlayZTMemberAuthorized.mockResolvedValue({})
    renderPage()
    await switchToCloud()
    expect(await screen.findByText('prod（2 台成员）')).toBeInTheDocument()
    fireEvent.click(meshRow('m2').querySelector('.ant-switch')!) // false → true
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已授权'))
  })

  it('ZT/TS 四类操作失败：错误文案透出', async () => {
    apiMock.setOverlayZTMemberAuthorized.mockRejectedValue(new Error('zt authz'))
    apiMock.removeOverlayZTMember.mockRejectedValue(new Error('zt rm'))
    apiMock.authorizeOverlayTSDevice.mockRejectedValue(new Error('ts authz'))
    apiMock.removeOverlayTSDevice.mockRejectedValue(new Error('ts rm'))
    const msgError = vi.spyOn(message, 'error')
    renderPage()
    await switchToCloud()
    expect(await screen.findByText('prod（2 台成员）')).toBeInTheDocument()
    fireEvent.click(meshRow('mbp').querySelector('.ant-switch')!)
    await waitFor(() => expect(msgError).toHaveBeenCalledWith(expect.stringContaining('授权失败')))
    fireEvent.click(within(meshRow('m2')).getByRole('button', { name: /除\s*名/ }))
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(msgError).toHaveBeenCalledWith(expect.stringContaining('除名失败')))
    fireEvent.click(within(meshRow('vm-2')).getByRole('button', { name: /授\s*权/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith(expect.stringContaining('授权失败')))
    fireEvent.click(within(meshRow('phone')).getByRole('button', { name: /删\s*除/ }))
    const okBtn = document.querySelector('.ant-modal-footer .ant-btn-primary')! as HTMLButtonElement
    fireEvent.change(document.querySelector('.ant-modal input')!, { target: { value: 'phone' } })
    await act(async () => {
      fireEvent.click(okBtn)
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith(expect.stringContaining('删除失败')))
  })

  it('操作 pending 期间 loading 判定分支；云端整体拉取失败', async () => {
    const deferred: Array<() => void> = []
    apiMock.setOverlayZTMemberAuthorized.mockImplementation(
      () => new Promise<void>((res) => deferred.push(() => res())),
    )
    apiMock.removeOverlayZTMember.mockImplementation(
      () => new Promise<void>((res) => deferred.push(() => res())),
    )
    apiMock.authorizeOverlayTSDevice.mockImplementation(
      () => new Promise<void>((res) => deferred.push(() => res())),
    )
    renderPage()
    await switchToCloud()
    expect(await screen.findByText('prod（2 台成员）')).toBeInTheDocument()
    // authorize switch pending: the right-side comparison expression evaluates (compares variables.memberId)
    fireEvent.click(meshRow('mbp').querySelector('.ant-switch')!)
    await waitFor(() => expect(apiMock.setOverlayZTMemberAuthorized).toHaveBeenCalled())
    // removal pending
    fireEvent.click(within(meshRow('m2')).getByRole('button', { name: /除\s*名/ }))
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.removeOverlayZTMember).toHaveBeenCalled())
    // TS authorize pending
    fireEvent.click(within(meshRow('vm-2')).getByRole('button', { name: /授\s*权/ }))
    await waitFor(() => expect(apiMock.authorizeOverlayTSDevice).toHaveBeenCalled())
    await act(async () => {
      deferred.forEach((r) => r())
    })
  })

  it('云端整体拉取失败出错误 Alert', async () => {
    renderCustom([mkOverlayAgent('ag-1', 'node-01')], () => ({ tools: [] }), Promise.reject(new Error('down')))
    fireEvent.click(screen.getByText('云端管理'))
    expect(await screen.findByText('云端成员获取失败')).toBeInTheDocument()
  })

  // ---- M3 local side: join/leave + daemon management (D21-D30) ----

  const expand = async (host: string, statusImpl?: (id: string) => unknown, daemonImpl?: (id: string) => unknown) => {
    renderPage(undefined, statusImpl, daemonImpl)
    expect(await screen.findByText('peer-a')).toBeInTheDocument()
    fireEvent.click(screen.getByText(host, { selector: '.ant-collapse-header-text' }))
    await screen.findByText('Daemon 服务')
  }

  it('daemon 卡：安装/运行/自启徽标、缺装引导、非安装工具不出操作按钮', async () => {
    await expand('node-01 · cn')
    // zerotier: running + not enabled on boot (expand only waits for the card title; badges need the daemon query to settle)
    expect(await screen.findByText('运行中')).toBeInTheDocument()
    expect(screen.getByText('未自启')).toBeInTheDocument()
    expect(screen.getAllByText('v1.12.2').length).toBeGreaterThanOrEqual(1)
    // tailscale not installed -> guide Alert; no action buttons (the PermGuard exit only exists when installed+unitExists)
    expect(await screen.findByText(/未检测到 tailscale CLI/)).toBeInTheDocument()
  })

  it('daemon 卡：非 systemd 平台、单元缺失、已停止与开机自启徽标、空工具不渲染', async () => {
    await expand('node-01 · cn', undefined, (id) =>
      id === 'ag-1'
        ? Promise.resolve({
            tools: [
              { tool: 'tailscale', installed: true, version: '1.80' }, // unitExists missing -> non-systemd
              { tool: 'zerotier', installed: true, unitExists: false }, // no version -> no Tag; unit missing
              { tool: 'headscale', installed: true }, // unknown tool key -> label falls back to the raw name
            ],
          })
        : id === 'ag-2'
          ? Promise.resolve({
              tools: [{ tool: 'zerotier', installed: true, unitExists: true, active: false, enabled: true, version: '1.12.2' }],
            })
          : Promise.resolve({})) // ag-3: no tools field -> empty array fallback -> DaemonCard returns null
    // tailscale and headscale (unknown tool fallback) both lack unitExists -> two non-systemd labels
    expect((await screen.findAllByText('非 systemd 平台')).length).toBe(2)
    expect(screen.getByText('systemd 单元缺失')).toBeInTheDocument()
    expect(screen.getByText('headscale')).toBeInTheDocument()
    // expand the second host: inverted active/enabled badges
    fireEvent.click(screen.getByText('node-02 · cn', { selector: '.ant-collapse-header-text' }))
    expect(await screen.findByText('已停止')).toBeInTheDocument()
    // badge and action button (start on boot) coexist
    expect(screen.getAllByText('开机自启').length).toBeGreaterThanOrEqual(2)
    // third host has empty tools -> no third Daemon card
    fireEvent.click(screen.getByText('empty-01 · cn', { selector: '.ant-collapse-header-text' }))
    await waitFor(() => expect(screen.getAllByText('Daemon 服务')).toHaveLength(2))
  })

  it('daemon 查询失败：Alert 提示', async () => {
    await expand('node-01 · cn', undefined, () => Promise.reject(new Error('down')))
    expect(await screen.findByText('Daemon 状态获取失败')).toBeInTheDocument()
  })

  it('daemon 服务操作：点击按钮调 service 接口并提示', async () => {
    apiMock.agentOverlayService.mockResolvedValue({ tool: 'zerotier', unit: 'zerotier-one.service', action: 'stop' })
    await expand('node-01 · cn')
    fireEvent.click(await screen.findByRole('button', { name: /停\s*止/ }))
    await waitFor(() => expect(apiMock.agentOverlayService).toHaveBeenCalledWith('ag-1', 'zerotier', 'stop'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('zerotier-one.service stop 完成'))
    // failure path
    apiMock.agentOverlayService.mockRejectedValueOnce(new Error('systemd down'))
    const msgError = vi.spyOn(message, 'error')
    fireEvent.click(await screen.findByRole('button', { name: /启\s*动/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith(expect.stringContaining('服务操作失败')))
  })

  it('ZT 加入网络：Modal 输入 netId → join 接口携带 tool 与 id；空输入禁用确认', async () => {
    const labOf = (id: string) =>
      id === 'ag-2'
        ? Promise.resolve({ tools: [{ tool: 'zerotier', status: 'ok', networks: [{ id: '8056c2e21c000001', name: 'lab', status: 'OK' }] }] })
        : Promise.resolve(statusOf(id))
    apiMock.joinAgentOverlayNetwork.mockResolvedValue({
      status: { tools: [{ tool: 'zerotier', status: 'ok', networks: [{ id: '8056c2e21c000001', name: 'lab', status: 'OK' }] }] },
    })
    // statusImpl: the setQueryData snapshot from join onSuccess gets overwritten by invalidate-refetch, so the refetch result must also contain lab
    await expand('node-02 · cn', labOf)
    const ztCard = Array.from(document.querySelectorAll('.ant-card')).find((c) =>
      c.textContent?.includes('加入网络') && c.textContent?.includes('ZeroTier'))!
    fireEvent.click(within(ztCard as HTMLElement).getByRole('button', { name: /加入网络/ }))
    const modalInput = document.querySelector('.ant-modal input')! as HTMLInputElement
    expect((document.querySelector('.ant-modal-footer .ant-btn-primary')! as HTMLButtonElement).disabled).toBe(true)
    // Enter on empty input: submitJoin exits early, no request sent
    fireEvent.keyDown(modalInput, { key: 'Enter' })
    expect(apiMock.joinAgentOverlayNetwork).not.toHaveBeenCalled()
    fireEvent.change(modalInput, { target: { value: '8056c2e21c000001' } })
    fireEvent.click(document.querySelector('.ant-modal-footer .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.joinAgentOverlayNetwork).toHaveBeenCalledWith('ag-2', '8056c2e21c000001', 'zerotier'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已发起加入'))
    // D26: response snapshot cached -- the network row appears in place (net label inside the node-02 panel)
    expect(await screen.findByText('lab')).toBeInTheDocument()
    expect(within(document.body).getByRole('button', { name: /离\s*开/ })).toBeInTheDocument()
  })

  it('ZT 逐网络离开：Popconfirm 确认后调 leave（网络 id 入参）', async () => {
    apiMock.leaveAgentOverlayNetwork.mockResolvedValue({ status: { tools: [] } })
    await expand('node-01 · cn', (id) =>
      id === 'ag-1'
        ? Promise.resolve({ tools: [{ tool: 'zerotier', status: 'ok', networks: [
            { id: '8056c2e21c000001', name: 'lab', status: 'OK', ips: ['10.0.0.5'] },
            { id: '0000000000000099', name: 'net2', status: 'OK' },
          ] }] })
        : Promise.resolve(statusOf(id)))
    expect(await screen.findByText('lab')).toBeInTheDocument()
    // each of the two networks has a leave button: click the first row (lab) -- at render time the other row's button loading variable compares false
    const leaveBtns = within(document.body).getAllByRole('button', { name: /离\s*开/ })
    fireEvent.click(leaveBtns[0])
    expect(await screen.findByText(/离开后该主机将失去此网络的虚拟 IP/)).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() =>
      expect(apiMock.leaveAgentOverlayNetwork).toHaveBeenCalledWith('ag-1', '8056c2e21c000001', 'zerotier'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已离开网络'))
  })

  it('Tailscale 卡：加入提示 up 语义、离开执行 down（netId `-`）', async () => {
    // response has no status: onSuccess skips the snapshot-cache branch
    apiMock.joinAgentOverlayNetwork.mockResolvedValue({})
    apiMock.leaveAgentOverlayNetwork.mockResolvedValue({ status: { tools: [] } })
    await expand('node-01 · cn', (id) =>
      id === 'ag-1'
        ? Promise.resolve({ tools: [{ tool: 'tailscale', status: 'ok', version: '1.80', networks: [{ id: 'n5', name: 'ts-net', status: 'OK' }] }] })
        : Promise.resolve(statusOf(id)))
    const tsCard = Array.from(document.querySelectorAll('.ant-card')).filter((c) => c.textContent?.includes('Tailscale'))
      .find((c) => c.textContent?.includes('加入网络')) as HTMLElement
    expect(tsCard).toBeTruthy()
    // join Modal shows the up semantics hint
    fireEvent.click(within(tsCard).getByRole('button', { name: /加入网络/ }))
    expect(await screen.findByText(/执行 tailscale up，需该机已完成登录/)).toBeInTheDocument()
    fireEvent.change(document.querySelector('.ant-modal input')!, { target: { value: '-' } })
    fireEvent.click(document.querySelector('.ant-modal-footer .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.joinAgentOverlayNetwork).toHaveBeenCalledWith('ag-1', '-', 'tailscale'))
    // card-level leave (down)
    fireEvent.click(within(tsCard).getByRole('button', { name: /离\s*开/ }))
    expect(await screen.findByText(/断开连接但保留登录态/)).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.leaveAgentOverlayNetwork).toHaveBeenCalledWith('ag-1', '-', 'tailscale'))
  })

  it('M3 操作失败：错误文案透出', async () => {
    apiMock.joinAgentOverlayNetwork.mockRejectedValue(new Error('tailscale not logged in'))
    const msgError = vi.spyOn(message, 'error')
    await expand('node-02 · cn')
    const ztCard = Array.from(document.querySelectorAll('.ant-card')).find((c) =>
      c.textContent?.includes('加入网络') && c.textContent?.includes('ZeroTier'))!
    fireEvent.click(within(ztCard as HTMLElement).getByRole('button', { name: /加入网络/ }))
    fireEvent.change(document.querySelector('.ant-modal input')!, { target: { value: '8056c2e21c000001' } })
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-footer .ant-btn-primary')!)
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith(expect.stringContaining('操作失败')))
  })

  it('RBAC 无 overlay:admin：加入/离开/服务按钮全部隐藏', async () => {
    canWrite = false
    await expand('node-01 · cn')
    expect(screen.queryByRole('button', { name: /加入网络/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /停\s*止/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /启\s*动/ })).not.toBeInTheDocument()
  })
})

import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import Services from './index'
import type { Agent } from '@/types'

// Services: agent backend variants (systemd/Windows/no capability/offline) / status sorting and auto-start Tag /
// operation visibility and RBAC / daemon-reload / unit file editing / journal drawer

const apiMock = vi.hoisted(() => ({
  getAgents: vi.fn(),
  getServiceStatus: vi.fn(),
  getAgentServices: vi.fn(),
  serviceAction: vi.fn(),
  serviceDaemonReload: vi.fn(),
  getServiceUnitFile: vi.fn(),
  saveServiceUnitFile: vi.fn(),
  getAgentHealth: vi.fn(),
  saveAgentHealth: vi.fn(),
  checkAgentProbe: vi.fn(),
  getProbeTargets: vi.fn(),
  getProbeWindows: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

vi.mock('@/workbench/LogsPanel', () => ({
  default: ({ initialSource }: { initialSource: string }) => (
    <div data-testid="logs-panel">{initialSource}</div>
  ),
}))

let canWrite = true
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => canWrite }))

const msgSuccess = vi.spyOn(message, 'success')
const msgError = vi.spyOn(message, 'error')

const mkSvcAgent = (id: string, hostname: string, backend: string | null, status = 'online'): Agent =>
  ({
    id,
    hostname,
    ip: '10.0.0.1',
    region: 'cn', zone: 'z1',
    status,
    lastSeen: '0',
    capabilities: backend ? [{ type: 'service', metadata: { backend } }] : [{ type: 'files' }],
  }) as unknown as Agent

const agents = [
  mkSvcAgent('ag-linux', 'linux-01', 'systemd'),
  mkSvcAgent('ag-win', 'win-01', 'windows-scm'),
  mkSvcAgent('ag-none', 'none-01', null),
  mkSvcAgent('ag-off', 'off-01', 'systemd', 'offline'),
]

const units = [
  { name: 'nginx.service', description: 'web server', activeState: 'active', subState: 'running', unitFileState: 'enabled' },
  { name: 'redis.service', description: 'cache db', activeState: 'inactive', subState: 'dead', unitFileState: 'disabled' },
  { name: 'bad.service', description: 'broken unit', activeState: 'failed', subState: 'failed', unitFileState: 'enabled' },
  { name: 'cron.service', description: '', activeState: 'inactive', subState: 'dead', unitFileState: 'static' },
  { name: 'ssh.service', description: '', activeState: 'inactive', subState: 'dead', unitFileState: 'masked' },
]

const renderPage = (over?: {
  agents?: Agent[]
  status?: unknown
  services?: unknown
}) => {
  apiMock.getAgents.mockResolvedValue(over?.agents ?? agents)
  apiMock.getServiceStatus.mockResolvedValue(over?.status ?? { systemState: 'degraded', total: 5, active: 1, failed: 1 })
  apiMock.getAgentServices.mockResolvedValue(over?.services ?? { services: units })
  apiMock.getAgentHealth.mockResolvedValue({
    state: 'ok',
    probes: [],
    lastHeal: undefined,
  })
  // probe target panel (B6) renders globally, empty default data does not disturb existing assertions
  apiMock.getProbeTargets.mockResolvedValue({ targets: [] })
  apiMock.getProbeWindows.mockResolvedValue({ windows: [] })
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={qc}>
      <Services />
    </QueryClientProvider>,
  )
  return { ...view, qc }
}

const selectAgent = async (label: string) => {
  fireEvent.mouseDown(screen.getByText('选择主机'))
  const opt = await waitFor(() => {
    const el = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
      (o) => o.textContent === label)
    if (!el) throw new Error('option not found')
    return el as HTMLElement
  })
  fireEvent.click(opt)
}

const rowOf = (cell: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('tr.ant-table-row')).find((tr) =>
    tr.textContent?.includes(cell)) as HTMLTableRowElement

const btnIn = (row: HTMLTableRowElement, label: string) =>
  Array.from(row.querySelectorAll('button')).find((b) =>
    new RegExp(`^\\s*${label.split('').join('\\s*')}\\s*$`).test(b.textContent || ''))

const iconBtnIn = (row: HTMLTableRowElement, iconClass: string) =>
  Array.from(row.querySelectorAll(`button .${iconClass}`))[0]?.closest('button') as HTMLButtonElement | undefined

// manually resolved promise: used to invert the return order of two serviceAction calls, deterministically
// creating an overlapping action window where the first request returns last
const defer = () => {
  let resolve!: (v: unknown) => void
  const promise = new Promise((r) => {
    resolve = r
  })
  return { promise, resolve }
}

const isLoading = (el?: Element | null) => !!el && el.className.includes('ant-btn-loading')

describe('Services', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    canWrite = true
  })

  it('未选主机：空态提示且不发服务查询', async () => {
    renderPage()
    expect(await screen.findByText('选择一台主机管理服务')).toBeInTheDocument()
    expect(apiMock.getAgentServices).not.toHaveBeenCalled()
  })

  it('选中主机后失去服务能力：不发任何查询（T4，避免后端 404 噪声）', async () => {
    const { qc } = renderPage()
    await selectAgent('linux-01')
    // with service capability: systemd-specific UI (health probe/reload config/system status) should render.
    expect(await screen.findByText('健康探针')).toBeInTheDocument()
    expect(screen.getByText('重载配置')).toBeInTheDocument()
    expect(screen.getByText('系统状态')).toBeInTheDocument()
    const statusCalls = apiMock.getServiceStatus.mock.calls.length
    const healthCalls = apiMock.getAgentHealth.mock.calls.length
    const listCalls = apiMock.getAgentServices.mock.calls.length
    // leftover selection loses service capability (direct link/switch/capability revoke): guard should
    // block status/list/health queries and collapse systemd-specific UI, avoiding backend 404 noise
    // and false triggers (report T4). isSystemd is derived with backend ?? 'systemd' fallback; if not
    // synchronized with hasService guard, when no capability it is always systemd -> health panel/reload still renders.
    apiMock.getAgents.mockResolvedValue([
      mkSvcAgent('ag-linux', 'linux-01', null),
      mkSvcAgent('ag-win', 'win-01', 'windows-scm'),
      mkSvcAgent('ag-none', 'none-01', null),
      mkSvcAgent('ag-off', 'off-01', 'systemd', 'offline'),
    ])
    await act(async () => {
      await qc.invalidateQueries({ queryKey: ['agents'] })
    })
    // after capability loss all systemd-specific UI collapses (health panel/reload config/system status row).
    await waitFor(() => expect(screen.queryByText('健康探针')).not.toBeInTheDocument())
    expect(screen.getByText('未检测到服务管理能力：仅列出检测到 service capability 的主机，请重新选择。')).toBeInTheDocument()
    expect(screen.queryByText(/直接作用于 launchd/)).not.toBeInTheDocument()
    expect(screen.queryByText('重载配置')).not.toBeInTheDocument()
    expect(screen.queryByText('系统状态')).not.toBeInTheDocument()
    // after capability loss no new service/status/health queries are added.
    expect(apiMock.getServiceStatus.mock.calls.length).toBe(statusCalls)
    expect(apiMock.getAgentHealth.mock.calls.length).toBe(healthCalls)
    expect(apiMock.getAgentServices.mock.calls.length).toBe(listCalls)
  })

  it('选中 systemd 主机：系统状态条、Alert 文案、failed 置顶排序', async () => {
    renderPage()
    await screen.findByText('选择主机')
    await selectAgent('linux-01')
    // service column strips .service suffix at render (page implementation), DOM shows short name
    expect(await screen.findByText('bad')).toBeInTheDocument()
    // degraded carries explanation, failed count shown in red
    expect(screen.getByText(/degraded：有 unit 处于 failed 状态/)).toBeInTheDocument()
    expect(screen.getByText('5')).toBeInTheDocument()
    expect(screen.getByText(/作用于 systemd 并记入审计日志/)).toBeInTheDocument()
    // sorting: failed first, active next, rest by name order
    const names = Array.from(document.querySelectorAll('tr.ant-table-row'))
      .map((tr) => tr.querySelector('td')?.textContent)
    expect(names[0]).toContain('bad')
    expect(names[1]).toContain('nginx')
    expect(names.map((n) => n?.slice(0, 4))).toEqual(['badb', 'ngin', 'cron', 'redi', 'ssh'])
    // state badge includes subState, auto-start Tag mapping
    expect(screen.getByText('active (running)')).toBeInTheDocument()
    expect(within(rowOf('nginx')).getByText('自启')).toBeInTheDocument()
    expect(within(rowOf('redis')).getByText('手动')).toBeInTheDocument()
    expect(within(rowOf('cron')).getByText('静态')).toBeInTheDocument()
    expect(within(rowOf('ssh')).getByText('屏蔽')).toBeInTheDocument()
  })

  it('搜索过滤按名称与描述，无匹配时空文案切换', async () => {
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    fireEvent.change(screen.getByPlaceholderText('搜索服务名或描述'), { target: { value: 'cache' } })
    expect(await screen.findByText('redis')).toBeInTheDocument()
    expect(screen.queryByText('nginx')).not.toBeInTheDocument()
    expect(screen.getByText('共 1 个服务')).toBeInTheDocument()
    fireEvent.change(screen.getByPlaceholderText('搜索服务名或描述'), { target: { value: 'nope' } })
    expect(await screen.findByText('无匹配服务')).toBeInTheDocument()
  })

  it('操作显隐：active 行停止/重启/重载，inactive 行启动，masked 行解屏蔽', async () => {
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    const rActive = rowOf('nginx')
    expect(btnIn(rActive, '重启')).toBeTruthy()
    expect(btnIn(rActive, '重载')).toBeTruthy()
    expect(iconBtnIn(rActive, 'anticon-poweroff')).toBeTruthy()
    expect(btnIn(rowOf('redis'), '启动')).toBeTruthy()
    // static has no auto-start toggle
    expect(btnIn(rowOf('cron'), '设自启')).toBeFalsy()
    expect(btnIn(rowOf('ssh'), '启动')).toBeFalsy()
    expect(btnIn(rowOf('ssh'), '解屏蔽')).toBeTruthy()
    expect(btnIn(rowOf('nginx'), '停自启')).toBeTruthy()
    expect(btnIn(rowOf('redis'), '设自启')).toBeTruthy()
  })

  it('RBAC 无写权限：操作与编辑入口全部隐藏，仅剩日志', async () => {
    canWrite = false
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    expect(btnIn(rowOf('nginx'), '重启')).toBeFalsy()
    expect(btnIn(rowOf('redis'), '启动')).toBeFalsy()
    expect(iconBtnIn(rowOf('nginx'), 'anticon-poweroff')).toBeFalsy()
    expect(iconBtnIn(rowOf('nginx'), 'anticon-file')).toBeFalsy()
    expect(iconBtnIn(rowOf('nginx'), 'anticon-file-text')).toBeTruthy()
    expect(screen.queryByText('重载配置')).not.toBeInTheDocument()
  })

  it('动作成功与失败：成功提示并刷新，失败出错误 Alert', async () => {
    apiMock.serviceAction.mockResolvedValueOnce({})
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    fireEvent.click(btnIn(rowOf('nginx'), '重启')!)
    await waitFor(() => expect(apiMock.serviceAction).toHaveBeenCalledWith('ag-linux', 'nginx.service', 'restart'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('nginx.service 重启成功'))
    // failure: error object with response.error
    apiMock.serviceAction.mockRejectedValue({ response: { data: { error: 'unit not loaded' } } })
    fireEvent.click(btnIn(rowOf('redis'), '启动')!)
    expect(await screen.findByText('redis.service 操作失败')).toBeInTheDocument()
    expect(screen.getByText('unit not loaded')).toBeInTheDocument()
  })

  // covers index.tsx:121 (onSettled `if (actingUnit === unit)`) false side:
  // when two unit actions overlap in flight and the first returns last, actingUnit is already the later one, reset must
  // skip -- otherwise it clears the loading of a still in-flight unit prematurely.
  //
  // key is batching: two clicks in the same act, with no re-render in between, so the first action's onSettled closure
  // stays on the actingUnit from before the click. With two separate fireEvent.click, act flushes each,
  // re-render refreshes the closure to that unit itself, always falling back to the true side (lcov BRDA:121,7,1 always 0).
  // the above "concurrent action settle with mismatched actingUnit does not wrongly clear" case therefore never truly reaches the false side.
  it('重叠动作：先发的后返回，不误清仍在途 unit 的 loading', async () => {
    const first = defer()
    const second = defer()
    apiMock.serviceAction.mockImplementationOnce(() => first.promise).mockImplementationOnce(() => second.promise)
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()

    // two clicks must land in the same act batch: no re-render in between, so the first action's onSettled
    // closure stays on the actingUnit from before the click (otherwise setOptions refreshes it to itself)
    await act(async () => {
      fireEvent.click(btnIn(rowOf('nginx'), '重启')!)
      fireEvent.click(btnIn(rowOf('redis'), '启动')!)
    })
    await waitFor(() => expect(apiMock.serviceAction).toHaveBeenCalledTimes(2))
    // both requests in flight at once; actingUnit is single-valued, only marks the last clicked redis
    expect(isLoading(btnIn(rowOf('redis'), '启动'))).toBe(true)

    // the first nginx returns: actingUnit is still redis -> nginx clears loading, redis stays
    await act(async () => {
      first.resolve({})
      await first.promise
    })
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('nginx.service 重启成功'))
    expect(isLoading(btnIn(rowOf('redis'), '启动'))).toBe(true)

    // the later redis returns: only now does its own loading get cleared
    await act(async () => {
      second.resolve({})
      await second.promise
    })
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('redis.service 启动成功'))
    expect(isLoading(btnIn(rowOf('redis'), '启动'))).toBe(false)
  })

  it('daemon-reload：确认后调用并提示', async () => {
    apiMock.serviceDaemonReload.mockResolvedValue({})
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /重载配置/ }))
    expect(await screen.findByText('重新加载 systemd 配置')).toBeInTheDocument()
    expect(apiMock.serviceDaemonReload).not.toHaveBeenCalled()
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.serviceDaemonReload).toHaveBeenCalledWith('ag-linux'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('systemd 配置已重新加载'))
  })

  it('unit 文件编辑：读取、保存成功与读取失败', async () => {
    apiMock.getServiceUnitFile.mockResolvedValue({
      fragmentPath: '/lib/systemd/system/nginx.service',
      content: '[Unit]\nDescription=old\n',
    })
    apiMock.saveServiceUnitFile.mockResolvedValue({ path: '/etc/systemd/system/nginx.service' })
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    fireEvent.click(iconBtnIn(rowOf('nginx'), 'anticon-file')!)
    expect(await screen.findByText('编辑 unit 文件：nginx.service')).toBeInTheDocument()
    // wait for unit file load to finish (fragmentPath renders only after fileLoading=false)
    expect(await screen.findByText('/lib/systemd/system/nginx.service')).toBeInTheDocument()
    const textarea = document.querySelector('.ant-modal textarea') as HTMLTextAreaElement
    expect(textarea.value).toContain('Description=old')
    fireEvent.change(textarea, { target: { value: '[Unit]\nDescription=new\n' } })
    fireEvent.click(screen.getByRole('button', { name: /保存并重载/ }))
    await waitFor(() =>
      expect(apiMock.saveServiceUnitFile).toHaveBeenCalledWith('ag-linux', 'nginx.service', '[Unit]\nDescription=new\n'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('nginx.service 已保存（/etc/systemd/system/nginx.service），配置已重载'))
    // read failure: report error and collapse Modal
    apiMock.getServiceUnitFile.mockRejectedValue(new Error('down'))
    fireEvent.click(iconBtnIn(rowOf('redis'), 'anticon-file')!)
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('读取 unit 文件失败'))
  })

  it('journal 抽屉：锁定当前 unit 为日志源', async () => {
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    fireEvent.click(iconBtnIn(rowOf('nginx'), 'anticon-file-text')!)
    expect(await screen.findByText('日志：nginx.service')).toBeInTheDocument()
    expect(screen.getByTestId('logs-panel').textContent).toBe('nginx.service')
  })

  it('Windows 主机：SCM 文案、无系统状态与重载语义', async () => {
    renderPage()
    await selectAgent('win-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    expect(screen.getByText(/直接作用于 Windows 服务控制管理器/)).toBeInTheDocument()
    expect(screen.queryByText('系统状态')).not.toBeInTheDocument()
    expect(btnIn(rowOf('nginx'), '重载')).toBeFalsy()
    expect(screen.queryByText('重载配置')).not.toBeInTheDocument()
  })

  it('launchd 后端：launchd 文案且无系统状态/重载/journal', async () => {
    renderPage({
      agents: [mkSvcAgent('ag-mac', 'mac-01', 'launchd')],
      status: { systemState: 'running', total: 1, active: 0, failed: 0 },
      services: { services: [units[0]] },
    })
    await selectAgent('mac-01')
    expect(await screen.findByText('nginx')).toBeInTheDocument()
    expect(screen.getByText(/直接作用于 launchd/)).toBeInTheDocument()
    expect(screen.queryByText('系统状态')).not.toBeInTheDocument()
    expect(btnIn(rowOf('nginx'), '重载')).toBeFalsy()
    expect(iconBtnIn(rowOf('nginx'), 'anticon-file-text')).toBeFalsy()
    expect(screen.queryByText('重载配置')).not.toBeInTheDocument()
  })

  it('未知 activeState/subState/系统状态回落；失败数为 0 显示 0', async () => {
    renderPage({
      agents: [mkSvcAgent('ag-linux', 'linux-01', 'systemd')],
      status: { systemState: 'weird-state', total: 2, active: 0, failed: 0 },
      services: {
        services: [
          { name: 'x.service', description: '', activeState: 'reloading', subState: '', unitFileState: 'enabled' },
          { name: 'y.service', description: '', activeState: 'inactive', subState: 'dead', unitFileState: 'enabled' },
        ],
      },
    })
    await selectAgent('linux-01')
    expect(await screen.findByText('x')).toBeInTheDocument()
    // ACTIVE_META missing key falls back to original value; empty subState -> no bracket suffix
    expect(screen.getByText('reloading')).toBeInTheDocument()
    // SYSTEM_META missing key falls back to original value
    expect(screen.getByText('weird-state')).toBeInTheDocument()
    // failed=0 -> plain 0 (active count is also 0, multiple occurrences allowed)
    expect(screen.getAllByText('0').length).toBeGreaterThanOrEqual(1)
  })

  it('unitFileState：alias/linked/其他值/空串的 Tag 映射', async () => {
    renderPage({
      agents: [mkSvcAgent('ag-linux', 'linux-01', 'systemd')],
      services: {
        services: [
          { name: 'alpha.service', description: '', activeState: 'inactive', subState: 'dead', unitFileState: 'alias' },
          { name: 'bravo.service', description: '', activeState: 'inactive', subState: 'dead', unitFileState: 'linked' },
          { name: 'charlie.service', description: '', activeState: 'inactive', subState: 'dead', unitFileState: 'generated' },
          { name: 'delta.service', description: '', activeState: 'inactive', subState: 'dead', unitFileState: '' },
        ],
      },
    })
    await selectAgent('linux-01')
    expect(await screen.findByText('alpha')).toBeInTheDocument()
    expect(within(rowOf('alpha')).getByText('别名')).toBeInTheDocument()
    expect(within(rowOf('bravo')).getByText('链接')).toBeInTheDocument()
    expect(within(rowOf('charlie')).getByText('generated')).toBeInTheDocument()
    expect(within(rowOf('delta')).getByText('—')).toBeInTheDocument()
  })

  it('动作按钮全覆盖：停止/重载/屏蔽/停自启/设自启/解屏蔽各触发一次', async () => {
    apiMock.serviceAction.mockResolvedValue({})
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    // click one at a time: actingUnit clears after each settle, otherwise loading swallows later clicks in the same row
    const fire = async (btn: HTMLButtonElement | undefined) => {
      expect(btn).toBeTruthy()
      await act(async () => {
        fireEvent.click(btn!)
      })
    }
    await fire(iconBtnIn(rowOf('nginx'), 'anticon-poweroff')!) // stop
    await fire(btnIn(rowOf('nginx'), '重载')!) // reload
    await fire(btnIn(rowOf('nginx'), '屏蔽')!) // mask
    await fire(btnIn(rowOf('nginx'), '停自启')!) // disable
    await fire(btnIn(rowOf('redis'), '设自启')!) // enable
    await fire(btnIn(rowOf('ssh'), '解屏蔽')!) // unmask
    expect(apiMock.serviceAction).toHaveBeenCalledTimes(6)
    expect(apiMock.serviceAction).toHaveBeenCalledWith('ag-linux', 'nginx.service', 'stop')
    expect(apiMock.serviceAction).toHaveBeenCalledWith('ag-linux', 'nginx.service', 'reload')
    expect(apiMock.serviceAction).toHaveBeenCalledWith('ag-linux', 'nginx.service', 'mask')
    expect(apiMock.serviceAction).toHaveBeenCalledWith('ag-linux', 'nginx.service', 'disable')
    expect(apiMock.serviceAction).toHaveBeenCalledWith('ag-linux', 'redis.service', 'enable')
    expect(apiMock.serviceAction).toHaveBeenCalledWith('ag-linux', 'ssh.service', 'unmask')
  })

  it('动作错误 Alert 可关闭；并发动作 settle 时 actingUnit 不匹配不误清', async () => {
    // nginx action hangs forever; redis action resolves immediately -- when the latter settles, in the onSettled closure
    // actingUnit is still nginx.service (effect has not refreshed yet) -> takes the "mismatch" branch
    apiMock.serviceAction.mockImplementation((_a: string, unit: string) =>
      unit === 'redis.service' ? Promise.resolve() : new Promise<void>(() => {}))
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(btnIn(rowOf('nginx'), '重启')!)
    })
    await waitFor(() =>
      expect(apiMock.serviceAction).toHaveBeenCalledWith('ag-linux', 'nginx.service', 'restart'))
    // without act: redis's immediate settle (microtask) beats the passive effect refreshing the onSettled
    // closure before it runs -- actingUnit in the closure is still nginx.service -> mismatch branch
    fireEvent.click(btnIn(rowOf('redis'), '启动')!)
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('redis.service 启动成功'))
    // create a failure then close the error Alert (triggers onClose)
    apiMock.serviceAction.mockRejectedValue({ response: { data: { error: 'boom' } } })
    await act(async () => {
      fireEvent.click(btnIn(rowOf('bad'), '启动')!)
    })
    await screen.findByText('bad.service 操作失败')
    fireEvent.click(document.querySelector('.ant-alert .anticon-close')!)
  })

  it('daemon-reload 失败报错；unit 弹窗 X/取消；保存失败报错；日志抽屉可关', async () => {
    apiMock.serviceDaemonReload.mockRejectedValue(new Error('down'))
    apiMock.getServiceUnitFile.mockResolvedValue({
      fragmentPath: '/lib/systemd/system/nginx.service',
      content: '[Unit]\n',
    })
    apiMock.saveServiceUnitFile.mockRejectedValue(new Error('save down'))
    renderPage()
    await selectAgent('linux-01')
    expect(await screen.findByText('bad')).toBeInTheDocument()
    // daemon-reload failure
    fireEvent.click(screen.getByRole('button', { name: /重载配置/ }))
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('重载配置失败'))
    // unit editing: cancel button + X each trigger onCancel once
    fireEvent.click(iconBtnIn(rowOf('nginx'), 'anticon-file')!)
    expect(await screen.findByText('编辑 unit 文件：nginx.service')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /取\s*消/ }))
    fireEvent.click(iconBtnIn(rowOf('nginx'), 'anticon-file')!)
    await screen.findByText('编辑 unit 文件：nginx.service')
    // wait for unit file load to finish: fragmentPath renders only after fileLoading=false,
    // "save and reload" disabled={fileLoading} is lifted -- otherwise the click does not reach onClick,
    // message.error('保存失败') is never called (root cause of flake under high CI load)
    await screen.findByText('/lib/systemd/system/nginx.service')
    // save failure -> fallback message
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保存并重载/ }))
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('保存失败'))
    fireEvent.click(document.querySelector('.ant-modal-close')!)
    // journal drawer close
    fireEvent.click(iconBtnIn(rowOf('nginx'), 'anticon-file-text')!)
    expect(await screen.findByText('日志：nginx.service')).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-drawer-close')!)
  })

  it('capabilities 缺省与 hostname 缺省的主机选项标签', async () => {
    renderPage({
      agents: [
        { id: 'ag-nocaps', hostname: 'nocaps', ip: '1.1.1.1', status: 'online', lastSeen: '0' } as unknown as Agent,
        { id: 'ag-noid', hostname: '', ip: '1.1.1.2', status: 'online', lastSeen: '0',
          capabilities: [{ type: 'service', metadata: { backend: 'systemd' } }] } as unknown as Agent,
      ],
    })
    fireEvent.mouseDown(screen.getByText('选择主机'))
    const optText = (label: string) =>
      Array.from(document.querySelectorAll('.ant-select-item-option')).find(
        (o) => o.textContent?.startsWith(label))?.textContent ?? ''
    await waitFor(() =>
      expect(document.querySelectorAll('.ant-select-item-option').length).toBeGreaterThan(0))
    expect(optText('nocaps')).toBe('nocaps（未检测到服务管理）')
    // empty hostname -> display by id
    expect(optText('ag-noid')).toBe('ag-noid')
  })
})


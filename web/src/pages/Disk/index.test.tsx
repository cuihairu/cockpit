import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import Disk from './index'
import type { Agent } from '@/types'

// Disk (disk health SMART): smartAgents filter / overview sorting and alert tiers /
// inspection switch save validation / single-host Collapse panel branches

const apiMock = vi.hoisted(() => ({
  getAgents: vi.fn(),
  getSmartStatus: vi.fn(),
  getSmartConfig: vi.fn(),
  putSmartConfig: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => true }))

const msgError = vi.spyOn(message, 'error')
const msgSuccess = vi.spyOn(message, 'success')
const msgWarning = vi.spyOn(message, 'warning')

const mkAgent = (id: string, hostname: string, smart = true): Agent =>
  ({
    id,
    hostname,
    ip: '1.2.3.4',
    status: 'online',
    lastSeen: '0',
    capabilities: smart
      ? [{ type: 'hardware-monitor', metadata: { smart: true } }]
      : [{ type: 'files' }],
  }) as unknown as Agent

const agents = [mkAgent('ag-1', 'web-01'), mkAgent('ag-2', 'db-01'), mkAgent('ag-3', 'nas-01', false)]

// ag-1: one failed (with sector anomalies) + one passed; ag-2: one unknown (with error)
const statusOf = (agentId: string) => {
  if (agentId === 'ag-1') {
    return {
      available: true,
      devices: [
        { name: '/dev/sda', model: 'Samsung 860', sizeBytes: 512 * 1024 ** 3, health: 'passed', temperatureC: 36, powerOnHours: 100, reallocatedSectors: 0, pendingSectors: 0, mediaErrors: 0 },
        { name: '/dev/sdb', model: 'WD Blue', sizeBytes: 2 * 1024 ** 4, health: 'failed', powerOnHours: 20, reallocatedSectors: 8, pendingSectors: 2 },
      ],
    }
  }
  return {
    available: true,
    devices: [
      { name: '/dev/nvme0', model: '', health: 'unknown', error: '需要 root 权限' },
    ],
  }
}

const renderPage = (statusImpl: (id: string) => unknown = statusOf) => {
  apiMock.getAgents.mockResolvedValue(agents)
  apiMock.getSmartStatus.mockImplementation(statusImpl)
  // server state simulation: after a successful save, invalidateQueries re-reads and must reflect the saved value
  // (otherwise after saving scanEdit resets to null and scanOn falls back to savedInterval=0, the second click becomes "open again")
  let savedInterval = 0
  apiMock.putSmartConfig.mockImplementation((s: number) => {
    savedInterval = s
    return Promise.resolve()
  })
  apiMock.getSmartConfig.mockImplementation(() =>
    Promise.resolve({ scan_interval_seconds: savedInterval, min: 300, max: 86400, default: 3600 }))
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <Disk />
    </QueryClientProvider>,
  )
}

const rowOf = (device: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('tr.ant-table-row')).find((tr) =>
    tr.textContent?.includes(device)) as HTMLTableRowElement

const panelHeader = (name: string) =>
  Array.from(document.querySelectorAll('.ant-collapse-header')).find(
    (h) => h.textContent === name) as HTMLElement

// Switch is initially loading={!scanCfg}, clicks are swallowed—wait for the config to land first
const readySwitch = async () => {
  const sw = await screen.findByRole('switch')
  await waitFor(() => expect(sw).not.toHaveClass('ant-switch-loading'))
  return sw
}

describe('Disk', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('总览：跨主机平铺、failed 排最前、错误告警与健康徽标', async () => {
    renderPage()
    expect(await screen.findByText('/dev/sdb')).toBeInTheDocument()
    // failed disk sorts to the first row
    expect(rowOf('/dev/sdb')).toBe(document.querySelector('tr.ant-table-row'))
    expect(screen.getByText('1 块盘 SMART 判定 FAILED，请立即备份并更换')).toBeInTheDocument()
    // health/unknown badge
    expect(screen.getByText('FAILED')).toBeInTheDocument()
    expect(screen.getByText('未知')).toBeInTheDocument()
    // capacity and power-on formatting: TB tier / days+hours tier
    expect(screen.getByText('2.0 TB')).toBeInTheDocument()
    expect(screen.getByText('4 天 4 小时')).toBeInTheDocument()
    // anomalous sectors highlighted as non-zero values
    expect(screen.getByText('8')).toBeInTheDocument()
    expect(screen.getByText('2')).toBeInTheDocument()
  })

  it('无 SMART 主机：空态且不发状态查询', async () => {
    apiMock.getAgents.mockResolvedValue([mkAgent('ag-3', 'nas-01', false)])
    renderPage()
    expect(await screen.findByText('暂无支持 SMART 的在线主机——在目标主机安装 smartmontools 并运行 Agent 即可')).toBeInTheDocument()
    expect(apiMock.getSmartStatus).not.toHaveBeenCalled()
  })

  it('巡检开关：默认 60 分钟保存 3600 秒', async () => {
    renderPage()
    const sw = await readySwitch()
    await act(async () => {
      fireEvent.click(sw)
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() => expect(apiMock.putSmartConfig).toHaveBeenCalledWith(3600))
    expect(msgSuccess).toHaveBeenCalledWith('已开启自动巡检')
  })

  it('改间隔为 5 分钟保存 300 秒；关闭开关保存 0', async () => {
    renderPage()
    const sw = await readySwitch()
    await act(async () => {
      fireEvent.click(sw)
    })
    const input = await waitFor(() => {
      const el = document.querySelector('.ant-input-number input') as HTMLInputElement
      if (!el) throw new Error('input not rendered')
      return el
    })
    // out-of-range values (<5) are blocked by InputNumber's component-layer isInRange, so onChange never fires,
    // the 5-1440 check in saveScanConfig is a defensive branch—the UI can only submit in-range values
    fireEvent.change(input, { target: { value: '5' } })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() => expect(apiMock.putSmartConfig).toHaveBeenCalledWith(300))
    // turning off the switch → InputNumber hidden, saves 0 seconds
    await act(async () => {
      fireEvent.click(sw)
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() => expect(apiMock.putSmartConfig).toHaveBeenCalledWith(0))
    expect(msgSuccess).toHaveBeenCalledWith('已关闭自动巡检')
  })

  it('保存失败 fallback 文案', async () => {
    renderPage()
    // renderPage already mockImplementation-succeeds—here we override to failure (the save call happens after the click)
    apiMock.putSmartConfig.mockRejectedValue(new Error('boom'))
    const sw = await readySwitch()
    await act(async () => {
      fireEvent.click(sw)
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('保存失败'))
  })

  it('按主机面板：展开渲染单主机表格，覆盖 mock 后新面板走失败分支', async () => {
    renderPage()
    await screen.findByText('/dev/sdb')
    fireEvent.click(panelHeader('db-01'))
    expect(await screen.findByText('/dev/nvme0')).toBeInTheDocument()
    // after swapping the mock, expand web-01: panel query is fired → hits the new impl (reject)
    apiMock.getSmartStatus.mockRejectedValue(new Error('down'))
    fireEvent.click(panelHeader('web-01'))
    expect(await screen.findByText('该主机磁盘状态获取失败')).toBeInTheDocument()
  })

  it('仅扇区异常时 warning 告警；不可用 SMART 时空态', async () => {
    renderPage(() => Promise.resolve({
      available: true,
      devices: [{ name: '/dev/sdc', health: 'passed', reallocatedSectors: 4 }],
    }))
    // two smart hosts each with one anomalous disk → 2 disks
    expect(await screen.findByText('2 块盘出现重映射/待定扇区或介质错误，建议尽快备份')).toBeInTheDocument()
  })

  it('available=false：总览无读数且面板提示需 root', async () => {
    renderPage(() => Promise.resolve({ available: false, devices: [] }))
    expect(await screen.findByText('各主机暂无磁盘读数')).toBeInTheDocument()
    fireEvent.click(panelHeader('db-01'))
    expect(await screen.findByText('未发现可读 SMART 的磁盘（需 root 权限运行 Agent）')).toBeInTheDocument()
  })

  it('服务端已开巡检但间隔过小：保存触发间隔校验告警', async () => {
    // scan_interval_seconds=60 → derived scanMinutes=1 <5, takes the defensive validation branch
    apiMock.getAgents.mockResolvedValue(agents)
    apiMock.getSmartStatus.mockImplementation(statusOf)
    apiMock.getSmartConfig.mockResolvedValue({ scan_interval_seconds: 60, min: 300, max: 86400, default: 3600 })
    apiMock.putSmartConfig.mockResolvedValue({})
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Disk />
      </QueryClientProvider>,
    )
    const sw = await readySwitch()
    expect(sw).toBeChecked() // already enabled on the server
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() => expect(msgError).not.toHaveBeenCalled())
    expect(msgWarning).toHaveBeenCalledWith('间隔需在 5～1440 分钟之间')
    expect(apiMock.putSmartConfig).not.toHaveBeenCalled()
  })

  it('边界数据：devices 缺省、无 hostname、未知健康态、温度/介质错误渲染', async () => {
    const bare = {
      id: 'ag-bare',
      ip: '1.1.1.1',
      status: 'online',
      lastSeen: '0',
      // capabilities omitted → after the (a.capabilities ?? []) fallback it gets filtered out
      capabilities: undefined,
    } as unknown as Agent
    const noHost = {
      id: 'ag-nohost',
      hostname: '',
      ip: '2.2.2.2',
      status: 'online',
      lastSeen: '0',
      capabilities: [{ type: 'hardware-monitor', metadata: { smart: true } }],
    } as unknown as Agent
    const second = mkAgent('ag-2nd', 'box-02')
    apiMock.getAgents.mockResolvedValue([noHost, second, bare])
    // two disks of the same severity trigger the badSectors comparison (sda has no reallocatedSectors → ?? 0);
    // caution is an unknown key in HEALTH_META; one has temperature+media errors
    apiMock.getSmartStatus.mockImplementation((id: string) =>
      Promise.resolve(
        id === 'ag-nohost'
          ? {
              available: true,
              devices: [
                { name: '/dev/sdz', health: 'caution', mediaErrors: 3, temperatureC: 41 },
                { name: '/dev/sdy', health: 'passed', pendingSectors: 1 },
              ],
            }
          : { available: true }, // devices field omitted → ?? [] fallback
      ))
    apiMock.getSmartConfig.mockResolvedValue({ scan_interval_seconds: 0 })
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Disk />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('/dev/sdz')).toBeInTheDocument()
    // unknown health state (map default key) falls back to the "unknown" badge
    expect(screen.getAllByText('未知').length).toBeGreaterThanOrEqual(1)
    // media errors >0 highlight the value
    expect(screen.getByText('3')).toBeInTheDocument()
    expect(screen.getByText('41°C')).toBeInTheDocument()
    // hostname empty → panel title uses id; after the panel table renders the temperature is doubled (overview+panel)
    fireEvent.click(panelHeader('ag-nohost'))
    await waitFor(() => expect(screen.getAllByText('/dev/sdy').length).toBeGreaterThanOrEqual(2))
    expect(screen.getAllByText('41°C').length).toBeGreaterThanOrEqual(2)
    // hosts with devices omitted: panel falls to empty state ((data.devices ?? []).length === 0)
    fireEvent.click(panelHeader('box-02'))
    expect(await screen.findByText('未发现可读 SMART 的磁盘（需 root 权限运行 Agent）')).toBeInTheDocument()
    // bare agent without capabilities is filtered out, no status query is fired
    expect(apiMock.getSmartStatus).not.toHaveBeenCalledWith('ag-bare')
  })

  it('清空间隔输入回落默认 5 分钟', async () => {
    renderPage()
    const sw = await readySwitch()
    await act(async () => {
      fireEvent.click(sw)
    })
    const input = await waitFor(() => {
      const el = document.querySelector('.ant-input-number input') as HTMLInputElement
      if (!el) throw new Error('input not rendered')
      return el
    })
    fireEvent.change(input, { target: { value: '' } }) // v ?? 5
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() => expect(apiMock.putSmartConfig).toHaveBeenCalledWith(300))
  })
})

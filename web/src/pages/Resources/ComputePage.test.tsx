import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import ComputePage from './ComputePage'
import type { ComputeInstance } from '@/types'

// ComputePage: the standalone compute instance page after the subpage split (3e6adea) - table rendering + expanded row
// (ComputeDetail) and the config column/action column type branches. The four-row fixture deliberately covers
// the four paths of the config column if chain and the vm/container/baremetal states of the action column.

const apiMock = vi.hoisted(() => ({
  getComputeInstances: vi.fn(),
  getDomains: vi.fn(),
  getCertificates: vi.fn(),
  getServices: vi.fn(),
  getGateways: vi.fn(),
  getStorages: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

const settingsRef = { current: { showResourceCount: true, refreshInterval: 3600 } }
vi.mock('@/contexts/useSettingsContext', () => ({
  useSettingsContext: () => ({ settings: settingsRef.current }),
}))

const rows = [
  // full-field vm: all three config column segments render (|| left side all true), action column hits the vm branch
  {
    id: 'c1', name: 'full-vm', type: 'vm', agentId: 'ag-1', region: 'cn', zone: 'a',
    status: 'running', cpuCores: 4, memoryMb: 8192, diskGb: 100, ipv4: '10.0.0.1',
  },
  // container with only memory: cpu/disk fall to the || 0 right side, !cpu true while !mem false (chain breaks at the second segment)
  {
    id: 'c2', name: 'thin-container', type: 'container', agentId: '', region: '', zone: '',
    status: 'stopped', memoryMb: 512, ipv4: '',
  },
  // vm with only disk: the chain runs through three segments and breaks at !disk (— not shown, disk segment shown)
  {
    id: 'c3', name: 'disk-only', type: 'vm', agentId: '', status: 'running', diskGb: 8, ipv4: '',
  },
  // baremetal all defaults: all chain entries true render "—"; action column takes the else branch (no action button)
  {
    id: 'c4', name: 'bare', type: 'baremetal', agentId: '', status: 'error', ipv4: '',
  },
] as unknown as ComputeInstance[]

const renderPage = (data: ComputeInstance[] = rows) => {
  // useResources runs six queries concurrently: even though this page only consumes compute instances, the other five must also resolve
  apiMock.getComputeInstances.mockResolvedValue({ data })
  apiMock.getDomains.mockResolvedValue({ data: [] })
  apiMock.getCertificates.mockResolvedValue({ data: [] })
  apiMock.getServices.mockResolvedValue({ data: [] })
  apiMock.getGateways.mockResolvedValue({ data: [] })
  apiMock.getStorages.mockResolvedValue({ data: [] })
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <ComputePage />
    </QueryClientProvider>,
  )
}

const rowOf = async (name: string) => {
  const cell = await screen.findByText(name)
  return cell.closest('tr') as HTMLElement
}

describe('ComputePage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    settingsRef.current = { showResourceCount: true, refreshInterval: 3600 }
  })

  it('渲染计算实例列表', async () => {
    renderPage([])
    expect(await screen.findByText('计算实例')).toBeInTheDocument()
  })

  it('配置列/操作列类型分支：满字段、部分字段、全缺省与 baremetal', async () => {
    renderPage()
    const r1 = await rowOf('full-vm')
    expect(within(r1).getByText('4 核')).toBeInTheDocument()
    expect(within(r1).getByText('8 GB')).toBeInTheDocument()
    expect(within(r1).getByText('100 GB')).toBeInTheDocument()

    const r2 = await rowOf('thin-container')
    expect(within(r2).getByText('512 MB')).toBeInTheDocument()

    const r3 = await rowOf('disk-only')
    expect(within(r3).getByText('8 GB')).toBeInTheDocument()

    const r4 = await rowOf('bare')
    // all defaults -> config column shows "—"; baremetal takes the action column else branch (cloud instance placeholder button)
    expect(within(r4).getByText('—')).toBeInTheDocument()
    // there is also an expand icon button in the row (antd renders it as <button>); the action button comes from the action column cell
    const actionBtn = (row: HTMLElement) => row.querySelector('td:last-child button') as HTMLElement
    expect(actionBtn(r4)).toBeDisabled()
    // action buttons render for vm/container rows (Tooltip-wrapped disabled power button)
    expect(actionBtn(r1)).toBeDisabled()
    expect(actionBtn(r2)).toBeDisabled()
  })

  it('展开行渲染 ComputeDetail（expandedRowRender/rowExpandable 接线）', async () => {
    renderPage()
    await rowOf('full-vm')
    fireEvent.click(document.querySelector('.ant-table-row-expand-icon') as HTMLElement)
    // the expanded row content shows the instance ID (table row keys render no text; the ID comes only from the detail card)
    await waitFor(() => expect(screen.getByText('c1')).toBeInTheDocument())
  })

  it('刷新按钮触发 fetchAll（refetch 通道）', async () => {
    renderPage()
    await rowOf('full-vm')
    apiMock.getComputeInstances.mockClear()
    fireEvent.click(screen.getByRole('button', { name: /刷\s*新/ }))
    await waitFor(() => expect(apiMock.getComputeInstances).toHaveBeenCalled())
  })
})

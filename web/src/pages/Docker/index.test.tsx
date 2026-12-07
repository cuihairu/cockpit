import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, afterEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
// This file tests the Modal.confirm static modal: under React 19 it needs the patch to actually render (same as main.tsx)
import '@ant-design/v5-patch-for-react-19'
import { message, Modal } from 'antd'
import Docker from './index'
import type { Agent } from '@/types'

// Docker: docker agent filtering and empty state / container state-tiered action sets with RBAC trimming /
// dangerous-operation double confirm / image table formatting / log modal (tail switching, stream header stripping)

const apiMock = vi.hoisted(() => ({
  getAgents: vi.fn(),
  getContainers: vi.fn(),
  getImages: vi.fn(),
  getContainerLogs: vi.fn(),
  startContainer: vi.fn(),
  stopContainer: vi.fn(),
  restartContainer: vi.fn(),
  pauseContainer: vi.fn(),
  unpauseContainer: vi.fn(),
  removeContainer: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

let canWrite = true
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => canWrite }))

const msgError = vi.spyOn(message, 'error')
const msgSuccess = vi.spyOn(message, 'success')

const mkAgent = (id: string, hostname: string, caps: string[] = ['docker-api']): Agent =>
  ({
    id,
    hostname,
    ip: '10.0.0.1',
    region: 'cn', zone: 'z1',
    status: 'online',
    lastSeen: '0',
    capabilities: caps.map((type) => ({ type })),
  }) as unknown as Agent

const agents = [
  mkAgent('ag-docker', 'web-01'),
  mkAgent('ag-plain', 'plain', ['files']),
  { ...mkAgent('ag-off', 'off-01'), status: 'offline' },
]

const containers = [
  { ID: 'c-run', Name: '/nginx', Image: 'nginx:latest', State: 'running', Status: 'Up 2 hours', Created: 1760000000 },
  { ID: 'c-exit', Name: '/redis', Image: 'redis:7', State: 'exited', Status: 'Exited (0) 1h ago', Created: 1759000000 },
  { ID: 'c-pause', Name: '/paused', Image: 'busybox', State: 'paused', Status: 'Paused', Created: 1758000000 },
  { ID: 'c-created', Name: '/fresh', Image: 'alpine', State: 'created', Status: 'Created', Created: 1757000000 },
  { ID: 'c-dead', Name: '/zombie', Image: 'alpine', State: 'dead', Status: 'Dead', Created: 1756000000 },
  { ID: 'c-odd', Name: '/odd', Image: 'alpine', State: 'restarting', Status: 'Weird', Created: 1755000000 },
  { ID: 'c-blank', Name: '/blank', Image: 'alpine', State: 'running', Status: '', Created: 1754000000 },
]

const images = [
  { RepoTags: ['nginx:latest', 'nginx:alpine'], ID: 'sha256:abcdef1234567890abcdef', Size: 64 * 1024 * 1024, Created: 1760000000 },
  { RepoTags: ['mid:1'], ID: 'sha256:bbb0011223344556677889900', Size: 1572864, Created: 1753000000 },
  { RepoTags: [], ID: 'sha256:fedcba0987654321fedcba', Size: 0, Created: 0 },
  { RepoTags: [], ID: '', Size: 0, Created: 0 },
]

const renderPage = (agentsOverride?: Agent[]) => {
  apiMock.getAgents.mockResolvedValue(agentsOverride ?? agents)
  apiMock.getContainers.mockResolvedValue(containers)
  apiMock.getImages.mockResolvedValue(images)
  apiMock.getContainerLogs.mockResolvedValue('\x01\x00\x00\x00\x00\x00\x00#2026-01-01 line1\n\x02raw line2\n')
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <Docker />
    </QueryClientProvider>,
  )
}

const rowOf = (cell: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('tr.ant-table-row')).find((tr) =>
    tr.textContent?.includes(cell)) as HTMLTableRowElement

const btnIn = (row: HTMLTableRowElement, label: string) =>
  Array.from(row.querySelectorAll('button')).find((b) =>
    new RegExp(label.split('').join('\\s*')).test(b.textContent || '')) as HTMLButtonElement

describe('Docker', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    canWrite = true
  })

  // After the patch the static methods' root renders for real: antd message mounting is async scheduled,
  // and destroy running before mount would make the notice start a 3s close timer after mounting - after
  // jsdom teardown this triggers window is not defined (proven on CI). So drain the mount first, then destroy
  // to clear the timer, then drain the unmount.
  afterEach(async () => {
    await new Promise((r) => setTimeout(r, 10))
    Modal.destroyAll()
    message.destroy()
    await new Promise((r) => setTimeout(r, 10))
  })

  it('无 docker agent：空态提示且不发容器查询', async () => {
    renderPage([mkAgent('ag-plain', 'plain', ['files'])])
    expect(await screen.findByText('暂无在线的 Docker Agent。请在目标主机部署 Agent 并确保可访问 /var/run/docker.sock')).toBeInTheDocument()
    expect(apiMock.getContainers).not.toHaveBeenCalled()
  })

  it('默认选中首个 docker agent：容器表与状态分档操作集', async () => {
    renderPage()
    expect(await screen.findByText('nginx')).toBeInTheDocument()
    expect(apiMock.getContainers).toHaveBeenCalledWith('ag-docker', true)
    expect(apiMock.getImages).toHaveBeenCalledWith('ag-docker')
    // Bottom agent info bar
    expect(screen.getByText(/Agent：web-01/)).toBeInTheDocument()
    // running: logs/stop/restart/pause; status Tag and time formatting
    const r1 = rowOf('nginx')
    expect(within(r1).getByText('running')).toBeInTheDocument()
    expect(btnIn(r1, '停止')).toBeTruthy()
    expect(btnIn(r1, '重启')).toBeTruthy()
    expect(btnIn(r1, '暂停')).toBeTruthy()
    // exited: start/delete; paused: unpause; table count
    const r2 = rowOf('redis')
    expect(btnIn(r2, '启动')).toBeTruthy()
    expect(btnIn(r2, '删除')).toBeTruthy()
    expect(btnIn(rowOf('paused'), '恢复')).toBeTruthy()
    expect(screen.getByText('容器 (7)')).toBeInTheDocument()
  })

  it('RBAC 无写权限：操作只剩日志', async () => {
    canWrite = false
    renderPage()
    expect(await screen.findByText('nginx')).toBeInTheDocument()
    const r1 = rowOf('nginx')
    expect(btnIn(r1, '日志')).toBeTruthy()
    expect(btnIn(r1, '停止')).toBeFalsy()
    const r2 = rowOf('redis')
    expect(btnIn(r2, '启动')).toBeFalsy()
    expect(btnIn(r2, '删除')).toBeFalsy()
  })

  it('镜像 tab：Tag 与 sha256 截断、大小格式化', async () => {
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(screen.getByText(/镜像 \(4\)/))
    })
    expect(await screen.findByText('nginx:alpine')).toBeInTheDocument()
    expect(screen.getByText('abcdef123456')).toBeInTheDocument()
    // >=10 rounds to whole units; <10 and non-byte keeps 1 decimal; 0/no timestamp shows '-'
    expect(screen.getByText('64 MB')).toBeInTheDocument()
    expect(screen.getByText('1.5 MB')).toBeInTheDocument()
    expect(screen.getAllByText('-').length).toBeGreaterThanOrEqual(2)
  })

  it('日志弹窗：标题与 tail 切换、剥离流控制头', async () => {
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('nginx'), '日志'))
    })
    expect(await screen.findByText('容器日志 — nginx')).toBeInTheDocument()
    expect(await screen.findByText(/2026-01-01 line1/)).toBeInTheDocument()
    expect(await screen.findByText(/raw line2/)).toBeInTheDocument()
    await waitFor(() => expect(apiMock.getContainerLogs).toHaveBeenCalledWith('ag-docker', 'c-run', { tail: '100', timestamps: true }))
    // Switch tail to 500 -> refetch
    fireEvent.mouseDown(document.querySelector('.ant-modal .ant-select-selector')!)
    const opt = await waitFor(() => {
      const el = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
        (o) => o.textContent === '500 行')
      if (!el) throw new Error('option not found')
      return el as HTMLElement
    })
    fireEvent.click(opt)
    await waitFor(() =>
      expect(apiMock.getContainerLogs).toHaveBeenCalledWith('ag-docker', 'c-run', { tail: '500', timestamps: true }))
  })

  it('日志弹窗点 X：onCancel 置空 logContainer 开始关闭', async () => {
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('nginx'), '日志'))
    })
    expect(await screen.findByText('容器日志 — nginx')).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-modal-close')!)
    await waitFor(() =>
      expect(document.querySelector('.ant-modal')?.className).toContain('zoom-leave'))
  })

  it('危险操作走确认弹窗：停止确认后调 stopContainer', async () => {
    apiMock.stopContainer.mockResolvedValue({})
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('nginx'), '停止'))
    })
    expect(await screen.findByText('确定要停止「nginx」吗？')).toBeInTheDocument()
    expect(apiMock.stopContainer).not.toHaveBeenCalled()
    // After a successful action the container list is refreshed with a 500ms debounce. Take the baseline before confirm: on slow machines
    // more than 500ms may pass between the stop call returning and the baseline capture, and the debounced refresh landing first would make the later comparison always false (a flake
    // reproduced under 24s+ load). The page has no polling, so the increment after confirm is the debounced refresh.
    const before = apiMock.getContainers.mock.calls.length
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-confirm-btns .ant-btn-primary')!)
    })
    await waitFor(() => expect(apiMock.stopContainer).toHaveBeenCalledWith('ag-docker', 'c-run', 10))
    await waitFor(() => expect(apiMock.getContainers.mock.calls.length).toBeGreaterThan(before))
  })

  it('非危险操作直发：启动 exited 容器不弹确认', async () => {
    apiMock.startContainer.mockResolvedValue({})
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('redis'), '启动'))
    })
    await waitFor(() => expect(apiMock.startContainer).toHaveBeenCalledWith('ag-docker', 'c-exit'))
    expect(document.querySelector('.ant-modal-confirm')).toBeNull()
  })

  it('状态动作集：created 启动/删除、dead 仅删除、未知状态仅日志', async () => {
    renderPage()
    await screen.findByText('nginx')
    // created: start + delete
    expect(btnIn(rowOf('fresh'), '启动')).toBeTruthy()
    expect(btnIn(rowOf('fresh'), '删除')).toBeTruthy()
    expect(btnIn(rowOf('fresh'), '暂停')).toBeUndefined()
    // dead: only delete (+ logs)
    expect(btnIn(rowOf('zombie'), '删除')).toBeTruthy()
    expect(btnIn(rowOf('zombie'), '启动')).toBeUndefined()
    // Unknown state: fall back to base (logs only)
    expect(btnIn(rowOf('odd'), '日志')).toBeTruthy()
    expect(btnIn(rowOf('odd'), '删除')).toBeUndefined()
  })

  it('暂停/恢复直发：pause 与 unpause 分支', async () => {
    apiMock.pauseContainer.mockResolvedValue({})
    apiMock.unpauseContainer.mockResolvedValue({})
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('nginx'), '暂停'))
    })
    await waitFor(() => expect(apiMock.pauseContainer).toHaveBeenCalledWith('ag-docker', 'c-run'))
    await act(async () => {
      fireEvent.click(btnIn(rowOf('paused'), '恢复'))
    })
    await waitFor(() => expect(apiMock.unpauseContainer).toHaveBeenCalledWith('ag-docker', 'c-pause'))
    expect(document.querySelector('.ant-modal-confirm')).toBeNull()
  })

  it('删除容器走确认：danger 确认后 removeContainer force:true', async () => {
    apiMock.removeContainer.mockResolvedValue({})
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('redis'), '删除'))
    })
    expect(await screen.findByText('确定要删除「redis」吗？')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-confirm-btns .ant-btn-dangerous')!)
    })
    await waitFor(() =>
      expect(apiMock.removeContainer).toHaveBeenCalledWith('ag-docker', 'c-exit', { force: true }))
  })

  it('重启走确认后调 restartContainer', async () => {
    apiMock.restartContainer.mockResolvedValue({})
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('nginx'), '重启'))
    })
    expect(await screen.findByText('确定要重启「nginx」吗？')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-confirm-btns .ant-btn-primary')!)
    })
    await waitFor(() => expect(apiMock.restartContainer).toHaveBeenCalledWith('ag-docker', 'c-run', 10))
  })

  it('页面刷新按钮：重拉容器与镜像并提示已刷新', async () => {
    renderPage()
    await screen.findByText('nginx')
    const beforeC = apiMock.getContainers.mock.calls.length
    const beforeI = apiMock.getImages.mock.calls.length
    // Card top-right reload (Reload icon)
    const refreshBtn = Array.from(document.querySelectorAll('button')).find(
      (b) => b.textContent?.includes('刷新') && !b.closest('.ant-modal'))
    await act(async () => {
      fireEvent.click(refreshBtn!)
    })
    await waitFor(() => expect(apiMock.getContainers.mock.calls.length).toBeGreaterThan(beforeC))
    await waitFor(() => expect(apiMock.getImages.mock.calls.length).toBeGreaterThan(beforeI))
    expect(msgSuccess).toHaveBeenCalledWith('已刷新')
  })

  it('日志弹窗刷新按钮：重拉日志', async () => {
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('nginx'), '日志'))
    })
    expect(await screen.findByText('容器日志 — nginx')).toBeInTheDocument()
    // Wait for the first fetch to finish: an in-flight fetch makes refetch dedupe
    expect(await screen.findByText(/2026-01-01 line1/)).toBeInTheDocument()
    const before = apiMock.getContainerLogs.mock.calls.length
    const logRefresh = Array.from(document.querySelectorAll('.ant-modal button')).find(
      (b) => b.textContent?.includes('刷新'))
    await act(async () => {
      fireEvent.click(logRefresh!)
    })
    await waitFor(() => expect(apiMock.getContainerLogs.mock.calls.length).toBeGreaterThan(before))
  })

  it('操作失败：message.error 带错误信息', async () => {
    apiMock.startContainer.mockRejectedValue(new Error('daemon down'))
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('redis'), '启动'))
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('操作失败: daemon down'))
  })

  it('操作进行中：对应按钮 loading 态（isPending + 变量匹配）', async () => {
    apiMock.startContainer.mockImplementation(() => new Promise(() => {}))
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('redis'), '启动'))
    })
    await waitFor(() =>
      expect(btnIn(rowOf('redis'), '启动').className).toContain('ant-btn-loading'))
    // The same-named button on other containers does not enter loading (variables.containerId matching)
    expect(btnIn(rowOf('nginx'), '日志').className).not.toContain('ant-btn-loading')
  })

  it('日志内容为空串：剥离函数早退，弹窗正常打开', async () => {
    apiMock.getContainerLogs.mockResolvedValue('')
    renderPage()
    await screen.findByText('nginx')
    await act(async () => {
      fireEvent.click(btnIn(rowOf('nginx'), '日志'))
    })
    expect(await screen.findByText('容器日志 — nginx')).toBeInTheDocument()
  })

  it('信息条：agent 无 ip 时显示 -', async () => {
    renderPage([{ ...mkAgent('ag-docker', 'web-01'), ip: '' }])
    await screen.findByText('nginx')
    expect(screen.getByText(/· IP：- ·/)).toBeInTheDocument()
  })
})

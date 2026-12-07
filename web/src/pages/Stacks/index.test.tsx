import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import Stacks from './index'
import type { Agent, StackView } from '@/types'

// Stacks: list (service ratio/offline/directory alert), create (template fill/name validation/502 terminal modal),
// detail drawer (action dispatch + task final state, compose draft save, log filter, history timeline), RBAC

const apiMock = vi.hoisted(() => ({
  getStacks: vi.fn(),
  getAgents: vi.fn(),
  saveStackCompose: vi.fn(),
  getStackDetail: vi.fn(),
  getStackTask: vi.fn(),
  getStackCompose: vi.fn(),
  getStackLogs: vi.fn(),
  getStackHistory: vi.fn(),
  stackAction: vi.fn(),
  deleteStack: vi.fn(),
  getStackGit: vi.fn(),
  pullStackGit: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

let canWrite = true
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => canWrite }))

const msgSuccess = vi.spyOn(message, 'success')
const msgInfo = vi.spyOn(message, 'info')
const msgError = vi.spyOn(message, 'error')
const msgWarning = vi.spyOn(message, 'warning')

const mkAgent = (id: string, hostname: string, caps: string[], status = 'online'): Agent =>
  ({ id, hostname, ip: '10.0.0.1', region: 'cn', zone: 'z1', status, lastSeen: '0',
     capabilities: caps.map((type) => ({ type })) }) as unknown as Agent

const agents = [
  mkAgent('ag-1111111111112', 'node-01', ['docker']),
  mkAgent('ag-2222222222223', 'off-02', ['docker'], 'offline'),
  mkAgent('ag-3', 'plain', ['files']),
]

const stacks = [
  { agentId: 'ag-1111111111112', agentName: 'node-01', name: 'blog', running: 2, total: 2, online: true,
    lastAction: 'up', lastStatus: 'success', lastDeployedAt: 1759000000 },
  { agentId: 'ag-2222222222223', agentName: 'off-02', name: 'kuma', running: 0, total: 1, online: false,
    lastAction: '', lastStatus: '', lastDeployedAt: 0 },
  { agentId: 'ag-1111111111112', agentName: 'node-01', name: 'dev', running: 1, total: 3, online: true,
    lastAction: 'restart', lastStatus: 'failed', lastDeployedAt: 1759000000 },
] as unknown as StackView[]

const mount = () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={qc}>
      <Stacks />
    </QueryClientProvider>,
  )
  return { ...view, qc }
}

const renderPage = (stackList = stacks) => {
  apiMock.getAgents.mockResolvedValue(agents)
  apiMock.getStacks.mockResolvedValue({
    stacks: stackList,
    agentInfo: {
      'ag-2222222222223': { dir: '/data/stacks', dirWritable: false, dirError: 'permission denied' },
      'ag-1111111111112': { dir: '/data/stacks', dirWritable: true },
    },
  })
  // GitBar: connected and clean by default (no alert noise; dedicated cases live in GitBar.test.tsx)
  apiMock.getStackGit.mockResolvedValue({
    enabled: true, remote: 'https://git.example/ops/stacks.git', branch: 'main',
    head: 'abc1234', remoteHead: 'abc1234', ahead: 0, behind: 0,
  })
  return mount()
}

const stackRow = (cell: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('tr.ant-table-row'))
    .find((tr) => tr.textContent?.includes(cell)) as HTMLTableRowElement

// simulate a backend 502 (axios.isAxiosError relies on the isAxiosError flag)
const axios502 = (data: string) =>
  Object.assign(new Error('Request failed'), { isAxiosError: true, response: { status: 502, data } })

describe('Stacks', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    canWrite = true
  })

  it('列表：服务比例配色、离线置灰行、目录告警与未部署占位', async () => {
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    expect(within(stackRow('blog')).getByText('2/2')).toBeInTheDocument()
    expect(within(stackRow('kuma')).getByText('0/1')).toBeInTheDocument()
    expect(within(stackRow('dev')).getByText('1/3')).toBeInTheDocument()
    expect(within(stackRow('kuma')).getByText('离线')).toBeInTheDocument()
    expect(within(stackRow('kuma')).getByText('未部署')).toBeInTheDocument()
    expect(within(stackRow('blog')).getByText('up')).toBeInTheDocument()
    expect(screen.getByText('部分 Agent 的 stacks 目录异常')).toBeInTheDocument()
    expect(screen.getByText(/permission denied/)).toBeInTheDocument()
    expect(screen.getByText('共 3 个 Stack')).toBeInTheDocument()
    // detail button disabled for an offline Stack
    const detailBtn = within(stackRow('kuma')).getByRole('button', { name: /详\s*情/ }) as HTMLButtonElement
    expect(detailBtn.disabled).toBe(true)
  })

  it('空态：无 Stack 出引导文案', async () => {
    renderPage([])
    expect(await screen.findByText('暂无 Stack，点击右上角「新建 Stack」开始部署应用')).toBeInTheDocument()
  })

  it('Git drift 提示：已接入且本地改动时展示告警（P2 ①）', async () => {
    apiMock.getAgents.mockResolvedValue(agents)
    apiMock.getStacks.mockResolvedValue({ stacks, agentInfo: {} })
    // the drift mock must be in place before mounting (renderPage would overwrite it with the clean default)
    apiMock.getStackGit.mockResolvedValue({
      enabled: true, remote: 'https://git.example/ops/stacks.git', branch: 'main',
      head: 'abc1234', remoteHead: 'def5678', ahead: 0, behind: 0,
      changes: [{ code: 'M', path: 'web/compose.yml' }],
    })
    mount()
    expect(await screen.findByText(/本地改动 1 处/)).toBeInTheDocument()
    expect(screen.getByText(/M web\/compose\.yml/)).toBeInTheDocument()
  })

  it('新建：名称校验、模板填充与合法提交', async () => {
    apiMock.saveStackCompose.mockResolvedValue({ created: true })
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建 Stack/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 Stack'))
    // empty submit -> three required-field errors
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    expect(await screen.findByText('请选择 Agent')).toBeInTheDocument()
    // antd's two required-field messages may mount in batches; a sync assert on a slow machine runs before the name message renders and blows up
    expect(await screen.findByText('请输入 Stack 名称')).toBeInTheDocument()
    // name pattern
    fireEvent.change(screen.getByLabelText('Stack 名称'), { target: { value: 'Bad Name!' } })
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    expect(await screen.findByText(/仅支持小写字母、数字/)).toBeInTheDocument()
    expect(apiMock.saveStackCompose).not.toHaveBeenCalled()
    // pick agent + template fills compose
    // rc-select listens on .ant-select-selector (parent events do not bubble to the child), mouseDown must hit the selector
    const openSelect = (ph: string) =>
      fireEvent.mouseDown(screen.getByText(ph).closest('.ant-select')!.querySelector('.ant-select-selector')!)
    openSelect('选择在线的 Docker Agent')
    // option text lives inside .ant-select-item-option-content child elements (getByText only sees direct text child nodes)
    fireEvent.click(await screen.findByText(/node-01 \(ag-/, { selector: '.ant-select-item-option-content' }))
    openSelect('选择模板或粘贴已有 compose.yml')
    fireEvent.click(await screen.findByText('WordPress 博客', { selector: '.ant-select-item-option-content' }))
    const composeArea = document.querySelector('.ant-modal textarea') as HTMLTextAreaElement
    await waitFor(() => expect(composeArea.value).toContain('wordpress:latest'))
    fireEvent.change(screen.getByLabelText('Stack 名称'), { target: { value: 'my-blog' } })
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.saveStackCompose).toHaveBeenCalledWith('ag-1111111111112', 'my-blog', {
      compose: expect.stringContaining('wordpress:latest') }))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('Stack「my-blog」创建成功，可在详情中启动部署'))
  })

  it('新建：上传 compose.yml 文件填充编辑区', async () => {
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建 Stack/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 Stack'))
    const file = new File([], 'blog.yml')
    Object.defineProperty(file, 'text', {
      value: () => Promise.resolve('services:\n  web:\n    image: nginx:alpine\n'),
    })
    const input = document.querySelector('.ant-modal input[type=file]') as HTMLInputElement
    Object.defineProperty(input, 'files', { value: [file], configurable: true })
    await act(async () => {
      fireEvent.change(input)
    })
    const composeArea = document.querySelector('.ant-modal textarea') as HTMLTextAreaElement
    await waitFor(() => expect(composeArea.value).toContain('nginx:alpine'))
    expect(msgSuccess).toHaveBeenCalledWith('已载入 blog.yml')
  })

  it('新建：上传非 yml 文件被拒绝，编辑区保持默认模板', async () => {
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建 Stack/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 Stack'))
    const file = new File([], 'Dockerfile')
    const input = document.querySelector('.ant-modal input[type=file]') as HTMLInputElement
    Object.defineProperty(input, 'files', { value: [file], configurable: true })
    await act(async () => {
      fireEvent.change(input)
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('读取失败: 仅支持 .yml / .yaml 文件'))
    const composeArea = document.querySelector('.ant-modal textarea') as HTMLTextAreaElement
    expect(composeArea.value).toContain('nginx:latest')
  })

  it('新建 502：YAML 校验失败出终端弹窗', async () => {
    apiMock.saveStackCompose.mockRejectedValue(axios502('yaml: line 3: did not find expected key'))
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建 Stack/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 Stack'))
    fireEvent.mouseDown(screen.getByText('选择在线的 Docker Agent').closest('.ant-select')!.querySelector('.ant-select-selector')!)
    fireEvent.click(await screen.findByText(/node-01 \(ag-/, { selector: '.ant-select-item-option-content' }))
    fireEvent.change(screen.getByLabelText('Stack 名称'), { target: { value: 'my-blog' } })
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('YAML 校验失败，请检查 compose.yml 内容'))
    expect(await screen.findByText('YAML 校验失败 — docker compose config 错误输出')).toBeInTheDocument()
    expect(screen.getByText(/yaml: line 3/)).toBeInTheDocument()
  })

  it('详情服务 Tab：状态比例、服务表与日志跳转接线', async () => {
    apiMock.getStackDetail.mockResolvedValue({
      running: 2, total: 2,
      services: [
        { name: 'nginx', image: 'nginx:latest', state: 'running', status: 'Up 2 hours' },
        { name: 'redis', image: 'redis:7', state: 'exited', status: '' },
      ],
    })
    apiMock.getStackLogs.mockResolvedValue({ logs: 'line1\nline2' })
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(within(stackRow('blog')).getByRole('button', { name: /详\s*情/ }))
    expect(await screen.findByText('Stack 详情 — blog')).toBeInTheDocument()
    expect(screen.getByText('在线')).toBeInTheDocument()
    expect(screen.getByText('2/2 运行中')).toBeInTheDocument()
    // service table: state Tag and status empty-value fallback (wait for detail data to render the rows)
    await screen.findByText('redis')
    const svcRow = Array.from(document.querySelectorAll('.ant-drawer tr.ant-table-row'))
      .find((tr) => tr.textContent?.includes('redis')) as HTMLTableRowElement
    expect(within(svcRow).getByText('exited')).toBeInTheDocument()
    expect(within(svcRow).getAllByText('-').length).toBeGreaterThanOrEqual(1)
    // log jump: query with service + terminal content
    fireEvent.click(within(svcRow).getByRole('button', { name: /日\s*志/ }))
    await waitFor(() => expect(apiMock.getStackLogs).toHaveBeenCalledWith(
      'ag-1111111111112', 'blog', { service: 'redis', tail: 200 }))
    expect(await screen.findByText(/line1/)).toBeInTheDocument()
  })

  it('动作下发与任务终态：启动任务成功提示并刷新服务', async () => {
    apiMock.getStackDetail.mockResolvedValue({ running: 2, total: 2, services: [] })
    apiMock.stackAction.mockResolvedValue({ taskId: 't-1' })
    apiMock.getStackTask.mockResolvedValue({ id: 't-1', status: 'success', log: '' })
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(within(stackRow('blog')).getByRole('button', { name: /详\s*情/ }))
    await screen.findByText('2/2 运行中')
    // the icon's aria-label is appended into the accessible name (e.g. play-circle with the start label), matched by suffix
    fireEvent.click(screen.getByRole('button', { name: /启动$/ }))
    await waitFor(() => expect(apiMock.stackAction).toHaveBeenCalledWith('ag-1111111111112', 'blog', 'up'))
    await waitFor(() => expect(msgInfo).toHaveBeenCalledWith('启动任务已下发，正在执行...'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('启动任务执行成功'))
    // task completion refreshes the service detail (initial + refetch; exact count depends on task polling timing)
    await waitFor(() => expect(apiMock.getStackDetail.mock.calls.length).toBeGreaterThanOrEqual(2))
  })

  it('删除任务成功后自动关闭抽屉', async () => {
    apiMock.getStackDetail.mockResolvedValue({ running: 0, total: 0, services: [] })
    apiMock.deleteStack.mockResolvedValue({ taskId: 't-2' })
    apiMock.getStackTask.mockResolvedValue({ id: 't-2', status: 'success', log: '' })
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(within(stackRow('blog')).getByRole('button', { name: /详\s*情/ }))
    expect(await screen.findByText('Stack 详情 — blog')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /删除 Stack/ }))
    expect(await screen.findByText(/确定要删除「blog」吗/)).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.deleteStack).toHaveBeenCalledWith('ag-1111111111112', 'blog'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('删除任务执行成功'))
    // drawer closes automatically
    await waitFor(() => expect(screen.queryByText('Stack 详情 — blog')).not.toBeInTheDocument())
  })

  it('compose Tab：草稿编辑保存与空内容拦截', async () => {
    apiMock.getStackDetail.mockResolvedValue({ running: 0, total: 0, services: [] })
    apiMock.getStackCompose.mockResolvedValue({
      compose: 'services:\n  web:\n    image: nginx\n', env: 'K=V',
      composeFile: '/data/stacks/blog/compose.yml', modifiedAt: 1759000000,
    })
    apiMock.saveStackCompose.mockResolvedValue({})
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(within(stackRow('blog')).getByRole('button', { name: /详\s*情/ }))
    expect(await screen.findByText('Stack 详情 — blog')).toBeInTheDocument()
    fireEvent.click(screen.getByText('compose.yml'))
    const composeArea = await screen.findByDisplayValue(/image: nginx/)
    // the path may be split across multiple text nodes; iterate all typography inside the drawer and assert presence
    await waitFor(() => {
      const texts = Array.from(document.querySelectorAll('.ant-drawer .ant-typography'))
        .map((e) => e.textContent ?? '')
      expect(texts.some((t) => t.includes('/data/stacks/blog/compose.yml'))).toBe(true)
    })
    // clear -> warning blocks; refill and edit -> save carries env
    fireEvent.change(composeArea, { target: { value: '' } })
    fireEvent.click(screen.getByRole('button', { name: /保存$/ }))
    await waitFor(() => expect(msgWarning).toHaveBeenCalledWith('compose.yml 内容不能为空'))
    expect(apiMock.saveStackCompose).not.toHaveBeenCalled()
    fireEvent.change(composeArea, { target: { value: 'services:\n  web:\n    image: nginx:1.27\n' } })
    fireEvent.click(screen.getByRole('button', { name: /保存$/ }))
    await waitFor(() => expect(apiMock.saveStackCompose).toHaveBeenCalledWith(
      'ag-1111111111112', 'blog',
      { compose: 'services:\n  web:\n    image: nginx:1.27\n', env: 'K=V' }))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('保存成功'))
  })

  it('历史 Tab：时间线三态', async () => {
    apiMock.getStackDetail.mockResolvedValue({ running: 0, total: 0, services: [] })
    apiMock.getStackHistory.mockResolvedValue({ deployments: [
      { action: 'up', status: 'success', startedAt: 1759000000, finishedAt: 1759000060 },
      { action: 'down', status: 'failed', startedAt: 1758000000, finishedAt: 1758000030 },
      { action: 'pull', status: 'running', startedAt: 1757000000, finishedAt: 0 },
    ] })
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(within(stackRow('blog')).getByRole('button', { name: /详\s*情/ }))
    expect(await screen.findByText('Stack 详情 — blog')).toBeInTheDocument()
    fireEvent.click(screen.getByText('历史'))
    expect(await screen.findByText('成功 · 60s')).toBeInTheDocument()
    expect(screen.getByText('失败 · 30s')).toBeInTheDocument()
    expect(screen.getByText('执行中 · 进行中')).toBeInTheDocument()
  })

  it('RBAC 无写权限：新建与抽屉内全部写操作隐藏', async () => {
    canWrite = false
    apiMock.getStackDetail.mockResolvedValue({ running: 1, total: 1, services: [] })
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /新建 Stack/ })).not.toBeInTheDocument()
    fireEvent.click(within(stackRow('blog')).getByRole('button', { name: /详\s*情/ }))
    expect(await screen.findByText('Stack 详情 — blog')).toBeInTheDocument()
    for (const label of [/启动$/, /停止$/, /重启$/, /拉取镜像/]) {
      expect(screen.queryByRole('button', { name: label })).not.toBeInTheDocument()
    }
    expect(screen.queryByRole('button', { name: /删除 Stack/ })).not.toBeInTheDocument()
    // read operations kept: refresh (may appear both in the list and the drawer; just assert presence)
    expect(screen.getAllByRole('button', { name: /刷新$/ }).length).toBeGreaterThanOrEqual(1)
    fireEvent.click(screen.getByText('compose.yml'))
    await waitFor(() => expect(screen.queryByRole('button', { name: /保存$/ })).not.toBeInTheDocument())
  })

  it('新建非 502 失败：创建失败提示', async () => {
    apiMock.saveStackCompose.mockRejectedValue(new Error('agent unreachable'))
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建 Stack/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 Stack'))
    fireEvent.mouseDown(screen.getByText('选择在线的 Docker Agent').closest('.ant-select')!.querySelector('.ant-select-selector')!)
    fireEvent.click(await screen.findByText(/node-01 \(ag-/, { selector: '.ant-select-item-option-content' }))
    fireEvent.change(screen.getByLabelText('Stack 名称'), { target: { value: 'my-blog' } })
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('创建失败: agent unreachable'))
  })

  it('新建弹窗取消关闭；模板可清空（未知 key 不填充）', async () => {
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建 Stack/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 Stack'))
    // clear the template after selecting (allowClear -> onChange(undefined) fills nothing)
    const openSelect = (ph: string) =>
      fireEvent.mouseDown(screen.getByText(ph).closest('.ant-select')!.querySelector('.ant-select-selector')!)
    openSelect('选择模板或粘贴已有 compose.yml')
    fireEvent.click(await screen.findByText('Nginx 静态站', { selector: '.ant-select-item-option-content' }))
    const composeArea = document.querySelector('.ant-modal textarea') as HTMLTextAreaElement
    await waitFor(() => expect(composeArea.value).toContain('nginx:latest'))
    // allowClear's clear button fires on mouseDown -> onChange(undefined): if find misses, nothing is filled
    fireEvent.mouseDown(document.querySelector('.ant-modal .ant-select-clear')!)
    // cancel (onCancel) closes the modal
    fireEvent.click(screen.getByRole('button', { name: /取\s*消/ }))
    const createModal = document.querySelector('.ant-modal')!
    await waitFor(() => expect(createModal.className).toContain('ant-zoom-leave-active'))
    fireEvent.transitionEnd(createModal)
    await waitFor(() => expect(createModal).not.toBeVisible())
  })

  it('YAML 校验失败终端弹窗可手动关闭', async () => {
    apiMock.saveStackCompose.mockRejectedValue(axios502('yaml: bad'))
    renderPage()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建 Stack/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 Stack'))
    fireEvent.mouseDown(screen.getByText('选择在线的 Docker Agent').closest('.ant-select')!.querySelector('.ant-select-selector')!)
    fireEvent.click(await screen.findByText(/node-01 \(ag-/, { selector: '.ant-select-item-option-content' }))
    fireEvent.change(screen.getByLabelText('Stack 名称'), { target: { value: 'my-blog' } })
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    expect(await screen.findByText('YAML 校验失败 — docker compose config 错误输出')).toBeInTheDocument()
    const termModal = screen.getByText('YAML 校验失败 — docker compose config 错误输出').closest('.ant-modal')!
    fireEvent.click(termModal.querySelector('.ant-modal-close')!)
    await waitFor(() => expect(termModal.className).toContain('ant-zoom-leave-active'))
    fireEvent.transitionEnd(termModal)
    await waitFor(() => expect(termModal).not.toBeVisible())
  })

  it('列表刷新按钮重查；无 Docker 能力 Agent 时新建禁用', async () => {
    apiMock.getAgents.mockResolvedValue([
      mkAgent('ag-plain', 'plain', ['files']),
      { id: 'ag-x', hostname: 'x', status: 'online' } as unknown as Agent,
    ])
    apiMock.getStacks.mockResolvedValue({ stacks: [], agentInfo: {} })
    mount()
    expect(await screen.findByText('暂无 Stack，点击右上角「新建 Stack」开始部署应用')).toBeInTheDocument()
    // agents without docker/docker-api capability and agents missing capabilities are both excluded from candidates -> create disabled
    const createBtn = screen.getByRole('button', { name: /新建 Stack/ }) as HTMLButtonElement
    expect(createBtn.disabled).toBe(true)
    const before = apiMock.getStacks.mock.calls.length
    fireEvent.click(screen.getByRole('button', { name: /刷新$/ }))
    await waitFor(() => expect(apiMock.getStacks.mock.calls.length).toBeGreaterThan(before))
  })

  it('最近部署：有动作但时间戳为 0 不渲染时间；目录告警无 dirError 兜底', async () => {
    apiMock.getAgents.mockResolvedValue(agents)
    apiMock.getStacks.mockResolvedValue({
      stacks: [{ ...stacks[0], lastDeployedAt: 0 } as unknown as StackView],
      agentInfo: {
        // dirWritable=false with no dirError: the alert row carries no parenthesized reason
        'ag-quiet': { dir: '/data/stacks', dirWritable: false },
      },
    })
    mount()
    expect(await screen.findByText('blog')).toBeInTheDocument()
    const row = stackRow('blog')
    expect(within(row).getByText('up')).toBeInTheDocument()
    expect(within(row).queryByText(/2025/)).not.toBeInTheDocument()
    expect(screen.getByText('部分 Agent 的 stacks 目录异常')).toBeInTheDocument()
    const alert = screen.getByText('部分 Agent 的 stacks 目录异常').closest('.ant-alert')!
    expect(alert.textContent).toContain('目录 /data/stacks 不可写')
    // no dirError: no parenthesized reason
    expect(alert.textContent).not.toContain('（')
  })

  it('加载中文案：Stack 列表与 Agent 下拉占位', async () => {
    let resolveStacks: (v: unknown) => void = () => {}
    let resolveAgents: (v: unknown) => void = () => {}
    apiMock.getStacks.mockImplementation(() => new Promise((r) => { resolveStacks = r }))
    apiMock.getAgents.mockImplementation(() => new Promise((r) => { resolveAgents = r }))
    const { qc } = mount()
    expect(await screen.findByText('正在加载 Stack 列表...')).toBeInTheDocument()
    // let agents load first (unlocks the create button), then re-query to trigger the isFetching placeholder branch
    resolveAgents(agents)
    await waitFor(() => expect((screen.getByRole('button', { name: /新建 Stack/ }) as HTMLButtonElement).disabled).toBe(false))
    resolveStacks({ stacks: [], agentInfo: {} })
    await screen.findByText('暂无 Stack，点击右上角「新建 Stack」开始部署应用')
    apiMock.getAgents.mockImplementation(() => new Promise(() => {}))
    await act(async () => {
      void qc.invalidateQueries({ queryKey: ['agents'] })
    })
    fireEvent.click(screen.getByRole('button', { name: /新建 Stack/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 Stack'))
    expect(await screen.findByText('正在加载 Agent 列表...')).toBeInTheDocument()
  })
})

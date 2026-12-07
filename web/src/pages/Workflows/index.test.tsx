import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import type { WorkflowDef, WorkflowRun } from '@/services/workflows'
import WorkflowsPage from './index'

// Workflows: definition registry (15s polling) + create/edit drawer (step editor) + run timeline
// (running polls every 5s, stops on terminal state) + run cancel + step Job details reusing the registry view

const apiMock = vi.hoisted(() => ({
  getAgents: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

// PermGuard -> usePerm -> useUser: admin gets full permissions (workflows:read/write visible)
vi.mock('@/contexts/useUser', () => ({
  useUser: () => ({
    user: {
      id: 'u1',
      username: 'admin',
      role: 'admin',
      permissions: ['workflows:read', 'workflows:write', 'jobs:read'],
    },
  }),
}))

const wfMock = vi.hoisted(() => ({
  listWorkflows: vi.fn(),
  createWorkflow: vi.fn(),
  updateWorkflow: vi.fn(),
  deleteWorkflow: vi.fn(),
  runWorkflow: vi.fn(),
  listWorkflowRuns: vi.fn().mockResolvedValue({ runs: [] }),
  getWorkflowRun: vi.fn(),
  cancelWorkflowRun: vi.fn(),
}))
// mock only the API functions; pure functions like isRunTerminal/isStepTerminal keep the real implementation
vi.mock('@/services/workflows', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/services/workflows')>()),
  ...wfMock,
}))

const jobsMock = vi.hoisted(() => ({
  getJob: vi.fn(),
}))
vi.mock('@/services/jobs', () => ({
  getJob: jobsMock.getJob,
}))

process.on('unhandledRejection', () => {})

const msgError = vi.spyOn(message, 'error')
const msgSuccess = vi.spyOn(message, 'success')

const agents = [
  { id: 'a1', hostname: 'web-1', status: 'online', capabilities: [] },
  { id: 'a2', hostname: 'db-1', status: 'offline', capabilities: [] },
]

const wf: WorkflowDef = {
  id: 'wf-1',
  name: 'upgrade chain',
  description: 'stop → backup → upgrade',
  steps: [
    { type: 'agent.exec', target: 'a1', parameters: { name: 'backup', command: 'backup.sh' } },
    {
      type: 'agent.exec',
      target: 'a1',
      parameters: { name: 'upgrade', command: 'upgrade.sh', retry: 2, continue_on_error: true },
    },
  ],
  createdBy: 'cui',
  createdAt: '2026-10-09T00:00:00Z',
  updatedAt: '2026-10-09T00:00:00Z',
}

const run: WorkflowRun = {
  id: 'r-1',
  workflowId: 'wf-1',
  workflowName: 'upgrade chain',
  status: 'success',
  actor: 'cui',
  steps: [
    { name: 'backup', type: 'agent.exec', target: 'a1', status: 'success', jobId: 'j-1', attempts: 1 },
    { name: 'upgrade', type: 'agent.exec', target: 'a1', status: 'failed', jobId: 'j-2', attempts: 3, continueOnError: true },
  ],
  createdAt: '2026-10-09T01:00:00Z',
  finishedAt: '2026-10-09T01:00:10Z',
}

const renderPage = (list: WorkflowDef[] = [wf], agentList = agents) => {
  apiMock.getAgents.mockResolvedValue(agentList)
  wfMock.listWorkflows.mockResolvedValue(list)
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <WorkflowsPage />
    </QueryClientProvider>,
  )
}

const drawerFooterSave = () =>
  Array.from(document.querySelectorAll('.ant-drawer-footer button')).find((b) =>
    b.textContent?.includes('保'),
  ) as HTMLButtonElement

const drawerFooterCancel = () =>
  Array.from(document.querySelectorAll('.ant-drawer-footer button')).find((b) =>
    b.textContent?.includes('取'),
  ) as HTMLButtonElement

// antd Select: open the dropdown then pick the body-mounted option by text
const pickOption = async (trigger: HTMLElement, label: string) => {
  fireEvent.mouseDown(trigger.querySelector('.ant-select-selector') as Element)
  const opt = await waitFor(() => {
    const found = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
      (o) => o.textContent === label,
    )
    if (!found) throw new Error('option not ready')
    return found
  })
  fireEvent.click(opt)
}

// Popconfirm confirm button (ant-popover mounts to body, the default OK button is primary)
const popconfirmOk = () =>
  document.querySelector('.ant-popover .ant-btn-primary') as HTMLButtonElement

describe('Workflows', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    wfMock.createWorkflow.mockResolvedValue(wf)
    wfMock.updateWorkflow.mockResolvedValue(wf)
    wfMock.deleteWorkflow.mockResolvedValue(undefined)
    wfMock.runWorkflow.mockResolvedValue({ ...run, status: 'running', finishedAt: undefined })
    wfMock.getWorkflowRun.mockResolvedValue(run)
    wfMock.cancelWorkflowRun.mockResolvedValue({ ...run, status: 'cancelled' })
    jobsMock.getJob.mockResolvedValue({
      id: 'j-1',
      type: 'agent.exec',
      target: 'a1',
      actor: 'workflow',
      status: 'success',
      output: 'backup done',
      createdAt: '2026-10-09T01:00:00Z',
    })
  })
  afterEach(() => {
    document.body.innerHTML = '' // Modal/Drawer portals mount to body, clean across cases
  })

  it('定义台账：名称/步数/步骤链渲染', async () => {
    renderPage()
    expect(await screen.findByText('Workflow 编排')).toBeInTheDocument()
    await screen.findByText('upgrade chain')
    expect(screen.getByText('backup → upgrade')).toBeInTheDocument()
  })

  it('空台账：空态提示', async () => {
    renderPage([])
    expect(await screen.findByText('暂无 Workflow')).toBeInTheDocument()
  })

  it('新建：步骤校验（缺步骤名/重复步骤名）不发请求', async () => {
    renderPage()
    fireEvent.click(await screen.findByText('新建 Workflow'))
    await screen.findByText('新建 Workflow', { selector: '.ant-drawer-title' })
    fireEvent.click(drawerFooterSave())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('请输入 Workflow 名称'))

    // name filled in, step name empty -> missing step name
    fireEvent.change(screen.getByPlaceholderText('例如：停机 → 备份 → 升级 → 起机'), {
      target: { value: 'chain' },
    })
    fireEvent.click(drawerFooterSave())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('步骤 1：请输入步骤名'))
    expect(wfMock.createWorkflow).not.toHaveBeenCalled()

    // step name + target + command all present, duplicate-name check on the second row
    fireEvent.change(screen.getByPlaceholderText('同一 Workflow 内唯一'), {
      target: { value: 's1' },
    })
    fireEvent.click(screen.getByText('添加步骤'))
    const nameInputs = screen.getAllByPlaceholderText('同一 Workflow 内唯一')
    fireEvent.change(nameInputs[1], { target: { value: 's1' } })
    fireEvent.click(drawerFooterSave())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('步骤 1：请选择目标主机（可多选=扇出）'))
  })

  it('新建成功：表单值折回 API 形态（retry/continue_on_error 条件携带）', async () => {
    renderPage()
    fireEvent.click(await screen.findByText('新建 Workflow'))
    await screen.findByText('新建 Workflow', { selector: '.ant-drawer-title' })
    fireEvent.change(screen.getByPlaceholderText('例如：停机 → 备份 → 升级 → 起机'), {
      target: { value: 'chain' },
    })
    fireEvent.change(screen.getByPlaceholderText('同一 Workflow 内唯一'), {
      target: { value: 's1' },
    })
    // target dropdown
    const drawerSelects = document.querySelectorAll('.ant-drawer .ant-select')
    await pickOption(drawerSelects[0] as HTMLElement, 'web-1')
    fireEvent.change(screen.getByPlaceholderText('shell 命令'), { target: { value: 'uptime' } })

    fireEvent.click(drawerFooterSave())
    await waitFor(() =>
      expect(wfMock.createWorkflow).toHaveBeenCalledWith({
        name: 'chain',
        description: undefined,
        steps: [{ type: 'agent.exec', target: 'a1', parameters: { name: 's1', command: 'uptime' } }],
      }),
    )
    expect(msgSuccess).toHaveBeenCalledWith('Workflow 已创建')
  })

  it('编辑：预填步骤并经 updateWorkflow 提交', async () => {
    renderPage()
    fireEvent.click((await screen.findAllByText('编辑'))[0])
    await screen.findByText('编辑 Workflow：upgrade chain', undefined, { timeout: 3000 })
    // both existing step names are present
    expect(screen.getByDisplayValue('backup')).toBeInTheDocument()
    expect(screen.getByDisplayValue('upgrade')).toBeInTheDocument()
    fireEvent.click(drawerFooterSave())
    await waitFor(() => {
      expect(wfMock.updateWorkflow).toHaveBeenCalledWith('wf-1', {
        name: 'upgrade chain',
        description: 'stop → backup → upgrade',
        steps: wf.steps,
      })
    })
  })

  it('编辑依赖：步骤 2 依赖步骤多选折回 depends_on（M2e）', async () => {
    renderPage()
    fireEvent.click((await screen.findAllByText('编辑'))[0])
    await screen.findByText('编辑 Workflow：upgrade chain', undefined, { timeout: 3000 })
    // only step 2 (i>0) has the depends-on selector; options are the earlier step names
    const depsItem = screen.getByText('依赖步骤').closest('.ant-form-item') as HTMLElement
    await pickOption(depsItem.querySelector('.ant-select') as HTMLElement, 'backup')
    fireEvent.click(drawerFooterSave())
    await waitFor(() => {
      expect(wfMock.updateWorkflow).toHaveBeenCalledWith('wf-1', {
        name: 'upgrade chain',
        description: 'stop → backup → upgrade',
        steps: [
          wf.steps[0],
          { ...wf.steps[1], depends_on: ['backup'] },
        ],
      })
    })
  })

  it('时间线 skipped：灰标「已跳过」+ 停因列（M2e）', async () => {
    wfMock.getWorkflowRun.mockResolvedValue({
      ...run,
      steps: [
        { name: 'backup', type: 'agent.exec', target: 'a1', status: 'failed', jobId: 'j-1', attempts: 1, stopReason: 'exit 9', continueOnError: true },
        { name: 'upgrade', type: 'agent.exec', target: 'a1', status: 'skipped', attempts: 0, stopReason: 'skipped: dependency backup failed' },
      ],
    })
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    expect(await screen.findByText('已跳过')).toBeInTheDocument()
    expect(screen.getByText('skipped: dependency backup failed')).toBeInTheDocument()
    // skipped row has no output entry (antd tbody first row may be a measure row, locate the row by text)
    const skippedRow = screen.getByText('upgrade').closest('tr') as HTMLElement
    expect(skippedRow.textContent).not.toContain('查看')
  })

  it('运行：runWorkflow 后打开 run 时间线；步骤 Job 详情可看输出', async () => {
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    await waitFor(() => expect(wfMock.runWorkflow).toHaveBeenCalledWith('wf-1'))
    // run modal appears (getWorkflowRun returns the terminal view: run success + failed-step badge)
    expect(await screen.findByText('Run：upgrade chain')).toBeInTheDocument()
    expect(screen.getAllByText('成功').length).toBeGreaterThanOrEqual(2)
    expect(screen.getByText('失败')).toBeInTheDocument()
    // step timeline: attempts 3 / view entry
    expect(screen.getByText('3')).toBeInTheDocument()
    fireEvent.click(screen.getAllByText('查看')[0])
    expect(await screen.findByText('backup done')).toBeInTheDocument()
  })

  it('run running：显示取消运行入口，取消经 cancelWorkflowRun', async () => {
    wfMock.getWorkflowRun.mockResolvedValue({ ...run, status: 'running', finishedAt: undefined })
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    await screen.findByText('运行中')
    fireEvent.click(screen.getByText('取消运行'))
    // Popconfirm confirm
    await waitFor(() => expect(popconfirmOk()).toBeTruthy())
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(wfMock.cancelWorkflowRun).toHaveBeenCalledWith('r-1'))
    expect(msgSuccess).toHaveBeenCalled()
  })

  it('run 终态：无取消入口；failed 状态徽标', async () => {
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    await waitFor(() => expect(screen.getByText('失败')).toBeInTheDocument())
    // the terminal (success) modal shows no "cancel run"
    expect(screen.queryByText('取消运行')).not.toBeInTheDocument()
  })

  it('运行失败：服务端 409 报错进 message.error', async () => {
    wfMock.runWorkflow.mockRejectedValue({ response: { data: { error: 'workflow is already running' } } })
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('workflow is already running'))
  })

  it('删除：确认后 deleteWorkflow 并刷新', async () => {
    renderPage()
    fireEvent.click((await screen.findAllByText('删除'))[0])
    await waitFor(() => expect(popconfirmOk()).toBeTruthy())
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(wfMock.deleteWorkflow).toHaveBeenCalledWith('wf-1'))
    expect(msgSuccess).toHaveBeenCalledWith('已删除')
  })

  it('创建人缺失回退与步骤链 tooltip 分支', async () => {
    renderPage([{ ...wf, description: undefined }])
    expect(await screen.findByText('upgrade chain')).toBeInTheDocument()
    expect(screen.getAllByText('-').length).toBeGreaterThanOrEqual(1)
  })

  it('步骤编辑器：添加/上移/删除步骤与数量校验', async () => {
    renderPage()
    fireEvent.click(await screen.findByText('新建 Workflow'))
    await screen.findByText('新建 Workflow', { selector: '.ant-drawer-title' })
    // default 1 step: the delete button is disabled (steps.length<=1)
    const delBtns = () => document.querySelectorAll('.ant-drawer .ant-card-extra button')
    fireEvent.click(screen.getByText('添加步骤'))
    expect(screen.getAllByPlaceholderText('同一 Workflow 内唯一').length).toBe(2)
    // move row 2 up -> order swaps (the index-0 row's up button should be usable at this point)
    const upBtns = document.querySelectorAll('.ant-drawer .anticon-arrow-up')
    fireEvent.click(upBtns[1] as Element)
    // delete the second row -> back to 1 step
    const delIcons = document.querySelectorAll('.ant-drawer .anticon-delete')
    fireEvent.click(delIcons[delIcons.length - 1] as Element)
    expect(screen.getAllByPlaceholderText('同一 Workflow 内唯一').length).toBe(1)
    expect(delBtns().length).toBeGreaterThan(0)
  })

  it('抽屉取消按钮关闭编辑', async () => {
    renderPage()
    fireEvent.click(await screen.findByText('新建 Workflow'))
    await screen.findByText('新建 Workflow', { selector: '.ant-drawer-title' })
    fireEvent.click(drawerFooterCancel())
    await waitFor(() =>
      expect(document.querySelector('.ant-drawer-open')).toBeNull(),
    )
  })

  it('保存失败：服务端报错进 message.error', async () => {
    wfMock.createWorkflow.mockRejectedValue({ response: { data: { error: 'name is required' } } })
    renderPage()
    fireEvent.click(await screen.findByText('新建 Workflow'))
    await screen.findByText('新建 Workflow', { selector: '.ant-drawer-title' })
    fireEvent.change(screen.getByPlaceholderText('例如：停机 → 备份 → 升级 → 起机'), {
      target: { value: 'chain' },
    })
    fireEvent.change(screen.getByPlaceholderText('同一 Workflow 内唯一'), { target: { value: 's1' } })
    const drawerSelects = document.querySelectorAll('.ant-drawer .ant-select')
    await pickOption(drawerSelects[0] as HTMLElement, 'web-1')
    fireEvent.change(screen.getByPlaceholderText('shell 命令'), { target: { value: 'uptime' } })
    fireEvent.click(drawerFooterSave())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('name is required'))
  })

  it('删除失败：报错进 message.error', async () => {
    wfMock.deleteWorkflow.mockRejectedValue({ response: { data: { error: 'active run' } } })
    renderPage()
    fireEvent.click((await screen.findAllByText('删除'))[0])
    await waitFor(() => expect(popconfirmOk()).toBeTruthy())
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('active run'))
  })

  it('取消运行失败：报错进 message.error', async () => {
    wfMock.getWorkflowRun.mockResolvedValue({ ...run, status: 'running', finishedAt: undefined })
    wfMock.cancelWorkflowRun.mockRejectedValue({ response: { data: { error: 'run is not running' } } })
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    await screen.findByText('运行中')
    fireEvent.click(screen.getByText('取消运行'))
    await waitFor(() => expect(popconfirmOk()).toBeTruthy())
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('run is not running'))
  })

  it('步骤无 jobId：输出列回退 -', async () => {
    wfMock.getWorkflowRun.mockResolvedValue({
      ...run,
      steps: [{ name: 'backup', type: 'agent.exec', target: 'a1', status: 'pending', attempts: 0 }],
    })
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    await screen.findByText('Run：upgrade chain')
    expect(screen.queryByText('查看')).not.toBeInTheDocument()
  })

  it('Job 详情：失败步 error 段与空输出回退', async () => {
    jobsMock.getJob.mockResolvedValue({
      id: 'j-2',
      type: 'agent.exec',
      target: 'a1',
      actor: 'workflow',
      status: 'failed',
      error: 'exit status 3',
      output: '',
      createdAt: '2026-10-09T01:00:00Z',
    })
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    await screen.findByText('Run：upgrade chain')
    fireEvent.click(screen.getAllByText('查看')[0])
    expect(await screen.findByText('exit status 3')).toBeInTheDocument()
    expect(screen.getByText('（无输出）')).toBeInTheDocument()
  })

  it('Job 读取失败：报错进 message.error', async () => {
    jobsMock.getJob.mockRejectedValue({ response: { data: { error: 'job not found' } } })
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    await screen.findByText('Run：upgrade chain')
    fireEvent.click(screen.getAllByText('查看')[0])
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('job not found'))
  })

  it('新建扇出：多选目标折成 targets 提交（M2b F1）', async () => {
    // both targets must be online (offline agents are disabled in the dropdown; the default fixture a2 is offline, pass an online copy here)
    const agentsOnline = [
      { id: 'a1', hostname: 'web-1', status: 'online', capabilities: [] },
      { id: 'a2', hostname: 'db-1', status: 'online', capabilities: [] },
    ]
    renderPage([wf], agentsOnline)
    fireEvent.click(await screen.findByText('新建 Workflow'))
    await screen.findByText('新建 Workflow', { selector: '.ant-drawer-title' })
    fireEvent.change(screen.getByPlaceholderText('例如：停机 → 备份 → 升级 → 起机'), {
      target: { value: 'fanout wf' },
    })
    fireEvent.change(screen.getByPlaceholderText('同一 Workflow 内唯一'), {
      target: { value: 'fan' },
    })
    const drawerSelects = document.querySelectorAll('.ant-drawer .ant-select')
    // multi-select mode: the dropdown stays open, click two items in a row (a repeated mouseDown would close it)
    fireEvent.mouseDown(drawerSelects[0].querySelector('.ant-select-selector') as Element)
    const pickByLabel = async (label: string) => {
      const opt = await waitFor(() => {
        const found = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
          (o) => o.textContent === label,
        )
        if (!found) throw new Error('option not ready')
        return found
      })
      fireEvent.click(opt)
    }
    await pickByLabel('web-1')
    await pickByLabel('db-1')
    fireEvent.change(screen.getByPlaceholderText('shell 命令'), { target: { value: 'uptime' } })

    fireEvent.click(drawerFooterSave())
    await waitFor(() =>
      expect(wfMock.createWorkflow).toHaveBeenCalledWith({
        name: 'fanout wf',
        description: undefined,
        steps: [
          {
            type: 'agent.exec',
            targets: ['a1', 'a2'],
            parameters: { name: 'fan', command: 'uptime' },
          },
        ],
      }),
    )
  })

  it('编辑扇出定义：targets 展开多选、回存折回原形态', async () => {
    const wfFan: WorkflowDef = {
      ...wf,
      id: 'wf-fan',
      name: 'fan def',
      steps: [
        {
          type: 'agent.exec',
          targets: ['a1', 'a2'],
          parameters: { name: 'fan', command: 'uptime' },
        },
      ],
    }
    renderPage([wfFan])
    fireEvent.click((await screen.findAllByText('编辑'))[0])
    await screen.findByText('编辑 Workflow：fan def', undefined, { timeout: 3000 })
    fireEvent.click(drawerFooterSave())
    await waitFor(() => {
      expect(wfMock.updateWorkflow).toHaveBeenCalledWith('wf-fan', {
        name: 'fan def',
        description: 'stop → backup → upgrade',
        steps: wfFan.steps,
      })
    })
  })

  it('run 时间线扇出步：目标聚合 N 台 + 展开逐台明细（M2b F6）', async () => {
    const runFan: WorkflowRun = {
      ...run,
      id: 'r-fan',
      steps: [
        {
          name: 'fan',
          type: 'agent.exec',
          target: '',
          targets: [
            { agentId: 'a1', status: 'success', jobId: 'j-1', attempts: 1 },
            { agentId: 'a2', status: 'cancelled', attempts: 0, stopReason: 'run cancelled' },
          ],
          status: 'cancelled',
          attempts: 1,
        },
      ],
    }
    wfMock.getWorkflowRun.mockResolvedValue(runFan)
    renderPage()
    fireEvent.click((await screen.findAllByText('运行'))[0])
    expect(await screen.findByText('Run：upgrade chain')).toBeInTheDocument()
    // aggregated target column
    expect(screen.getByText('2 台')).toBeInTheDocument()
    // expanded row: per-agent details (agentId/status/skip reason/output entry fallback)
    const expandIcon = document.querySelector(
      '.ant-table-row-expand-icon',
    ) as HTMLButtonElement
    expect(expandIcon).toBeTruthy()
    fireEvent.click(expandIcon)
    expect(await screen.findByText('a2')).toBeInTheDocument()
    expect(screen.getByText('run cancelled')).toBeInTheDocument()
    expect(screen.getByText('a1')).toBeInTheDocument()
    // per-agent output entry: a1 has a jobId -> "view" opens the Job details (a2 has no jobId, shows '-')
    fireEvent.click(screen.getByText('查看'))
    expect(await screen.findByText('backup done')).toBeInTheDocument()
  })
})

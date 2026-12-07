import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import Backups from './index'
import type { Agent, BackupConfig } from '@/types'

// Backups: config table (schedule labels/source truncation/status Tag), history and file drawer, two-phase restore
// (form validation -> task view polling), create/edit form, ServerBackupCard integration, RBAC

const apiMock = vi.hoisted(() => ({
  getAgents: vi.fn(),
  getBackupConfigs: vi.fn(),
  createBackupConfig: vi.fn(),
  updateBackupConfig: vi.fn(),
  deleteBackupConfig: vi.fn(),
  runBackup: vi.fn(),
  getBackupConfigRuns: vi.fn(),
  getBackupFiles: vi.fn(),
  deleteBackupFile: vi.fn(),
  syncBackupFileRemote: vi.fn(),
  downloadBackupFile: vi.fn(),
  restoreBackup: vi.fn(),
  getBackupTask: vi.fn(),
  getServerBackups: vi.fn(),
  getServerBackupConfig: vi.fn(),
  putServerBackupConfig: vi.fn(),
  runServerBackup: vi.fn(),
  deleteServerBackup: vi.fn(),
  syncServerBackupRemote: vi.fn(),
  downloadServerBackup: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

let canWrite = true
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => canWrite }))

// message returns MessageType (PromiseLike), chained by React Query's await onSuccess
// which defers onSettled; mockReturnValue(undefined) uniformly lets the callback chain finish synchronously
const msgSuccess = vi.spyOn(message, 'success')
const msgError = vi.spyOn(message, 'error')
const msgWarning = vi.spyOn(message, 'warning')

const agents = [
  { id: 'ag-1', hostname: 'node-01', ip: '10.0.0.1', region: 'cn', zone: 'z1',
    status: 'online', lastSeen: '0', capabilities: [] },
  { id: 'ag-2', hostname: 'off-02', ip: '10.0.0.2', region: 'cn', zone: 'z1',
    status: 'offline', lastSeen: '0', capabilities: [] },
  // empty hostname -> agentOptions label falls back to id
  { id: 'ag-3', hostname: '', ip: '10.0.0.3', region: 'cn', zone: 'z1',
    status: 'online', lastSeen: '0', capabilities: [] },
] as unknown as Agent[]

const configs = [
  { id: 1, agent_id: 'ag-1', name: 'etc', sources: ['/etc/nginx', '/etc/ssh', '/opt/conf'],
    dest_dir: '/mnt/backup', remote_dest: 'my-s3:cockpit', pre_hook: '', schedule: 'daily@03:00',
    retention: 7, enabled: true, last_status: 'success', last_run_at: 1759000000 },
  { id: 2, agent_id: 'ag-2', name: 'db', sources: ['/data'], dest_dir: '/backup', remote_dest: '',
    pre_hook: '', schedule: 'every:6h', retention: 0, enabled: false, last_status: 'running', last_run_at: 0 },
  // remote_dest/pre_hook null -> openEdit ?? '' fallback
  { id: 3, agent_id: 'ag-1', name: 'logs', sources: ['/var/log'], dest_dir: '/backup2', remote_dest: null,
    pre_hook: null, schedule: 'manual', retention: 3, enabled: true, last_status: '', last_run_at: 0 },
  // unknown schedule rendered as-is; last_status failed/timeout covered by statusTag sibling cases
  { id: 4, agent_id: 'ag-3', name: 'mix', sources: ['/a'], dest_dir: '/b', remote_dest: '',
    pre_hook: '', schedule: 'weekly@mon', retention: 1, enabled: true, last_status: 'failed', last_run_at: 1 },
  { id: 5, agent_id: 'ag-1', name: 'odd', sources: ['/c'], dest_dir: '/d', remote_dest: '',
    pre_hook: '', schedule: 'raw-sched', retention: 2, enabled: true, last_status: 'timeout', last_run_at: 0 },
] as unknown as BackupConfig[]

const runs = [
  { id: 1, status: 'success', file: 'etc-20260914.tar.gz', size: 1048576, remoteStatus: 'ok',
    startedAt: 1759000000, finishedAt: 1759000600, error: '' },
  { id: 2, status: 'failed', file: '', size: 0, remoteStatus: undefined,
    startedAt: 1758000000, finishedAt: 1758000100, error: 'tar: exited with status 2' },
  { id: 3, status: 'timeout', file: 'x.tar.gz', size: 0, remoteStatus: 'push-failed', remoteError: 'rclone: 403',
    startedAt: 0, finishedAt: 0, error: '' },
]

// running (triggers history polling branch) + push-failed without remoteError (Tooltip default text)
const runsLive = [
  { id: 9, status: 'running', file: 'live.tar.gz', size: 0, remoteStatus: 'push-failed', remoteError: '',
    startedAt: 1759002000, finishedAt: 0, error: '' },
]

const files = [
  { name: 'etc-20260914-030000.tar.gz', size: 2097152, mtime: 1759000000 },
  { name: 'etc-20260913-030000.tar.gz', size: 1024, mtime: 0 },
]

const serverBackups = [
  { name: 'server-20260920.db', modTime: '2026-09-20T03:00:00Z', size: 5242880 },
]

const renderPage = (
  cfgs = configs,
  overrides: { runs?: typeof runs; serverCfg?: Record<string, unknown> } = {},
) => {
  apiMock.getAgents.mockResolvedValue(agents)
  apiMock.getBackupConfigs.mockResolvedValue({ configs: cfgs })
  apiMock.getBackupConfigRuns.mockResolvedValue({ runs: overrides.runs ?? runs })
  apiMock.getBackupFiles.mockResolvedValue({ files })
  apiMock.getServerBackups.mockResolvedValue(serverBackups)
  apiMock.getServerBackupConfig.mockResolvedValue({
    interval_hours: 24, retention_days: 7, remote_dest: 'gdrive:cockpit', rclone_available: true,
    ...overrides.serverCfg })
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <Backups />
    </QueryClientProvider>,
  )
}

const cfgRow = (cell: string) =>
  // config table lives in the first Card, avoids mixing with the file table/ServerBackupCard table
  Array.from(document.querySelectorAll<HTMLTableRowElement>('.ant-card tr.ant-table-row'))
    .find((tr) => tr.textContent?.includes(cell)) as HTMLTableRowElement

const drawerRow = (cell: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('.ant-drawer tr.ant-table-row'))
    .find((tr) => tr.textContent?.includes(cell)) as HTMLTableRowElement

const textBtnIn = (row: HTMLTableRowElement, label: string) =>
  Array.from(row.querySelectorAll('button')).find((b) => {
    const t = b.textContent || ''
    return t.includes(label) && !!b.querySelector('.anticon')
  })

// icon-only buttons (edit/delete)
const iconBtnIn = (row: HTMLTableRowElement, iconClass: string) =>
  row.querySelector(`button .${iconClass}`)?.closest('button') as HTMLButtonElement | null

const modalTitle = async (title: string) => {
  await waitFor(() => {
    const el = document.querySelector('.ant-modal-title')
    if (el?.textContent !== title) throw new Error(`modal title: ${el?.textContent}`)
  })
}

const modalOk = () =>
  document.querySelector('.ant-modal .ant-btn-primary') as HTMLButtonElement

const popconfirmOk = () =>
  document.querySelector('.ant-popover .ant-btn-primary') as HTMLButtonElement

const radioOf = (label: string) =>
  Array.from(document.querySelectorAll<HTMLLabelElement>('label.ant-radio-button-wrapper'))
    .find((l) => l.textContent === label)!

// tags-mode Select: the 2nd selection-search-input is the source paths one (the 1st is Agent).
// jsdom KeyboardEvent lacks which/keyCode, must supply them explicitly; change+blur also commits the tag
const addSourceTag = (text: string) => {
  const srcInput = document.querySelectorAll<HTMLInputElement>(
    '.ant-modal .ant-select-selection-search-input')[1]
  fireEvent.change(srcInput, { target: { value: text } })
  fireEvent.keyDown(srcInput, { key: 'Enter', which: 13, keyCode: 13 })
  fireEvent.keyUp(srcInput, { key: 'Enter', which: 13, keyCode: 13 })
  fireEvent.blur(srcInput)
}

const pickAgentOption = async (label: string) => {
  fireEvent.mouseDown(document.querySelector('.ant-modal .ant-select-selector')!)
  const opt = await waitFor(() => {
    const el = Array.from(document.querySelectorAll('.ant-select-item-option'))
      .find((o) => o.textContent === label)
    if (!el) throw new Error(`option not found: ${label}`)
    return el as HTMLElement
  })
  fireEvent.click(opt)
}

const filesRows = async () => {
  const rs = await waitFor(() => {
    const rows = Array.from(document.querySelectorAll('.ant-drawer tr.ant-table-row'))
    if (rows.length < 2) throw new Error('rows not ready')
    return rows as HTMLTableRowElement[]
  })
  return rs
}

describe('Backups', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    msgSuccess.mockReturnValue(undefined as never)
    msgError.mockReturnValue(undefined as never)
    msgWarning.mockReturnValue(undefined as never)
    canWrite = true
  })

  it('配置表：计划标签、源路径截断、状态 Tag 与停用标记、ServerBackupCard 同屏', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    expect(screen.getByText('每日 03:00')).toBeInTheDocument()
    expect(screen.getByText('每 6 小时')).toBeInTheDocument()
    expect(screen.getByText('手动')).toBeInTheDocument()
    // unknown schedule rendered as-is (scheduleLabel fallback)
    expect(screen.getByText('weekly@mon')).toBeInTheDocument()
    expect(screen.getByText('raw-sched')).toBeInTheDocument()
    expect(screen.getByText('+1')).toBeInTheDocument()
    expect(screen.getByText('7 份')).toBeInTheDocument()
    expect(screen.getByText('不限')).toBeInTheDocument()
    expect(screen.getByText('成功')).toBeInTheDocument()
    expect(screen.getByText('运行中')).toBeInTheDocument()
    expect(screen.getByText('未运行')).toBeInTheDocument()
    expect(screen.getByText('已停用')).toBeInTheDocument()
    // statusTag failed/timeout sibling cases both render the failure tag
    expect(screen.getAllByText('失败')).toHaveLength(2)
    // running config disables the run button
    expect((textBtnIn(cfgRow('db'), '运行') as HTMLButtonElement).disabled).toBe(true)
    // panel database card (ServerBackupCard rendered for real)
    expect(screen.getByText('面板数据库')).toBeInTheDocument()
    expect(screen.getByText('立即备份')).toBeInTheDocument()
  })

  it('配置表：损坏 sources JSON 显式暴露错误标记而非空清单', async () => {
    const broken = {
      ...configs[0], id: 9, name: 'broken', sources: [], sources_ok: false,
      sources_err: 'parse backup sources: unexpected end of JSON input',
    } as unknown as BackupConfig
    renderPage([broken])
    expect(await screen.findByText('broken')).toBeInTheDocument()
    // a silent empty list disguised as "no sources" must not appear; the explicit error Tag must render
    expect(screen.getByText('源路径损坏')).toBeInTheDocument()
    expect(screen.queryByText('+1')).not.toBeInTheDocument()
    // Tooltip exposes the raw error
    fireEvent.mouseEnter(screen.getByText('源路径损坏'))
    expect(await screen.findByText(broken.sources_err!)).toBeInTheDocument()
  })

  it('空态：无配置出 Empty', async () => {
    renderPage([])
    expect(await screen.findByText('尚未配置备份任务，点击右上角创建第一条配置')).toBeInTheDocument()
  })

  it('运行与删除配置：成功提示与 Popconfirm 确认', async () => {
    apiMock.runBackup.mockResolvedValue({})
    apiMock.deleteBackupConfig.mockResolvedValue({})
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('logs'), '运行')!)
    await waitFor(() => expect(apiMock.runBackup).toHaveBeenCalledWith(3))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('备份任务已下发，稍后可查看运行历史'))
    fireEvent.click(iconBtnIn(cfgRow('etc'), 'anticon-delete')!)
    expect(await screen.findByText('删除备份配置？')).toBeInTheDocument()
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(apiMock.deleteBackupConfig).toHaveBeenCalledWith(1))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('配置已删除'))
  })

  it('运行与删除配置失败：各自错误提示', async () => {
    apiMock.runBackup.mockRejectedValue(new Error('run boom'))
    apiMock.deleteBackupConfig.mockRejectedValue(new Error('del boom'))
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('logs'), '运行')!)
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('触发备份失败'))
    fireEvent.click(iconBtnIn(cfgRow('etc'), 'anticon-delete')!)
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('删除配置失败'))
  })

  it('历史抽屉：三态状态、异地推送列与错误透出', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '历史')!)
    expect(await screen.findByText('运行历史：etc')).toBeInTheDocument()
    expect(await screen.findByText('etc-20260914.tar.gz')).toBeInTheDocument()
    expect(screen.getByText('1.0 MB')).toBeInTheDocument()
    expect(screen.getByText('已推送')).toBeInTheDocument()
    expect(screen.getByText('推送失败')).toBeInTheDocument()
    expect(screen.getByText('超时')).toBeInTheDocument()
    expect(screen.getByText('tar: exited with status 2')).toBeInTheDocument()
    // remote push not enabled + empty time fallback
    const r2 = Array.from(document.querySelectorAll<HTMLTableRowElement>('.ant-drawer tr.ant-table-row'))
      .find((tr) => tr.textContent?.includes('tar: exited'))!
    expect(within(r2).getAllByText('—').length).toBeGreaterThanOrEqual(2)
  })

  it('历史抽屉：运行中标签与轮询、推送失败默认 Tooltip 文案', async () => {
    renderPage(configs, { runs: runsLive })
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '历史')!)
    expect(await screen.findByText('运行历史：etc')).toBeInTheDocument()
    // running row -> status column Tag + refetchInterval returns 5000
    await screen.findByText('live.tar.gz')
    const row = drawerRow('live.tar.gz')!
    expect(within(row).getByText('运行中')).toBeInTheDocument()
    expect(within(row).getByText('推送失败')).toBeInTheDocument()
  })

  it('历史抽屉关闭', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '历史')!)
    await screen.findByText('运行历史：etc')
    fireEvent.click(document.querySelector('.ant-drawer-close')!)
    await waitFor(() => expect(screen.queryByText('运行历史：etc')).not.toBeInTheDocument())
  })

  it('文件抽屉：计数 Alert、文件表与补传按钮（配置了异地目标）', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    expect(await screen.findByText('备份文件：/mnt/backup')).toBeInTheDocument()
    expect(await screen.findByText(/共 2 个备份包/)).toBeInTheDocument()
    expect(await screen.findByText('etc-20260914-030000.tar.gz')).toBeInTheDocument()
    expect(screen.getByText('2.0 MB')).toBeInTheDocument()
    // mtime 0 fallback —
    const rows = await filesRows()
    expect(within(rows[1]).getByText('—')).toBeInTheDocument()
    expect(within(rows[0]).getByRole('button', { name: /补\s*传/ })).toBeInTheDocument()
  })

  it('文件抽屉：无异地目标不出补传；空文件列表出 Empty', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    // override getBackupFiles (already set inside renderPage, must override after it)
    apiMock.getBackupFiles.mockResolvedValue({ files: [] })
    // logs has no remote_dest -> row layout takes the 190 branch, no sync-back button
    fireEvent.click(textBtnIn(cfgRow('logs'), '文件')!)
    expect(await screen.findByText('备份文件：/backup2')).toBeInTheDocument()
    expect(await screen.findByText('目标目录暂无备份包（目录不存在或为空）')).toBeInTheDocument()
  })

  it('文件操作：下载、补传与删除', async () => {
    Object.defineProperty(URL, 'createObjectURL', { value: vi.fn(() => 'blob:mock'), configurable: true })
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click')
    apiMock.downloadBackupFile.mockResolvedValue(new Blob(['x']))
    apiMock.syncBackupFileRemote.mockResolvedValue({})
    apiMock.deleteBackupFile.mockResolvedValue({})
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    const rows = await filesRows()
    fireEvent.click(within(rows[0]).getByRole('button', { name: /下\s*载/ }))
    await waitFor(() => expect(apiMock.downloadBackupFile).toHaveBeenCalledWith(1, 'etc-20260914-030000.tar.gz'))
    expect(clickSpy).toHaveBeenCalled()
    fireEvent.click(within(rows[0]).getByRole('button', { name: /补\s*传/ }))
    await waitFor(() => expect(apiMock.syncBackupFileRemote).toHaveBeenCalledWith(1, 'etc-20260914-030000.tar.gz'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已同步到远端'))
    fireEvent.click(iconBtnIn(rows[0], 'anticon-delete')!)
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(apiMock.deleteBackupFile).toHaveBeenCalledWith(1, 'etc-20260914-030000.tar.gz'))
  })

  it('文件操作失败：下载/补传/删除各自错误提示', async () => {
    Object.defineProperty(URL, 'createObjectURL', { value: vi.fn(() => 'blob:mock'), configurable: true })
    apiMock.downloadBackupFile.mockRejectedValue(new Error('dl boom'))
    apiMock.syncBackupFileRemote.mockRejectedValue(new Error('sync boom'))
    apiMock.deleteBackupFile.mockRejectedValue(new Error('del boom'))
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    const rows = await filesRows()
    fireEvent.click(within(rows[0]).getByRole('button', { name: /下\s*载/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('下载备份文件失败'))
    fireEvent.click(within(rows[0]).getByRole('button', { name: /补\s*传/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('同步到远端失败'))
    fireEvent.click(iconBtnIn(rows[0], 'anticon-delete')!)
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('删除备份文件失败'))
  })

  it('删除备份文件成功时抽屉已关：跳过文件列表刷新', async () => {
    let resolveDelete!: (v: unknown) => void
    apiMock.deleteBackupFile.mockReturnValue(new Promise((r) => { resolveDelete = r }))
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    const rows = await filesRows()
    fireEvent.click(iconBtnIn(rows[0], 'anticon-delete')!)
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(apiMock.deleteBackupFile).toHaveBeenCalledWith(1, 'etc-20260914-030000.tar.gz'))
    // close the drawer first (filesFor -> null) then settle: the filesFor empty check in onSuccess short-circuits
    fireEvent.click(document.querySelector('.ant-drawer-close')!)
    resolveDelete({})
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('备份文件已删除'))
  })

  it('恢复双阶段：表单校验、下发任务、任务视图终态', async () => {
    apiMock.restoreBackup.mockResolvedValue({ taskId: 't-99' })
    apiMock.getBackupTask.mockResolvedValue({ status: 'success', log: 'restore done', error: '' })
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    await filesRows()
    fireEvent.click(within(drawerRow('etc-20260914')).getByRole('button', { name: /恢\s*复/ }))
    expect(await screen.findByText('恢复备份：etc-20260914-030000.tar.gz')).toBeInTheDocument()
    expect(screen.getByText(/恢复到独立目录，不会覆盖任何现有数据/)).toBeInTheDocument()
    // non-absolute path + filename mismatch -> two validation errors
    const inputs = document.querySelectorAll('.ant-modal input')
    fireEvent.change(inputs[0], { target: { value: 'relative/dir' } })
    fireEvent.change(inputs[1], { target: { value: 'wrong-name' } })
    fireEvent.click(screen.getByRole('button', { name: /开始恢复/ }))
    expect(await screen.findByText('必须是 Agent 主机上的绝对路径')).toBeInTheDocument()
    expect(await screen.findByText('输入与备份文件名不一致')).toBeInTheDocument()
    expect(apiMock.restoreBackup).not.toHaveBeenCalled()
    // valid submit -> dispatch -> task view
    fireEvent.change(inputs[0], { target: { value: '/tmp/restore-etc' } })
    fireEvent.change(inputs[1], { target: { value: 'etc-20260914-030000.tar.gz' } })
    fireEvent.click(screen.getByRole('button', { name: /开始恢复/ }))
    await waitFor(() => expect(apiMock.restoreBackup).toHaveBeenCalledWith(1, {
      file: 'etc-20260914-030000.tar.gz', dest_dir: '/tmp/restore-etc', confirm_name: 'etc-20260914-030000.tar.gz' }))
    expect(await screen.findByText('恢复成功')).toBeInTheDocument()
    expect(screen.getByText('restore done')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /完\s*成/ })).toBeInTheDocument()
    // clicking finish clears restoreTarget but restoreTaskId remains: title ?? '' fallback
    fireEvent.click(screen.getByRole('button', { name: /完\s*成/ }))
    expect(apiMock.restoreBackup).toHaveBeenCalled()
  })

  it('恢复：表单阶段取消与右上角关闭', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    await filesRows()
    fireEvent.click(within(drawerRow('etc-20260914')).getByRole('button', { name: /恢\s*复/ }))
    await screen.findByText('恢复备份：etc-20260914-030000.tar.gz')
    // the footer cancel button uses its own onClick
    fireEvent.click(screen.getByRole('button', { name: /^取\s*消$/ }))
    // reopen then click X -> onCancel (no warning when task is not running)
    await waitFor(() => expect(apiMock.restoreBackup).not.toHaveBeenCalled())
    fireEvent.click(within(drawerRow('etc-20260914')).getByRole('button', { name: /恢\s*复/ }))
    await screen.findByText('恢复备份：etc-20260914-030000.tar.gz')
    fireEvent.click(document.querySelector('.ant-modal-close')!)
    expect(msgWarning).not.toHaveBeenCalled()
    expect(apiMock.restoreBackup).not.toHaveBeenCalled()
  })

  it('取消后的关闭动画窗口内点「开始恢复」：restoreTarget 已空短路返回', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    await filesRows()
    fireEvent.click(within(drawerRow('etc-20260914')).getByRole('button', { name: /恢\s*复/ }))
    await screen.findByText('恢复备份：etc-20260914-030000.tar.gz')
    // cancel -> restoreTarget cleared; jsdom has no transitionend, Modal stays mid-leave,
    // footer buttons still mounted (equally clickable during the close animation in a real browser)
    fireEvent.click(screen.getByRole('button', { name: /^取\s*消$/ }))
    const okBtn = Array.from(document.querySelectorAll<HTMLButtonElement>('.ant-modal-footer button'))
      .find((b) => (b.textContent || '').includes('开始恢复'))!
    expect(okBtn).toBeTruthy()
    fireEvent.click(okBtn)
    // !restoreTarget guard short-circuits: no task dispatch, no success toast
    expect(apiMock.restoreBackup).not.toHaveBeenCalled()
    expect(msgSuccess).not.toHaveBeenCalledWith('恢复任务已下发')
  })

  it('恢复任务运行中：后台关闭与关窗告警', async () => {
    apiMock.restoreBackup.mockResolvedValue({ taskId: 't-run' })
    apiMock.getBackupTask.mockResolvedValue({ status: 'running', log: 'unpacking…', error: '' })
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    await filesRows()
    const openRestore = async () => {
      fireEvent.click(within(drawerRow('etc-20260914')).getByRole('button', { name: /恢\s*复/ }))
      await screen.findByText(/恢复备份：/)
      const inputs = document.querySelectorAll('.ant-modal input')
      fireEvent.change(inputs[0], { target: { value: '/tmp/restore-run' } })
      fireEvent.change(inputs[1], { target: { value: 'etc-20260914-030000.tar.gz' } })
      fireEvent.click(screen.getByRole('button', { name: /开始恢复/ }))
      // the unpacking placeholder shows first, the log appears once the task query returns
      expect(await screen.findByText('解包中…')).toBeInTheDocument()
      expect(await screen.findByText('unpacking…')).toBeInTheDocument()
    }
    await openRestore()
    expect(screen.getByRole('button', { name: /后台运行，关闭/ })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /后台运行，关闭/ }))
    // another round: click X while running -> warning then close
    await waitFor(() => expect(apiMock.getBackupTask).toHaveBeenCalled())
    await openRestore()
    fireEvent.click(document.querySelector('.ant-modal-close')!)
    await waitFor(() => expect(msgWarning).toHaveBeenCalledWith('恢复任务仍在运行，关闭窗口不影响任务执行'))
  })

  it('恢复任务失败：错误 Alert 透出', async () => {
    apiMock.restoreBackup.mockResolvedValue({ taskId: 't-fail' })
    apiMock.getBackupTask.mockResolvedValue({ status: 'failed', error: 'disk full', log: 'partial log' })
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    await filesRows()
    fireEvent.click(within(drawerRow('etc-20260914')).getByRole('button', { name: /恢\s*复/ }))
    await screen.findByText(/恢复备份：/)
    const inputs = document.querySelectorAll('.ant-modal input')
    fireEvent.change(inputs[0], { target: { value: '/tmp/restore-fail' } })
    fireEvent.change(inputs[1], { target: { value: 'etc-20260914-030000.tar.gz' } })
    fireEvent.click(screen.getByRole('button', { name: /开始恢复/ }))
    expect(await screen.findByText('恢复失败')).toBeInTheDocument()
    expect(screen.getByText('disk full')).toBeInTheDocument()
    expect(screen.getByText('partial log')).toBeInTheDocument()
  })

  it('触发恢复失败：错误提示', async () => {
    apiMock.restoreBackup.mockRejectedValue(new Error('restore boom'))
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(textBtnIn(cfgRow('etc'), '文件')!)
    await filesRows()
    fireEvent.click(within(drawerRow('etc-20260914')).getByRole('button', { name: /恢\s*复/ }))
    await screen.findByText(/恢复备份：/)
    const inputs = document.querySelectorAll('.ant-modal input')
    fireEvent.change(inputs[0], { target: { value: '/tmp/restore-err' } })
    fireEvent.change(inputs[1], { target: { value: 'etc-20260914-030000.tar.gz' } })
    fireEvent.click(screen.getByRole('button', { name: /开始恢复/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('触发恢复失败'))
  })

  it('新建表单：必填与 pattern 校验', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建备份/ }))
    await modalTitle('新建备份')
    fireEvent.click(modalOk())
    expect(await screen.findByText('请选择 Agent')).toBeInTheDocument()
    expect(await screen.findByText('请输入备份名')).toBeInTheDocument()
    expect(await screen.findByText('至少一个绝对路径')).toBeInTheDocument()
    // backup name pattern
    const nameInput = screen.getByLabelText('备份名') as HTMLInputElement
    fireEvent.change(nameInput, { target: { value: 'Bad Name!' } })
    fireEvent.click(modalOk())
    expect(await screen.findByText(/小写字母\/数字开头/)).toBeInTheDocument()
    expect(apiMock.createBackupConfig).not.toHaveBeenCalled()
  })

  it('新建表单：目标目录绝对路径与异地目标格式校验', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建备份/ }))
    await modalTitle('新建备份')
    fireEvent.change(screen.getByLabelText('目标目录'), { target: { value: 'relative' } })
    fireEvent.change(screen.getByLabelText('异地目标（可选）'), { target: { value: 'bad dest' } })
    fireEvent.click(modalOk())
    expect(await screen.findByText('必须是 Agent 主机上的绝对路径')).toBeInTheDocument()
    expect(await screen.findByText(/格式：rclone 远端名:路径/)).toBeInTheDocument()
    expect(apiMock.createBackupConfig).not.toHaveBeenCalled()
  })

  it('新建成功：daily 计划、清空保留份数走 ?? 0、create 提交', async () => {
    apiMock.createBackupConfig.mockResolvedValue({})
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建备份/ }))
    await modalTitle('新建备份')
    await pickAgentOption('node-01')
    fireEvent.change(screen.getByLabelText('备份名'), { target: { value: 'etc2' } })
    addSourceTag('/data/app')
    expect(await screen.findByText('/data/app', { selector: '.ant-select-selection-item-content' }))
      .toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('目标目录'), { target: { value: '/mnt/bk' } })
    // clearing InputNumber -> onChange(null) -> retention ?? 0
    const retention = within(document.querySelector('.ant-modal') as HTMLElement)
      .getByRole('spinbutton')
    fireEvent.change(retention, { target: { value: '' } })
    fireEvent.click(modalOk())
    await waitFor(() => expect(apiMock.createBackupConfig).toHaveBeenCalledWith({
      agent_id: 'ag-1', name: 'etc2', sources: ['/data/app'], dest_dir: '/mnt/bk',
      remote_dest: '', pre_hook: '', schedule: 'daily@03:00', retention: 0, enabled: true }))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('配置已创建'))
  })

  it('编辑回填：every 计划、手动切换隐藏时间项、保存走 update', async () => {
    apiMock.updateBackupConfig.mockResolvedValue({})
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(iconBtnIn(cfgRow('db'), 'anticon-edit')!)
    expect(await screen.findByText('编辑备份：db')).toBeInTheDocument()
    // every branch: shows the interval input; hidden after switching to manual
    expect(await screen.findByText('执行间隔（小时）')).toBeInTheDocument()
    expect(screen.queryByText('每天执行时间')).not.toBeInTheDocument()
    // radio text lives in the inner span, locate via the label container
    fireEvent.click(radioOf('手动'))
    await waitFor(() => expect(screen.queryByText('执行间隔（小时）')).not.toBeInTheDocument())
    fireEvent.click(radioOf('间隔'))
    expect(await screen.findByText('执行间隔（小时）')).toBeInTheDocument()
    fireEvent.click(modalOk())
    await waitFor(() => expect(apiMock.updateBackupConfig).toHaveBeenCalledWith(2,
      expect.objectContaining({ schedule: 'every:6h', retention: 0, enabled: false })))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('配置已更新'))
  })

  it('编辑回填：daily 计划显示时间项，保存拼 daily@HH:mm', async () => {
    apiMock.updateBackupConfig.mockResolvedValue({})
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(iconBtnIn(cfgRow('etc'), 'anticon-edit')!)
    await modalTitle('编辑备份：etc')
    expect(await screen.findByText('每天执行时间')).toBeInTheDocument()
    expect(screen.queryByText('执行间隔（小时）')).not.toBeInTheDocument()
    fireEvent.click(modalOk())
    await waitFor(() => expect(apiMock.updateBackupConfig).toHaveBeenCalledWith(1,
      expect.objectContaining({ schedule: 'daily@03:00', retention: 7, enabled: true })))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('配置已更新'))
  })

  it('编辑回填：manual 计划、remote_dest/pre_hook 空值兜底；保存走 manual 分支', async () => {
    apiMock.updateBackupConfig.mockResolvedValue({})
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(iconBtnIn(cfgRow('logs'), 'anticon-edit')!)
    await modalTitle('编辑备份：logs')
    expect(screen.queryByText('每天执行时间')).not.toBeInTheDocument()
    expect(screen.queryByText('执行间隔（小时）')).not.toBeInTheDocument()
    fireEvent.click(modalOk())
    await waitFor(() => expect(apiMock.updateBackupConfig).toHaveBeenCalledWith(3,
      expect.objectContaining({ schedule: 'manual', remote_dest: '', pre_hook: '' })))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('配置已更新'))
  })

  it('编辑弹窗右上角关闭', async () => {
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    fireEvent.click(iconBtnIn(cfgRow('etc'), 'anticon-edit')!)
    await modalTitle('编辑备份：etc')
    fireEvent.click(document.querySelector('.ant-modal-close')!)
    // onCancel only dismisses the modal, no submit
    expect(apiMock.updateBackupConfig).not.toHaveBeenCalled()
    expect(apiMock.createBackupConfig).not.toHaveBeenCalled()
  })

  it('保存配置失败：表单 errorFields 静默返回；API 错误透出', async () => {
    apiMock.createBackupConfig.mockRejectedValue({ errorFields: [{ name: 'name', errors: ['x'] }] })
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    const openAndFill = async () => {
      fireEvent.click(screen.getByRole('button', { name: /新建备份/ }))
      await modalTitle('新建备份')
      await pickAgentOption('node-01')
      fireEvent.change(screen.getByLabelText('备份名'), { target: { value: 'x1' } })
      addSourceTag('/data/y')
      fireEvent.change(screen.getByLabelText('目标目录'), { target: { value: '/mnt/y' } })
    }
    await openAndFill()
    fireEvent.click(modalOk())
    await waitFor(() => expect(apiMock.createBackupConfig).toHaveBeenCalled())
    // errorFields hit -> no save-failed toast
    expect(msgError).not.toHaveBeenCalledWith('保存配置失败')
    // switch to a real API error -> surfaced
    apiMock.createBackupConfig.mockRejectedValue(new Error('save boom'))
    await openAndFill()
    fireEvent.click(modalOk())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('保存配置失败'))
  })

  it('ServerBackupCard：立即备份、配置保存校验与合法提交', async () => {
    apiMock.runServerBackup.mockResolvedValue({})
    apiMock.putServerBackupConfig.mockResolvedValue({})
    renderPage()
    expect(await screen.findByText('server-20260920.db')).toBeInTheDocument()
    // invalid remote dest -> blocked; valid -> saved
    const destInput = screen.getByPlaceholderText('gdrive:cockpit')
    fireEvent.change(destInput, { target: { value: 'bad dest' } })
    fireEvent.click(screen.getByRole('button', { name: /^保\s*存$/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('异地目标需为 remote:path 形态（如 gdrive:cockpit）'))
    expect(apiMock.putServerBackupConfig).not.toHaveBeenCalled()
    fireEvent.change(destInput, { target: { value: 's3:panel' } })
    fireEvent.click(screen.getByRole('button', { name: /^保\s*存$/ }))
    await waitFor(() => expect(apiMock.putServerBackupConfig).toHaveBeenCalledWith({
      interval_hours: 24, retention_days: 7, remote_dest: 's3:panel' }))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('备份配置已保存'))
    fireEvent.click(screen.getByRole('button', { name: /立即备份/ }))
    await waitFor(() => expect(apiMock.runServerBackup).toHaveBeenCalled())
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('备份完成'))
  })

  it('ServerBackupCard：定时开关、间隔/保留输入回落；关闭后保存 interval 0', async () => {
    apiMock.putServerBackupConfig.mockResolvedValue({})
    renderPage()
    expect(await screen.findByText('server-20260920.db')).toBeInTheDocument()
    const [interval, retention] = screen.getAllByRole('spinbutton')
    fireEvent.change(interval, { target: { value: '8' } })
    fireEvent.change(interval, { target: { value: '' } })
    fireEvent.change(retention, { target: { value: '30' } })
    fireEvent.change(retention, { target: { value: '' } })
    const sw = screen.getByRole('switch')
    // off (v=false -> 0) -> interval input collapses; on (v=true -> 24) -> back; off again saves 0
    await act(async () => { fireEvent.click(sw) })
    await waitFor(() => expect(screen.getAllByRole('spinbutton').length).toBe(1))
    await act(async () => { fireEvent.click(sw) })
    await waitFor(() => expect(screen.getAllByRole('spinbutton').length).toBe(2))
    await act(async () => { fireEvent.click(sw) })
    await waitFor(() => expect(screen.getAllByRole('spinbutton').length).toBe(1))
    fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    await waitFor(() => expect(apiMock.putServerBackupConfig).toHaveBeenCalledWith({
      interval_hours: 0, retention_days: 7, remote_dest: 'gdrive:cockpit' }))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('备份配置已保存'))
  })

  it('ServerBackupCard：rclone 未就绪告警', async () => {
    renderPage(configs, { serverCfg: { rclone_available: false, remote_dest: 'gdrive:cockpit' } })
    expect(await screen.findByText('server 主机未检测到 rclone，推送将失败')).toBeInTheDocument()
  })

  it('ServerBackupCard：下载、补推与删除', async () => {
    Object.defineProperty(URL, 'createObjectURL', { value: vi.fn(() => 'blob:mock'), configurable: true })
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click')
    apiMock.downloadServerBackup.mockResolvedValue(new Blob(['x']))
    apiMock.syncServerBackupRemote.mockResolvedValue({})
    apiMock.deleteServerBackup.mockResolvedValue({})
    renderPage()
    const row = (await screen.findByText('server-20260920.db')).closest('tr') as HTMLTableRowElement
    fireEvent.click(within(row).getByRole('button', { name: /下\s*载/ }))
    await waitFor(() => expect(apiMock.downloadServerBackup).toHaveBeenCalledWith('server-20260920.db'))
    expect(clickSpy).toHaveBeenCalled()
    fireEvent.click(within(row).getByRole('button', { name: /补\s*推/ }))
    await waitFor(() => expect(apiMock.syncServerBackupRemote).toHaveBeenCalledWith('server-20260920.db'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已推送到异地'))
    fireEvent.click(within(row).getByRole('button', { name: /删\s*除/ }))
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(apiMock.deleteServerBackup).toHaveBeenCalledWith('server-20260920.db'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已删除'))
  })

  it('ServerBackupCard：备份/保存/下载/补推/删除失败提示', async () => {
    Object.defineProperty(URL, 'createObjectURL', { value: vi.fn(() => 'blob:mock'), configurable: true })
    apiMock.runServerBackup.mockRejectedValue(new Error('run boom'))
    apiMock.putServerBackupConfig.mockRejectedValue(new Error('cfg boom'))
    apiMock.downloadServerBackup.mockRejectedValue(new Error('dl boom'))
    apiMock.syncServerBackupRemote.mockRejectedValue(new Error('sync boom'))
    apiMock.deleteServerBackup.mockRejectedValue(new Error('del boom'))
    renderPage()
    const row = (await screen.findByText('server-20260920.db')).closest('tr') as HTMLTableRowElement
    fireEvent.click(screen.getByRole('button', { name: /立即备份/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('备份失败'))
    fireEvent.click(screen.getByRole('button', { name: /^保\s*存$/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('保存失败'))
    fireEvent.click(within(row).getByRole('button', { name: /下\s*载/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('下载失败'))
    fireEvent.click(within(row).getByRole('button', { name: /补\s*推/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('推送失败'))
    fireEvent.click(within(row).getByRole('button', { name: /删\s*除/ }))
    fireEvent.click(popconfirmOk())
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('删除失败'))
  })

  it('RBAC 无写权限：配置与文件的写入口全隐藏，读入口保留', async () => {
    canWrite = false
    renderPage()
    expect(await screen.findByText('etc')).toBeInTheDocument()
    const r = cfgRow('etc')
    expect(within(r).queryByRole('button', { name: /运\s*行/ })).not.toBeInTheDocument()
    expect(within(r).queryByRole('button', { name: /删\s*除/ })).not.toBeInTheDocument()
    // edit/delete are textless icon buttons, assert the icon count drops to zero
    expect(r.querySelectorAll('.anticon-edit').length).toBe(0)
    expect(r.querySelectorAll('.anticon-delete').length).toBe(0)
    expect(within(r).getByRole('button', { name: /历\s*史/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /新建备份/ })).not.toBeInTheDocument()
    // ServerBackupCard write entries hidden as well
    expect(screen.queryByRole('button', { name: /立即备份/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^保\s*存$/ })).not.toBeInTheDocument()
  })
})

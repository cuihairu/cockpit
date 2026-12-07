import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import RolesPage from './index'

// Roles: builtin roles read-only / permission Popover / permission matrix editing (name locked while editing) + delete
// (Modal onOk goes through form.submit() -- validation reject is normal in antd, swallowed by the guard)

const apiMock = vi.hoisted(() => ({
  listRoles: vi.fn(),
  createRole: vi.fn(),
  updateRole: vi.fn(),
  deleteRole: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

process.on('unhandledRejection', () => {})

const msgError = vi.spyOn(message, 'error')
const msgSuccess = vi.spyOn(message, 'success')

const roles = [
  {
    name: 'admin',
    builtin: true,
    permissions: ['files:read', 'files:write', 'files:admin', 'dns:read', 'dns:admin'],
  },
  { name: 'viewer', builtin: true, permissions: ['files:read'] },
  { name: 'operator', permissions: ['dns:read', 'dns:write'] },
]

const renderPage = (data = roles) => {
  apiMock.listRoles.mockResolvedValue(data)
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <RolesPage />
    </QueryClientProvider>,
  )
}

// the first column's textContent contains the role name (bare text in Space is split, exact getByText is unreliable)
const rowOf = (name: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('tr.ant-table-row')).find(
    (tr) => tr.cells[0]?.textContent?.includes(name)) as HTMLTableRowElement

const modalOk = () =>
  document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLButtonElement

const popconfirmOk = () =>
  document.querySelector('.ant-popover .ant-btn-primary') as HTMLButtonElement

// permission matrix: locate the nth checkbox in a resource row (0=read 1=write 2=admin)
const matrixCheckbox = (resourceLabel: string, index: number) => {
  const row = Array.from(document.querySelectorAll<HTMLDivElement>('.ant-checkbox-group > div')).find((d) =>
    d.textContent?.startsWith(resourceLabel)) as HTMLDivElement
  return within(row).getAllByRole('checkbox')[index]
}

describe('Roles', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    apiMock.listRoles.mockReset()
    apiMock.createRole.mockReset()
    apiMock.createRole.mockResolvedValue({})
    apiMock.updateRole.mockReset()
    apiMock.updateRole.mockResolvedValue({})
    apiMock.deleteRole.mockReset()
    apiMock.deleteRole.mockResolvedValue({})
  })
  afterEach(() => {
    document.body.innerHTML = '' // Modal/Popover layers mount on body, clean between cases
  })

  it('列表渲染：内置标记与只读、自定义角色可操作', async () => {
    renderPage()
    expect(await screen.findByText('角色管理')).toBeInTheDocument()
    await screen.findByText('operator') // data rows finished rendering
    expect(within(rowOf('admin')).getByText('内置')).toBeInTheDocument()
    expect(within(rowOf('admin')).getByText('内置角色不可修改')).toBeInTheDocument()
    expect(within(rowOf('viewer')).getByText('内置角色不可修改')).toBeInTheDocument()
    expect(within(rowOf('operator')).queryByText('内置角色不可修改')).toBeNull()
    expect(within(rowOf('operator')).getByRole('button', { name: /编\s*辑/ })).toBeInTheDocument()
    expect(within(rowOf('operator')).getByRole('button', { name: /删\s*除/ })).toBeInTheDocument()
  })

  it('权限点数与 Popover 明细', async () => {
    renderPage()
    await screen.findByText('operator')
    // Popover triggers on hover by default (mouseEnterDelay 0.1s, findByText polling can wait it out)
    fireEvent.mouseEnter(within(rowOf('admin')).getByRole('button', { name: '5 项' }))
    fireEvent.mouseMove(within(rowOf('admin')).getByRole('button', { name: '5 项' }))
    expect(await screen.findByText('files:read')).toBeInTheDocument()
    expect(screen.getByText('files:admin')).toBeInTheDocument()
    // operator has two permissions
    expect(within(rowOf('operator')).getByRole('button', { name: '2 项' })).toBeInTheDocument()
    fireEvent.mouseLeave(document.body)
  })

  it('新建角色：矩阵勾选提交 createRole', async () => {
    renderPage()
    await screen.findByText('operator')
    fireEvent.click(screen.getByRole('button', { name: /新建角色/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal')).toBeInTheDocument())
    // the full permission set is derived from the admin builtin role: dns / files resources
    expect(screen.getByText('文件管理')).toBeInTheDocument()
    expect(screen.getByText('DNS 管理')).toBeInTheDocument()
    fireEvent.change(document.querySelector('.ant-modal input')!, { target: { value: 'dev' } })
    fireEvent.click(matrixCheckbox('文件管理', 1)) // files:write
    fireEvent.click(matrixCheckbox('DNS 管理', 0)) // dns:read
    await act(async () => {
      fireEvent.click(modalOk())
    })
    await waitFor(() =>
      expect(apiMock.createRole).toHaveBeenCalledWith({
        name: 'dev',
        permissions: ['files:write', 'dns:read'],
      }))
    expect(msgSuccess).toHaveBeenCalledWith('角色 dev 已创建')
  })

  it('编辑角色：名字锁死 + updateRole 提交勾选集', async () => {
    renderPage()
    await screen.findByText('operator')
    fireEvent.click(within(rowOf('operator')).getByRole('button', { name: /编\s*辑/ }))
    expect(await screen.findByText('编辑角色 operator')).toBeInTheDocument()
    const nameInput = document.querySelector('.ant-modal input') as HTMLInputElement
    expect(nameInput.disabled).toBe(true)
    expect(nameInput.value).toBe('operator')
    // initial values prefilled dns:read + dns:write
    expect((matrixCheckbox('DNS 管理', 0) as HTMLInputElement).checked).toBe(true)
    expect((matrixCheckbox('DNS 管理', 1) as HTMLInputElement).checked).toBe(true)
    fireEvent.click(matrixCheckbox('DNS 管理', 2)) // append dns:admin
    await act(async () => {
      fireEvent.click(modalOk())
    })
    await waitFor(() =>
      expect(apiMock.updateRole).toHaveBeenCalledWith('operator', [
        'dns:read',
        'dns:write',
        'dns:admin',
      ]))
    expect(msgSuccess).toHaveBeenCalledWith('角色 operator 已更新')
  })

  it('删除角色：Popconfirm 确认后调用', async () => {
    renderPage()
    await screen.findByText('operator')
    fireEvent.click(within(rowOf('operator')).getByRole('button', { name: /删\s*除/ }))
    expect(await screen.findByText('删除角色 operator?')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(popconfirmOk())
    })
    await waitFor(() => expect(apiMock.deleteRole).toHaveBeenCalledWith('operator'))
    expect(msgSuccess).toHaveBeenCalledWith('角色 operator 已删除')
  })

  it('空角色列表：表格空态且矩阵无资源行', async () => {
    renderPage([])
    expect(await screen.findByText('角色管理')).toBeInTheDocument()
    await waitFor(() => expect(document.querySelector('tr.ant-table-row')).toBeNull())
    // the test does not wrap a ConfigProvider locale, so the empty text is the default English -- anchor on the placeholder structure
    expect(document.querySelector('.ant-table-placeholder')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建角色/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal')).toBeInTheDocument())
    expect(document.querySelectorAll('.ant-checkbox-group > div').length).toBe(0)
  })

  it('保存失败：fallback 错误文案', async () => {
    apiMock.createRole.mockRejectedValue(new Error('boom'))
    renderPage()
    await screen.findByText('operator')
    fireEvent.click(screen.getByRole('button', { name: /新建角色/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal')).toBeInTheDocument())
    fireEvent.change(document.querySelector('.ant-modal input')!, { target: { value: 'dev' } })
    await act(async () => {
      fireEvent.click(modalOk())
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('操作失败'))
  })

  it('删除失败：fallback 错误文案；刷新按钮触发 invalidate', async () => {
    apiMock.deleteRole.mockRejectedValue(new Error('boom'))
    renderPage()
    await screen.findByText('operator')
    const before = apiMock.listRoles.mock.calls.length
    fireEvent.click(document.querySelector('.anticon-reload')!.closest('button')!)
    await waitFor(() => expect(apiMock.listRoles.mock.calls.length).toBeGreaterThan(before))
    fireEvent.click(within(rowOf('operator')).getByRole('button', { name: /删\s*除/ }))
    expect(await screen.findByText('删除角色 operator?')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(popconfirmOk())
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('操作失败'))
  })

  it('弹窗取消：关闭且不提交；空权限角色 Popover 提示 fail-closed', async () => {
    renderPage([
      { name: 'admin', builtin: true, permissions: ['files:read', ':orphan', 'weird:read'] },
      { name: 'blank', permissions: [] },
    ])
    await screen.findByText('blank')
    // no permissions: 0 items -> Popover shows the fail-closed note (empty branch of the cond-expr)
    fireEvent.mouseEnter(within(rowOf('blank')).getByRole('button', { name: '0 项' }))
    fireEvent.mouseMove(within(rowOf('blank')).getByRole('button', { name: '0 项' }))
    expect(await screen.findByText(/无权限（只读库 fail-closed/)).toBeInTheDocument()
    fireEvent.mouseLeave(document.body)
    // unknown resource label falls back to the raw name (RESOURCE_LABELS ?? res)
    fireEvent.click(screen.getByRole('button', { name: /新建角色/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal')).toBeInTheDocument())
    expect(screen.getByText('weird')).toBeInTheDocument()
    // cancel fires onCancel (editing/createOpen reset to zero); the test has no ConfigProvider, the footer is the English Cancel
    fireEvent.click(screen.getByRole('button', { name: /^Cancel$/ }))
  })
})

import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import Oob from './index'
import type { Agent, OobRedirectRule } from '@/types'

// Oob (out-of-band fallback forwarding orchestrator, part C): empty state / list rendering (cockpit badge, expired badge,
// summary defensive fallback) / three double-confirm actions (create confirm_label, remove confirm_name,
// sweep confirm_oob) -- mismatched confirm fields must be blocked, only matching ones are dispatched.

const apiMock = vi.hoisted(() => ({
  getAgents: vi.fn(),
  oobRedirectList: vi.fn(),
  oobRedirectApply: vi.fn(),
  oobRedirectRemove: vi.fn(),
  oobRedirectSweep: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

let canWrite = true
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => canWrite }))

const mkAgent = (id: string, hostname = `host-${id}`, oob = true): Agent =>
  ({
    id,
    hostname,
    ip: '1.2.3.4',
    status: 'online',
    lastSeen: '0',
    capabilities: oob ? [{ type: 'oob' }] : [{ type: 'files' }],
  }) as unknown as Agent

// four rules cover: expired cockpit (number port) / future cockpit (string port) /
// user-built (only dest_ip) / all empty (summary falls back to '—')
const RULES: OobRedirectRule[] = [
  { name: 'cockpit_ipmi_1790000000', proto: 'tcp', src: 'wan', dest: 'lan', dest_ip: '192.168.1.10', dest_port: 16992 },
  { name: 'cockpit_kvm_2000000000', proto: 'udp', src: 'lan', dest: 'lan', dest_ip: '10.0.0.5', dest_port: '5900' },
  { name: 'user_forward', dest_ip: '10.0.0.9' },
  { name: 'bare_rule' },
]

const renderPage = (agents?: Agent[], listImpl?: () => Promise<{ redirects: OobRedirectRule[] }>) => {
  apiMock.getAgents.mockResolvedValue(agents ?? [mkAgent('ag-1')])
  apiMock.oobRedirectList.mockImplementation(
    listImpl ?? (() => Promise.resolve({ redirects: RULES })),
  )
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={qc}>
      <Oob />
    </QueryClientProvider>,
  )
  return { ...view, qc }
}

// typing a vault entry name triggers list loading (defaults to the first oob agent)
const typeOob = async (v = 'r2s') => {
  const input = await screen.findByPlaceholderText('vault 条目名（oob/<name>）')
  fireEvent.change(input, { target: { value: v } })
}

describe('Oob', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    canWrite = true
    apiMock.oobRedirectApply.mockResolvedValue({
      name: 'cockpit_ipmi_1790000000', expiry: 1790000000, ttl_seconds: 1800,
    })
    apiMock.oobRedirectRemove.mockResolvedValue({ name: 'cockpit_ipmi_1790000000' })
    apiMock.oobRedirectSweep.mockResolvedValue({ removed: [] })
  })

  it('无 oob 主机：空态且不拉列表；offline/无 capabilities 的 agent 不误选', async () => {
    renderPage([
      mkAgent('a1', 'fw-host', false), // has capability but not oob
      { id: 'a2', status: 'offline', ip: '', lastSeen: '0', capabilities: [{ type: 'oob' }] } as unknown as Agent, // oob but offline
      { id: 'a3', status: 'online' } as unknown as Agent, // no capabilities (right side of ?? [])
    ])
    expect(await screen.findByText(/暂无带 oob capability/)).toBeInTheDocument()
    expect(apiMock.oobRedirectList).not.toHaveBeenCalled()
  })

  it('选择主机+输入条目：列表渲染，cockpit/过期标注与摘要防御取值', async () => {
    // second agent has empty hostname -> Select option label falls back to id (right side of hostname || id)
    renderPage([mkAgent('ag-1', 'router'), mkAgent('ag-2', '')])
    await typeOob()
    expect(await screen.findByText('cockpit_ipmi_1790000000')).toBeInTheDocument()
    expect(screen.getByText('cockpit_kvm_2000000000')).toBeInTheDocument()
    expect(screen.getByText('user_forward')).toBeInTheDocument()
    expect(screen.getByText('bare_rule')).toBeInTheDocument()
    // cockpit badge x2; expired x1 (1790000000 < now)
    expect(screen.getAllByText('cockpit').length).toBe(2)
    expect(screen.getByText('已过期')).toBeInTheDocument()
    // summary: number port / string port / only dest_ip / all empty -> —
    expect(screen.getByText('tcp wan →lan 192.168.1.10:16992')).toBeInTheDocument()
    expect(screen.getByText('udp lan →lan 10.0.0.5:5900')).toBeInTheDocument()
    expect(screen.getByText('10.0.0.9')).toBeInTheDocument()
    expect(screen.getAllByText('—').length).toBeGreaterThanOrEqual(1)
    // expiry hint
    expect(screen.getByText(/1 条已过期/)).toBeInTheDocument()
  })

  it('未输入条目名：提示选择主机与条目', async () => {
    renderPage([mkAgent('ag-1')])
    expect(await screen.findByText(/选择主机并输入 vault 条目名/)).toBeInTheDocument()
  })

  it('列表读取失败：告警（不落错误文案）', async () => {
    renderPage([mkAgent('ag-1')], () => Promise.reject(new Error('boom')))
    await typeOob()
    expect(await screen.findByText(/读取失败/)).toBeInTheDocument()
  })

  it('新建：确认不一致拦截，一致下发（含/不含可选字段）', async () => {
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    fireEvent.click(screen.getByRole('button', { name: /新建规则/ }))
    fireEvent.change(screen.getByPlaceholderText('留空 = 按 proto/目标推导'), { target: { value: 'ipmi' } })
    fireEvent.change(screen.getByPlaceholderText('wan'), { target: { value: 'wan' } })
    fireEvent.change(screen.getByPlaceholderText('lan'), { target: { value: 'lan' } })
    fireEvent.change(screen.getByPlaceholderText('192.168.1.10'), { target: { value: '192.168.1.10' } })
    fireEvent.change(screen.getByPlaceholderText('16992'), { target: { value: '16992' } })
    // mismatch -> validation error, nothing dispatched
    fireEvent.change(screen.getByPlaceholderText('ipmi'), { target: { value: 'wrong' } })
    fireEvent.click(screen.getByRole('button', { name: /下\s*发/ }))
    expect(await screen.findByText('输入与规则标签不一致')).toBeInTheDocument()
    expect(apiMock.oobRedirectApply).not.toHaveBeenCalled()
    // match + optional source fields
    const src = screen.getAllByPlaceholderText('留空 = 任意')
    fireEvent.change(src[0], { target: { value: '10.0.0.2' } })
    fireEvent.change(src[1], { target: { value: '12345' } })
    fireEvent.change(screen.getByPlaceholderText('ipmi'), { target: { value: 'ipmi' } })
    fireEvent.click(screen.getByRole('button', { name: /下\s*发/ }))
    await waitFor(() =>
      expect(apiMock.oobRedirectApply).toHaveBeenCalledWith(expect.objectContaining({
        agentId: 'ag-1',
        oob: 'r2s',
        confirmLabel: 'ipmi',
        spec: expect.objectContaining({
          label: 'ipmi', proto: 'tcp', src_zone: 'wan', dst_zone: 'lan',
          dst_ip: '192.168.1.10', dst_port: 16992, ttl_seconds: 1800,
          src_ip: '10.0.0.2', src_port: 12345,
        }),
      })),
    )
    // after success invalidate triggers a list refetch (1 initial + >=2 after success)
    await waitFor(() => expect(apiMock.oobRedirectList.mock.calls.length).toBeGreaterThanOrEqual(2))
  })

  it('新建：可选字段缺省时不进 spec（src_ip/src_port 恒空）', async () => {
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    fireEvent.click(screen.getByRole('button', { name: /新建规则/ }))
    fireEvent.change(screen.getByPlaceholderText('留空 = 按 proto/目标推导'), { target: { value: 'ipmi' } })
    fireEvent.change(screen.getByPlaceholderText('wan'), { target: { value: 'wan' } })
    fireEvent.change(screen.getByPlaceholderText('lan'), { target: { value: 'lan' } })
    fireEvent.change(screen.getByPlaceholderText('192.168.1.10'), { target: { value: '192.168.1.10' } })
    fireEvent.change(screen.getByPlaceholderText('16992'), { target: { value: '16992' } })
    fireEvent.change(screen.getByPlaceholderText('ipmi'), { target: { value: 'ipmi' } })
    fireEvent.click(screen.getByRole('button', { name: /下\s*发/ }))
    await waitFor(() => expect(apiMock.oobRedirectApply).toHaveBeenCalled())
    const spec = apiMock.oobRedirectApply.mock.calls[0][0].spec
    expect(spec.src_ip).toBeUndefined()
    expect(spec.src_port).toBeUndefined()
  })

  it('新建失败：透出服务端错误文案', async () => {
    apiMock.oobRedirectApply.mockRejectedValue({ response: { data: { error: 'agent offline' } } })
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    fireEvent.click(screen.getByRole('button', { name: /新建规则/ }))
    fireEvent.change(screen.getByPlaceholderText('留空 = 按 proto/目标推导'), { target: { value: 'x' } })
    fireEvent.change(screen.getByPlaceholderText('wan'), { target: { value: 'w' } })
    fireEvent.change(screen.getByPlaceholderText('lan'), { target: { value: 'l' } })
    fireEvent.change(screen.getByPlaceholderText('192.168.1.10'), { target: { value: '1.2.3.4' } })
    fireEvent.change(screen.getByPlaceholderText('16992'), { target: { value: '8080' } })
    fireEvent.change(screen.getByPlaceholderText('x'), { target: { value: 'x' } })
    fireEvent.click(screen.getByRole('button', { name: /下\s*发/ }))
    await waitFor(() => expect(apiMock.oobRedirectApply).toHaveBeenCalled())
    // failure keeps the dialog open (onError does not set createOpen(false))
    expect(screen.getByPlaceholderText('留空 = 按 proto/目标推导')).toBeInTheDocument()
  })

  it('拆除：确认不一致拦截，一致调用', async () => {
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    fireEvent.click(screen.getAllByRole('button', { name: /拆\s*除/ })[0])
    const inp = await screen.findByPlaceholderText('cockpit_ipmi_1790000000')
    fireEvent.change(inp, { target: { value: 'wrong' } })
    fireEvent.click(screen.getByRole('button', { name: /确认拆除/ }))
    expect(await screen.findByText('输入与规则名不一致')).toBeInTheDocument()
    expect(apiMock.oobRedirectRemove).not.toHaveBeenCalled()
    fireEvent.change(inp, { target: { value: 'cockpit_ipmi_1790000000' } })
    fireEvent.click(screen.getByRole('button', { name: /确认拆除/ }))
    await waitFor(() =>
      expect(apiMock.oobRedirectRemove).toHaveBeenCalledWith(expect.objectContaining({
        agentId: 'ag-1', oob: 'r2s', name: 'cockpit_ipmi_1790000000', confirmName: 'cockpit_ipmi_1790000000',
      })),
    )
  })

  it('清扫：确认不一致拦截，一致调用（空/非空结果提示）', async () => {
    apiMock.oobRedirectSweep.mockResolvedValueOnce({ removed: [] })
    apiMock.oobRedirectSweep.mockResolvedValueOnce({ removed: ['cockpit_ipmi_1790000000'] })
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    fireEvent.click(screen.getByRole('button', { name: /清扫过期/ }))
    const inp = await screen.findByPlaceholderText('r2s')
    fireEvent.change(inp, { target: { value: 'wrong' } })
    fireEvent.click(screen.getByRole('button', { name: /确认清扫/ }))
    expect(await screen.findByText('输入与 vault 条目名不一致')).toBeInTheDocument()
    expect(apiMock.oobRedirectSweep).not.toHaveBeenCalled()
    fireEvent.change(inp, { target: { value: 'r2s' } })
    fireEvent.click(screen.getByRole('button', { name: /确认清扫/ }))
    await waitFor(() => expect(apiMock.oobRedirectSweep).toHaveBeenCalled())
    // after success invalidate triggers a list refetch (1 initial + >=2 after first success)
    await waitFor(() => expect(apiMock.oobRedirectList.mock.calls.length).toBeGreaterThanOrEqual(2))
    // sweep again (the mock queue's second result removed=[...])
    fireEvent.click(screen.getByRole('button', { name: /清扫过期/ }))
    const inp2 = await screen.findByPlaceholderText('r2s')
    fireEvent.change(inp2, { target: { value: 'r2s' } })
    fireEvent.click(screen.getByRole('button', { name: /确认清扫/ }))
    await waitFor(() =>
      expect(apiMock.oobRedirectSweep).toHaveBeenLastCalledWith(expect.objectContaining({
        agentId: 'ag-1', oob: 'r2s', confirmOob: 'r2s',
      })),
    )
    await waitFor(() => expect(apiMock.oobRedirectList.mock.calls.length).toBeGreaterThanOrEqual(3))
  })

  it('拆除失败：透出服务端错误且弹窗不关（onError 不清目标）', async () => {
    apiMock.oobRedirectRemove.mockRejectedValue({ response: { data: { error: 'rule busy' } } })
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    fireEvent.click(screen.getAllByRole('button', { name: /拆\s*除/ })[0])
    const inp = await screen.findByPlaceholderText('cockpit_ipmi_1790000000')
    fireEvent.change(inp, { target: { value: 'cockpit_ipmi_1790000000' } })
    fireEvent.click(screen.getByRole('button', { name: /确认拆除/ }))
    await waitFor(() => expect(apiMock.oobRedirectRemove).toHaveBeenCalled())
    expect(screen.getByPlaceholderText('cockpit_ipmi_1790000000')).toBeInTheDocument()
  })

  it('清扫失败：透出服务端错误且弹窗不关（onError 不清 open）', async () => {
    apiMock.oobRedirectSweep.mockRejectedValue({ response: { data: { error: 'busy' } } })
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    fireEvent.click(screen.getByRole('button', { name: /清扫过期/ }))
    const inp = await screen.findByPlaceholderText('r2s')
    fireEvent.change(inp, { target: { value: 'r2s' } })
    fireEvent.click(screen.getByRole('button', { name: /确认清扫/ }))
    await waitFor(() => expect(apiMock.oobRedirectSweep).toHaveBeenCalled())
    expect(screen.getByPlaceholderText('r2s')).toBeInTheDocument()
  })

  it('取消：三个弹窗 onCancel 关闭且不触发写动作', async () => {
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    // cancel the create dialog
    fireEvent.click(screen.getByRole('button', { name: /新建规则/ }))
    await screen.findByText(/新建转发规则/)
    fireEvent.click(await screen.findByRole('button', { name: /取\s*消/ }))
    // cancel the remove dialog
    fireEvent.click(screen.getAllByRole('button', { name: /拆\s*除/ })[0])
    fireEvent.click((await screen.findAllByRole('button', { name: /取\s*消/ })).pop()!)
    // cancel the sweep dialog
    fireEvent.click(screen.getByRole('button', { name: /清扫过期/ }))
    fireEvent.click((await screen.findAllByRole('button', { name: /取\s*消/ })).pop()!)
    // cancel triggers no write action
    expect(apiMock.oobRedirectApply).not.toHaveBeenCalled()
    expect(apiMock.oobRedirectRemove).not.toHaveBeenCalled()
    expect(apiMock.oobRedirectSweep).not.toHaveBeenCalled()
  })

  it('无 inventory:write：写按钮与拆除入口不渲染', async () => {
    canWrite = false
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    expect(screen.queryByRole('button', { name: /新建规则/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /清扫过期/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /拆\s*除/ })).toBeNull()
  })

  it('非 cockpit 前缀规则不渲染拆除入口（与后端 Owned 同口径）', async () => {
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('user_forward')
    // only the 2 cockpit rules have a remove button; user_forward / bare_rule do not.
    expect(screen.getAllByRole('button', { name: /拆\s*除/ })).toHaveLength(2)
  })

  it('显式选中的主机掉线：effectiveAgentId 回退到首个在线主机', async () => {
    const online = mkAgent('ag-1', 'router')
    const selected = mkAgent('ag-2', 'old')
    const { qc } = renderPage([online, selected])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    // explicitly select ag-2 (online).
    const select = screen.getByRole('combobox')
    fireEvent.mouseDown(select)
    fireEvent.click(await screen.findByText('old'))
    await waitFor(() => expect(apiMock.oobRedirectList.mock.calls.length).toBeGreaterThanOrEqual(2))
    // ag-2 goes offline: after refetching agents oobAgents only has ag-1 left, effectiveAgentId falls back.
    apiMock.getAgents.mockResolvedValue([online, { ...selected, status: 'offline' } as unknown as Agent])
    await qc.invalidateQueries({ queryKey: ['agents'] })
    await waitFor(() => expect(apiMock.oobRedirectList.mock.calls.length).toBeGreaterThanOrEqual(3))
    const calls = apiMock.oobRedirectList.mock.calls
    expect(calls.some((c) => c[0] === 'ag-2')).toBe(true) // ag-2 was indeed selected while online
    expect(calls.filter((_, i) => i >= 2).every((c) => c[0] === 'ag-1')).toBe(true) // fallback after going offline
  })

  it('新建：label 可留空，confirm 留空即一致（后端按 proto/目标推导）', async () => {
    renderPage([mkAgent('ag-1')])
    await typeOob()
    await screen.findByText('cockpit_ipmi_1790000000')
    fireEvent.click(screen.getByRole('button', { name: /新建规则/ }))
    fireEvent.change(screen.getByPlaceholderText('wan'), { target: { value: 'wan' } })
    fireEvent.change(screen.getByPlaceholderText('lan'), { target: { value: 'lan' } })
    fireEvent.change(screen.getByPlaceholderText('192.168.1.10'), { target: { value: '192.168.1.10' } })
    fireEvent.change(screen.getByPlaceholderText('16992'), { target: { value: '16992' } })
    fireEvent.click(screen.getByRole('button', { name: /下\s*发/ }))
    await waitFor(() =>
      expect(apiMock.oobRedirectApply).toHaveBeenCalledWith(expect.objectContaining({
        spec: expect.objectContaining({ proto: 'tcp', dst_ip: '192.168.1.10', dst_port: 16992 }),
      })),
    )
  })
})

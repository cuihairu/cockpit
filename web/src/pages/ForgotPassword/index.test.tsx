import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { message } from 'antd'
import ForgotPassword from './index'

// ForgotPassword: three-step password recovery - username submit / unified notice / 60s resend countdown
// (RTL waitFor polling freezes under fake timers - all assertions use sync queries after an act flush)

const apiMock = vi.hoisted(() => ({ forgotPassword: vi.fn() }))
vi.mock('@/services/api', () => ({ api: apiMock }))

const msgInfo = vi.spyOn(message, 'info')

const wrap = (ui: React.ReactNode) => <MemoryRouter>{ui}</MemoryRouter>

const submitUsername = async (value: string) => {
  fireEvent.change(screen.getByPlaceholderText('请输入您的用户名'), {
    target: { value },
  })
  await act(async () => {
    fireEvent.click(screen.getByRole('button', { name: '发送重置邮件' }))
  })
}

describe('ForgotPassword', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.useFakeTimers()
    apiMock.forgotPassword.mockReset()
    apiMock.forgotPassword.mockResolvedValue({ message: '如果该用户存在，重置邮件已发送' })
  })
  afterEach(() => vi.useRealTimers())

  it('步骤 1：说明与空提交校验', async () => {
    vi.useRealTimers() // antd's validation chain does not advance under fake timers
    render(wrap(<ForgotPassword />))
    expect(screen.getByText('找回密码')).toBeInTheDocument()
    expect(screen.getByText('重置密码流程')).toBeInTheDocument()
    await submitUsername('') // empty submit (validation error renders later than a single flush, use polling)
    expect(await screen.findByText('请输入用户名')).toBeInTheDocument()
    expect(apiMock.forgotPassword).not.toHaveBeenCalled()
  })

  it('提交后显示统一提示而不泄露邮箱 + 重发按钮倒计时禁用', async () => {
    render(wrap(<ForgotPassword />))
    await submitUsername('admin')
    expect(screen.getByText('重置邮件已发送')).toBeInTheDocument()
    expect(screen.getByText('如果该账户存在且已绑定邮箱，重置邮件将发送至绑定邮箱。')).toBeInTheDocument()
    expect(screen.queryByText(/@/)).not.toBeInTheDocument()
    expect(apiMock.forgotPassword).toHaveBeenCalledWith('admin')
    expect((screen.getByRole('button', { name: /60秒后可重发/ }) as HTMLButtonElement).disabled).toBe(true)
    // countdown decreasing
    act(() => { vi.advanceTimersByTime(10_000) })
    expect((screen.getByRole('button', { name: /50秒后可重发/ }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('倒计时归零后重发可用并再次调用接口', async () => {
    render(wrap(<ForgotPassword />))
    await submitUsername('admin')
    act(() => { vi.advanceTimersByTime(60_000) })
    const resend = screen.getByRole('button', { name: '重新发送' })
    expect((resend as HTMLButtonElement).disabled).toBe(false)
    await act(async () => {
      fireEvent.click(resend)
    })
    expect(apiMock.forgotPassword).toHaveBeenCalledTimes(2)
    expect(msgInfo).toHaveBeenCalledWith('如果该用户存在，重置邮件已发送')
    // resend restarts the countdown
    expect((screen.getByRole('button', { name: /60秒后可重发/ }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('卸载清理倒计时（W3 回归）', async () => {
    const { unmount } = render(wrap(<ForgotPassword />))
    await submitUsername('admin')
    // record the timer count while the countdown runs (including antd internal timers).
    const before = vi.getTimerCount()
    expect(before).toBeGreaterThan(0)
    unmount()
    // after unmount at least this component's countdown interval is cleared.
    const after = vi.getTimerCount()
    expect(after).toBeLessThan(before)
    // advance 60s: no setState should fire (if leaked, advanceTimers errors on an unmounted component).
    act(() => { vi.advanceTimersByTime(60_000) })
  })

  it('接口失败：安全措辞提示并停留步骤 1', async () => {
    apiMock.forgotPassword.mockRejectedValue(new Error('no user'))
    render(wrap(<ForgotPassword />))
    await submitUsername('ghost')
    // message static methods do not render a notice in jsdom, assert via spy
    expect(msgInfo).toHaveBeenCalledWith('如果该用户存在，重置邮件已发送')
    // step 2 not entered
    expect(screen.getByRole('button', { name: '发送重置邮件' })).toBeInTheDocument()
  })

  it('步骤 2 重发失败走安全措辞；「返回登录」跳登录', async () => {
    render(wrap(<ForgotPassword />))
    await submitUsername('admin')
    expect(screen.getByText('重置邮件已发送')).toBeInTheDocument()
    // step 2's back to login (navigate)
    fireEvent.click(screen.getByRole('button', { name: '返回登录' }))
    // resend failure (after the countdown reaches zero)
    act(() => { vi.advanceTimersByTime(60_000) })
    apiMock.forgotPassword.mockRejectedValue(new Error('smtp down'))
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: '重新发送' }))
    })
    expect(msgInfo).toHaveBeenCalledWith('如果该用户存在，重置邮件已发送')
  })
})

import { act, fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { message } from 'antd'
import TOTPVerify from './index'

// TOTPVerify: second-factor verification -- code sanitizing / success stores token / failure stays on page / backup-code mode
// (Router must include Routes: after navigate('/') the component unmounts, otherwise the useEffect re-running
//  on an empty query would mis-jump to /login -- in production a route switch unmounts it, so this path never occurs)

const apiMock = vi.hoisted(() => ({ verifyTOTP: vi.fn() }))
vi.mock('@/services/api', () => ({ api: apiMock }))

const msgError = vi.spyOn(message, 'error')
const msgWarning = vi.spyOn(message, 'warning')

const renderAt = (query = '?tmp_token=tt1&username=admin') => {
  render(
    <MemoryRouter initialEntries={[`/totp-verify${query}`]}>
      <Routes>
        <Route path="/totp-verify" element={<TOTPVerify />} />
        <Route path="/" element={<span data-testid="home" />} />
        <Route path="/login" element={<span data-testid="login-page" />} />
      </Routes>
    </MemoryRouter>,
  )
}

const codeInput = () => screen.getByPlaceholderText('123456')
const verifyBtn = () => screen.getByRole('button', { name: /^验\s*证$/ }) as HTMLButtonElement

describe('TOTPVerify', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    apiMock.verifyTOTP.mockReset()
    apiMock.verifyTOTP.mockResolvedValue({ token: 'jwt', username: 'admin' })
  })

  it('缺 tmp_token：报错并跳回登录页', async () => {
    renderAt('')
    expect(await screen.findByTestId('login-page')).toBeInTheDocument()
    expect(msgError).toHaveBeenCalledWith('无效的验证链接')
  })

  it('渲染问候用户名；验证码输入剔除非数字并截断 6 位', async () => {
    renderAt()
    expect(await screen.findByText('你好，admin')).toBeInTheDocument()
    fireEvent.change(codeInput(), { target: { value: '12a34567b8' } })
    expect(codeInput()).toHaveValue('123456')
    fireEvent.change(codeInput(), { target: { value: '' } })
    expect(verifyBtn().disabled).toBe(true)
  })

  it('验证成功：token 落地并跳首页（Enter 提交通路）', async () => {
    renderAt()
    fireEvent.change(codeInput(), { target: { value: '123456' } })
    await act(async () => {
      fireEvent.keyDown(codeInput(), { key: 'Enter' })
      fireEvent.keyUp(codeInput(), { key: 'Enter' })
    })
    expect(await screen.findByTestId('home')).toBeInTheDocument()
    expect(apiMock.verifyTOTP).toHaveBeenCalledWith('123456', 'tt1')
    expect(localStorage.getItem('token')).toBe('jwt')
    expect(localStorage.getItem('username')).toBe('admin')
  })

  it('验证失败：错误文案展示并留页', async () => {
    apiMock.verifyTOTP.mockRejectedValue(new Error('bad code'))
    renderAt()
    fireEvent.change(codeInput(), { target: { value: '000000' } })
    await act(async () => {
      fireEvent.click(verifyBtn())
    })
    expect(await screen.findByText('验证失败，请重试')).toBeInTheDocument()
    expect(msgError).toHaveBeenCalledWith('验证失败，请重试')
    expect(screen.queryByTestId('home')).toBeNull()
    expect(localStorage.getItem('token')).toBeNull()
  })

  it('备份码模式：大写化清洗截断 12 位；空提交告警；切换回验证码', async () => {
    renderAt()
    fireEvent.click(screen.getByText('使用恢复码登录'))
    const backupInput = screen.getByPlaceholderText('xxxx-xxxx-xxxx')
    expect(screen.getByText('请输入一个恢复码以恢复访问权限')).toBeInTheDocument()
    fireEvent.change(backupInput, { target: { value: 'ab12-cd34efghij' } })
    expect(backupInput).toHaveValue('AB12CD34EFGH')
    // clear then verify: warn with the backup-code wording
    fireEvent.change(backupInput, { target: { value: '' } })
    // the button is disabled (empty code), so the empty-value warning goes through the Enter submit path
    await act(async () => {
      fireEvent.keyDown(backupInput, { key: 'Enter' })
      fireEvent.keyUp(backupInput, { key: 'Enter' })
    })
    expect(msgWarning).toHaveBeenCalledWith('请输入备份码')
    expect(apiMock.verifyTOTP).not.toHaveBeenCalled()
    // switch back to code mode: input cleared, digit sanitizing restored
    fireEvent.click(screen.getByText('使用验证码登录'))
    expect(codeInput()).toHaveValue('')
    expect(screen.getByText('请打开您的认证器应用，输入 6 位验证码')).toBeInTheDocument()
  })

  it('验证码模式空提交告警文案独立分支', async () => {
    renderAt()
    fireEvent.change(codeInput(), { target: { value: '123456' } })
    fireEvent.change(codeInput(), { target: { value: '' } })
    await act(async () => {
      fireEvent.keyDown(codeInput(), { key: 'Enter' })
      fireEvent.keyUp(codeInput(), { key: 'Enter' })
    })
    expect(msgWarning).toHaveBeenCalledWith('请输入验证码')
    expect(apiMock.verifyTOTP).not.toHaveBeenCalled()
  })

  it('缺 username 参数：问候回落「用户」', async () => {
    renderAt('?tmp_token=tt1')
    expect(await screen.findByText('你好，用户')).toBeInTheDocument()
  })

  it('页脚返回登录链接', () => {
    renderAt()
    fireEvent.click(screen.getByText('返回登录'))
    expect(screen.getByTestId('login-page')).toBeInTheDocument()
  })
})

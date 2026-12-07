import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import GuacamoleModal from './index'
import * as desktop from '@/services/desktop'
import { message as messageError } from 'antd'

// GuacamoleModal: guacamole-common-js handles rendering/input/clipboard, this component only
// manages "request ticket -> build tunnel -> lifecycle". The ticket goes in the URL query (common-js hardcodes
// subprotocol "guacamole"), credentials only go into the ticket, never the URL (see design D3).

const created: Array<{ url?: string; connectData?: string }> = []
const readers: Array<{ ondata?: (c: string) => void; onend?: () => void }> = []
const writers: Array<{ sendText: (c: string) => void; sendEnd: () => void }> = []
const mice: Array<Record<string, unknown>> = []
const keyboards: Array<Record<string, unknown>> = []
// Timeout callback fired manually (start only registers without starting, avoids polluting other cases)
const timeoutCtl = { onTimeout: null as (() => void) | null }
const clientMock = vi.hoisted(() => ({
  connect: vi.fn((data?: string) => {
    created.push({ connectData: data })
  }),
  disconnect: vi.fn(),
  getDisplay: vi.fn(),
  sendMouseState: vi.fn(),
  sendKeyEvent: vi.fn(),
  sendSize: vi.fn(),
  createClipboardStream: vi.fn(),
  onclipboard: undefined as unknown,
  onerror: undefined as unknown,
  onstatechange: undefined as unknown,
}))

vi.mock('guacamole-common-js', () => ({
  default: {
    AudioContextFactory: {
      getAudioContext: () => acMock,
    },
    WebSocketTunnel: vi.fn(function (url: string) {
      created.push({ url })
      return {}
    }),
    Client: vi.fn(function () {
      return clientMock
    }),
    Mouse: vi.fn(function () {
      const inst: Record<string, unknown> = {}
      mice.push(inst)
      return inst
    }),
    Keyboard: vi.fn(function () {
      const inst: Record<string, unknown> = {}
      keyboards.push(inst)
      return inst
    }),
    StringReader: vi.fn(function () {
      const inst: { ondata?: (c: string) => void; onend?: () => void } = {}
      readers.push(inst)
      return inst
    }),
    StringWriter: vi.fn(function () {
      // Mirror the library's real API (sendText/sendEnd, no send) -- if the mock invented a method name,
      // the component could copy it and the test would not catch the error (that is how writer.send went false-green before)
      const inst = { sendText: vi.fn(), sendEnd: vi.fn() }
      writers.push(inst)
      return inst
    }),
  },
}))

const acMock = vi.hoisted(() => ({
  suspend: vi.fn().mockResolvedValue(undefined),
  resume: vi.fn().mockResolvedValue(undefined),
  state: 'running',
}))

const createRemoteTicket = vi.hoisted(() => vi.fn())
const vaultMocks = vi.hoisted(() => ({
  listVaultCredentials: vi.fn().mockResolvedValue([]),
  saveVaultCredential: vi.fn().mockResolvedValue(undefined),
  deleteVaultCredential: vi.fn().mockResolvedValue(undefined),
  verifyVault: vi.fn().mockResolvedValue({ token: 'vt-1', expiresAt: '' }),
  hasVaultToken: vi.fn(() => false),
}))
vi.mock('@/services/remote', () => ({ createRemoteTicket, ...vaultMocks }))

vi.mock('@/hooks/useConnectionTimeout', () => ({
  useConnectionTimeout: ({ onTimeout }: { onTimeout: () => void }) => ({
    start: () => {
      timeoutCtl.onTimeout = onTimeout
    },
    clear: vi.fn(),
    reset: vi.fn(),
  }),
}))

const msgError = vi.spyOn(console, 'error').mockImplementation(() => {})
const msgMessageError = vi.spyOn(messageError, 'error')
const msgMessageWarning = vi.spyOn(messageError, 'warning')

const props = {
  visible: true,
  onClose: vi.fn(),
  agentId: 'ag1',
  host: '10.0.0.9',
  port: 3389,
  protocol: 'rdp' as const,
}

describe('GuacamoleModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    created.length = 0
    readers.length = 0
    writers.length = 0
    mice.length = 0
    keyboards.length = 0
    timeoutCtl.onTimeout = null
    msgMessageError.mockClear()
    msgMessageWarning.mockClear()
    clientMock.getDisplay.mockReturnValue({ getElement: () => document.createElement('canvas') })
    acMock.suspend.mockClear()
    acMock.resume.mockClear()
    createRemoteTicket.mockResolvedValue({ ticket: 'tk-1', expiresAt: '' })
  })

  it('初始出凭据表单（RDP：用户名必填 + 密码/域），不建隧道', () => {
    render(<GuacamoleModal {...props} />)
    expect(screen.getByText('用户名')).toBeInTheDocument()
    expect(screen.getByText('密码')).toBeInTheDocument()
    expect(screen.getByText('域')).toBeInTheDocument()
    expect(createRemoteTicket).not.toHaveBeenCalled()
    expect(clientMock.connect).not.toHaveBeenCalled()
  })

  it('凭据阶段「取消」：handleClose 清理并通知 onClose', () => {
    render(<GuacamoleModal {...props} />)
    fireEvent.click(screen.getByRole('button', { name: /取\s*消/ }))
    expect(props.onClose).toHaveBeenCalledTimes(1)
    expect(createRemoteTicket).not.toHaveBeenCalled()
  })

  it('票据未返回即关闭：不建隧道、不 connect（孤儿隧道回归）', async () => {
    let resolveTicket!: (v: { ticket: string; expiresAt: string }) => void
    const pending = new Promise<{ ticket: string; expiresAt: string }>((res) => {
      resolveTicket = res
    })
    createRemoteTicket.mockReturnValue(pending)

    const { rerender } = render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByPlaceholderText('password'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(createRemoteTicket).toHaveBeenCalled())

    // Close: parent sets visible=false directly (not via handleClose), the in-flight ticket must be voided once it returns
    rerender(<GuacamoleModal {...props} visible={false} />)
    await act(async () => {
      resolveTicket({ ticket: 'tk-x', expiresAt: '' })
    })

    expect(clientMock.connect).not.toHaveBeenCalled()
    expect(created.some((c) => c.url)).toBe(false) // no WebSocketTunnel created
  })

  it('保存到保险箱在途即关闭：作废连接不建隧道', async () => {
    vaultMocks.hasVaultToken.mockReturnValue(false)
    let resolveSave!: () => void
    const pendingSave = new Promise<void>((res) => {
      resolveSave = res
    })
    // mockReturnValueOnce: applies to this call only, so a stale implementation not cleared by clearAllMocks does not leak into later cases
    vaultMocks.saveVaultCredential.mockReturnValueOnce(pendingSave)

    const { rerender } = render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByPlaceholderText('(可选) 口令认证'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByText(/保存凭据到服务器/))
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    // second verification -> handleVaultVerified continues the save-connect, the save is still in flight
    expect(await screen.findByText('验证以保存凭据')).toBeInTheDocument()
    fireEvent.change(await screen.findByPlaceholderText('登录密码'), { target: { value: 'admin-pw' } })
    fireEvent.click(screen.getByRole('button', { name: /验\s*证/ }))
    await waitFor(() => expect(vaultMocks.saveVaultCredential).toHaveBeenCalled())

    rerender(<GuacamoleModal {...props} visible={false} />)
    await act(async () => {
      resolveSave()
    })

    expect(clientMock.connect).not.toHaveBeenCalled()
    expect(created.some((c) => c.url)).toBe(false)
  })

  it('票据失败但已关闭：catch 早退不弹错误', async () => {
    let rejectTicket!: (e: Error) => void
    const pending = new Promise<{ ticket: string; expiresAt: string }>((_, rej) => {
      rejectTicket = rej
    })
    createRemoteTicket.mockReturnValue(pending)

    const { rerender } = render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), { target: { value: 'ops' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(createRemoteTicket).toHaveBeenCalled())

    rerender(<GuacamoleModal {...props} visible={false} />)
    await act(async () => {
      rejectTicket(new Error('net down'))
    })

    expect(clientMock.connect).not.toHaveBeenCalled()
    expect(msgMessageError).not.toHaveBeenCalledWith('net down')
  })

  it('VNC 只出密码框', () => {
    render(<GuacamoleModal {...props} protocol="vnc" port={5900} />)
    expect(screen.getByText('VNC 密码')).toBeInTheDocument()
    expect(screen.queryByText('用户名')).not.toBeInTheDocument()
  })

  it('SSH 表单：用户名必填 + 可选口令/私钥（无私钥域不传 private_key）', async () => {
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    expect(screen.getByText('用户名')).toBeInTheDocument()
    expect(screen.getByText('密码')).toBeInTheDocument()
    expect(screen.getByText('私钥')).toBeInTheDocument()
    expect(screen.queryByText('域')).not.toBeInTheDocument()
    expect(screen.queryByText('VNC 密码')).not.toBeInTheDocument()

    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    expect(createRemoteTicket).toHaveBeenCalledWith(
      expect.objectContaining({
        protocol: 'ssh',
        port: 22,
        username: 'ops',
        privateKey: undefined,
      }),
    )
  })

  it('SSH 提交私钥：privateKey 进票据（服务端转 guacd private-key base64）', async () => {
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    const pem = '-----BEGIN OPENSSH PRIVATE KEY-----\nKEY\n-----END OPENSSH PRIVATE KEY-----'
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.change(
      screen.getByPlaceholderText('(可选) -----BEGIN OPENSSH PRIVATE KEY-----'),
      { target: { value: pem } },
    )
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    expect(createRemoteTicket).toHaveBeenCalledWith(
      expect.objectContaining({ protocol: 'ssh', username: 'ops', privateKey: pem }),
    )
  })

  it('SSH 空用户名拦截（必填校验与 RDP 同款）', async () => {
    // after the previous case submitted successfully, saveDesktopConfig stored a recent config under the same key (username=ops),
    // and getRecentDesktopConfig would prefill and bypass the required check -- clear storage first before asserting the block
    localStorage.clear()
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    expect(await screen.findByText('请输入用户名')).toBeInTheDocument()
    expect(createRemoteTicket).not.toHaveBeenCalled()
  })

  it('空用户名拦截，不取票据', async () => {
    render(<GuacamoleModal {...props} />)
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    expect(await screen.findByText('请输入用户名')).toBeInTheDocument()
    expect(createRemoteTicket).not.toHaveBeenCalled()
  })

  it('提交凭据：票据带凭据、connect 落 URL query、Display 挂载', async () => {
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.change(screen.getByPlaceholderText('password'), {
      target: { value: 'pw' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())

    // credentials only go into the ticket (the server puts them into guacd's connect instruction), zero credentials on the browser side
    expect(createRemoteTicket).toHaveBeenCalledWith(
      expect.objectContaining({
        agentId: 'ag1',
        host: '10.0.0.9',
        port: 3389,
        protocol: 'rdp',
        username: 'alice',
        password: 'pw',
      }),
    )
    // connect(data) lands in the WS URL query (common-js hardcoded subprotocol)
    expect(clientMock.connect).toHaveBeenCalledWith('ticket=tk-1')
    expect(clientMock.getDisplay).toHaveBeenCalled()
  })

  it('票据失败回凭据表单并提示', async () => {
    createRemoteTicket.mockRejectedValue(new Error('ticket down'))
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(screen.getByText('ticket down')).toBeInTheDocument())
    expect(screen.getByText('用户名')).toBeInTheDocument()
  })

  it('分辨率切换发 sendSize；断开按钮 disconnect 并回表单', async () => {
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())

    // resolution dropdown (RemoteToolbar's Select)
    fireEvent.click(screen.getByText('分辨率'))
    fireEvent.click((await screen.findAllByText('1920 x 1080'))[0])
    await waitFor(() => expect(clientMock.sendSize).toHaveBeenCalledWith(1920, 1080))

    // the RemoteToolbar disconnect button is icon-only: take the last button in the toolbar
    const btns = document.querySelectorAll('button')
    fireEvent.click(btns[btns.length - 1])
    await waitFor(() => expect(clientMock.disconnect).toHaveBeenCalled())
    expect(screen.getByText('用户名')).toBeInTheDocument()
  })

  it('onerror 断开回表单并提示；卸载清理 disconnect', async () => {
    const { unmount } = render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())

    await act(async () => {
      ;(clientMock.onerror as (s: { message: string }) => void)({ message: 'boom' })
    })
    expect(screen.getByText('用户名')).toBeInTheDocument()

    clientMock.disconnect.mockClear()
    unmount()
    expect(clientMock.disconnect).toHaveBeenCalled()
    void msgError
  })

  it('visible=false：不读最近配置、不取票据', () => {
    const recentSpy = vi.spyOn(desktop, 'getRecentDesktopConfig')
    render(<GuacamoleModal {...props} visible={false} />)
    expect(recentSpy).not.toHaveBeenCalled()
    expect(createRemoteTicket).not.toHaveBeenCalled()
    recentSpy.mockRestore()
  })

  it('VNC 提交：username 缺省以空串落最近配置', async () => {
    localStorage.clear()
    render(<GuacamoleModal {...props} protocol="vnc" port={5900} />)
    fireEvent.change(screen.getByPlaceholderText('(可选) VNC 密码'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    await waitFor(() => {
      const saved = JSON.parse(localStorage.getItem('desktop_configs') ?? '[]') as Array<{ username: string }>
      expect(saved.some((c) => c.username === '')).toBe(true)
    })
  })

  it('onerror 无 message：兜底文案「远程桌面连接失败」', async () => {
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), { target: { value: 'alice' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    await act(async () => {
      ;(clientMock.onerror as (s: unknown) => void)(undefined)
    })
    expect(screen.getByText('远程桌面连接失败')).toBeInTheDocument()
    expect(msgMessageError).toHaveBeenCalledWith('远程桌面连接失败')
  })

  it('票据拒绝非 Error：兜底文案「连接失败」', async () => {
    createRemoteTicket.mockRejectedValue('plain-string-reason')
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), { target: { value: 'alice' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    expect(await screen.findByText('连接失败')).toBeInTheDocument()
    expect(msgMessageError).toHaveBeenCalledWith('连接失败')
  })

  it('https 页面隧道走 wss', async () => {
    vi.stubGlobal('location', { protocol: 'https:' })
    try {
      render(<GuacamoleModal {...props} />)
      fireEvent.change(screen.getByPlaceholderText('administrator'), { target: { value: 'alice' } })
      fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
      await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
      expect(created.some((c) => c.url?.startsWith('wss://'))).toBe(true)
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('静音按钮：suspend/resume 切换（AudioContext 单例全局静音）', async () => {
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())

    // RemoteToolbar mute button (extraActions)
    fireEvent.click(screen.getByRole('button', { name: /静\s*音/ }))
    await waitFor(() => expect(acMock.suspend).toHaveBeenCalled())

    fireEvent.click(screen.getByRole('button', { name: /取消静音/ }))
    await waitFor(() => expect(acMock.resume).toHaveBeenCalled())
  })

  it('连接超时：清理并回凭据表单且提示', async () => {
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    expect(timeoutCtl.onTimeout).not.toBeNull()

    await act(async () => {
      timeoutCtl.onTimeout!()
    })
    expect(clientMock.disconnect).toHaveBeenCalled()
    expect(msgMessageError).toHaveBeenCalledWith('连接超时，请检查网络或重试')
    expect(screen.getByText('用户名')).toBeInTheDocument()
  })

  it('onclipboard：text/plain 聚合写剪贴板，非文本忽略', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    const onclipboard = clientMock.onclipboard as (s: unknown[], m: string) => void

    onclipboard([{}], 'image/png')
    expect(readers.length).toBe(0)

    onclipboard([{}], 'text/plain')
    expect(readers.length).toBe(1)
    readers[0].ondata!('hel')
    readers[0].ondata!('lo')
    readers[0].onend!()
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('hello'))
  })

  it('Mouse/Keyboard 事件转发 sendMouseState/sendKeyEvent', async () => {
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())

    expect(mice.length).toBe(1)
    const mouse = mice[0] as { onmousedown?: (s: unknown) => void }
    mouse.onmousedown!({ x: 1, y: 2 })
    expect(clientMock.sendMouseState).toHaveBeenCalledWith({ x: 1, y: 2 })

    expect(keyboards.length).toBe(1)
    const kb = keyboards[0] as { onkeydown?: (k: number) => void; onkeyup?: (k: number) => void }
    kb.onkeydown!(65)
    expect(clientMock.sendKeyEvent).toHaveBeenCalledWith(1, 65)
    kb.onkeyup!(65)
    expect(clientMock.sendKeyEvent).toHaveBeenCalledWith(0, 65)
  })

  it('断开清理：display 容器注入的元素被移除', async () => {
    const displayEl = document.createElement('canvas')
    clientMock.getDisplay.mockReturnValue({ getElement: () => displayEl })
    // resolve manually: release the ticket only after the desktop branch (displayRef mounted) has committed,
    // otherwise the microtask runs before the React commit and appendChild is silently skipped
    let resolveTicket!: (v: { ticket: string }) => void
    createRemoteTicket.mockImplementation(
      () => new Promise((r) => { resolveTicket = r }),
    )
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    expect(await screen.findByText(/正在连接到 10\.0\.0\.9:3389/)).toBeInTheDocument()
    resolveTicket({ ticket: 'tk-1' })
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    expect(displayEl.parentNode).not.toBeNull()

    const btns = document.querySelectorAll('button')
    fireEvent.click(btns[btns.length - 1])
    await waitFor(() => expect(clientMock.disconnect).toHaveBeenCalled())
    expect(displayEl.parentNode).toBeNull()
  })

  it('全屏切换两分支；全屏态断开退出全屏', async () => {
    const requestFullscreen = vi.fn()
    const exitFullscreen = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(document, 'exitFullscreen', { value: exitFullscreen, configurable: true })
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())

    const container = document.querySelector('.ant-modal-body > div') as HTMLElement
    Object.defineProperty(container, 'requestFullscreen', { value: requestFullscreen, configurable: true })

    // enter fullscreen branch
    fireEvent.click(document.querySelector('.ant-modal button .anticon-fullscreen')!.closest('button')!)
    expect(requestFullscreen).toHaveBeenCalled()

    // exit fullscreen branch
    await act(async () => {
      Object.defineProperty(document, 'fullscreenElement', { value: document.body, configurable: true })
      document.dispatchEvent(new Event('fullscreenchange'))
    })
    fireEvent.click(
      document.querySelector('.ant-modal button .anticon-fullscreen-exit')!.closest('button')!,
    )
    await waitFor(() => expect(exitFullscreen).toHaveBeenCalled())

    // re-enter fullscreen then click disconnect: handleDisconnect's isFullscreen branch
    await act(async () => {
      Object.defineProperty(document, 'fullscreenElement', { value: document.body, configurable: true })
      document.dispatchEvent(new Event('fullscreenchange'))
    })
    const btns = document.querySelectorAll('button')
    fireEvent.click(btns[btns.length - 1])
    await waitFor(() => expect(exitFullscreen).toHaveBeenCalledTimes(2))
    expect(screen.getByText('用户名')).toBeInTheDocument()
    Object.defineProperty(document, 'fullscreenElement', { value: null, configurable: true })
    document.dispatchEvent(new Event('fullscreenchange'))
  })

  it('AudioContext 不可用（jsdom/旧浏览器）静音不炸', async () => {
    const Guacamole = (await import('guacamole-common-js')).default
    const orig = Guacamole.AudioContextFactory
    ;(Guacamole as unknown as { AudioContextFactory: unknown }).AudioContextFactory = {
      getAudioContext: () => null,
    }
    try {
      render(<GuacamoleModal {...props} />)
      fireEvent.change(screen.getByPlaceholderText('administrator'), {
        target: { value: 'alice' },
      })
      fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
      await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
      fireEvent.click(screen.getByRole('button', { name: /静\s*音/ }))
      // asserting no throw is enough (silently returns when there is no ctx)
    } finally {
      ;(Guacamole as unknown as { AudioContextFactory: unknown }).AudioContextFactory = orig
    }
  })

  // ---- SSH terminal-only channel: size sync (size -> guacd converted to cols/rows) + reverse clipboard ----

  it('SSH 尺寸同步：容器 resize 去抖后发 sendSize（末次尺寸），未布局的 0 尺寸跳过', async () => {
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())

    // jsdom has no layout, clientWidth/Height are 0 -> the catch-up send right after connect is skipped
    expect(clientMock.sendSize).not.toHaveBeenCalled()

    // two consecutive resizes: debounced into one, only the last is sent (vim/top rely on it to update cols/rows)
    expect(triggerResize(800, 600)).toBe(1)
    triggerResize(1440.4, 900.6)
    await waitFor(() => expect(clientMock.sendSize).toHaveBeenCalledTimes(1))
    expect(clientMock.sendSize).toHaveBeenCalledWith(1440, 901)
  })

  it('SSH 尺寸同步：RDP 不挂 ResizeObserver（分辨率仍由工具栏下拉驱动）', async () => {
    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    expect(resizeObserverCount()).toBe(0)
    expect(triggerResize(1440, 900)).toBe(0)
    expect(clientMock.sendSize).not.toHaveBeenCalled()
  })

  it('SSH 剪贴板反向：document 级 paste 推 text/plain 流到远端（空/无数据/输入框目标不发）', async () => {
    const canvas = document.createElement('canvas')
    clientMock.getDisplay.mockReturnValue({ getElement: () => canvas })
    // release the ticket manually: resolve only after the desktop branch (display container mounted) has committed,
    // otherwise appendChild is silently skipped and the display container is not found (see the "disconnect cleanup" case comment)
    let resolveTicket!: (v: { ticket: string }) => void
    createRemoteTicket.mockImplementation(
      () => new Promise((r) => { resolveTicket = r }),
    )
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    expect(await screen.findByText(/正在连接到 10\.0\.0\.9:22/)).toBeInTheDocument()
    resolveTicket({ ticket: 'tk-1' })
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())

    // in a real browser paste lands on the focused element (focus sits on body/Modal container while connected)
    // and bubbles up to document -- the listener is at document level, so dispatch along the same real path here
    document.dispatchEvent(pasteEvent(undefined))
    document.dispatchEvent(pasteEvent({ getData: () => '' }))
    expect(clientMock.createClipboardStream).not.toHaveBeenCalled()

    document.dispatchEvent(pasteEvent({ getData: () => 'ls -al\n' }))
    expect(clientMock.createClipboardStream).toHaveBeenCalledWith('text/plain')
    expect(writers.length).toBe(1)
    expect(writers[0].sendText).toHaveBeenCalledWith('ls -al\n')
    // close the stream the official way (missing it leaves the remote stream open)
    expect(writers[0].sendEnd).toHaveBeenCalledTimes(1)

    // target is an input box (defensive branch): no hijack, no new stream
    const input = document.createElement('input')
    document.body.appendChild(input)
    input.dispatchEvent(pasteEvent({ getData: () => 'should-not-send' }))
    expect(clientMock.createClipboardStream).toHaveBeenCalledTimes(1)
    input.remove()
  })

  it('SSH 工具栏「粘贴到远程」：读浏览器剪贴板推远端；读失败兜底提示', async () => {
    const readText = vi.fn().mockResolvedValue('pasted-from-browser')
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      value: { readText, writeText },
      configurable: true,
    })
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())

    fireEvent.click(screen.getByRole('button', { name: '粘贴到远程' }))
    await waitFor(() => expect(writers.length).toBe(1))
    expect(writers[0].sendText).toHaveBeenCalledWith('pasted-from-browser')

    // empty clipboard: no stream opened, nothing written to the remote
    readText.mockResolvedValue('')
    fireEvent.click(screen.getByRole('button', { name: '粘贴到远程' }))
    await waitFor(() => expect(readText).toHaveBeenCalledTimes(2))
    expect(writers.length).toBe(1)

    // Clipboard API rejects (unauthorized/non-secure context) -> hint to paste with Ctrl+V inside the terminal
    readText.mockRejectedValue(new Error('denied'))
    fireEvent.click(screen.getByRole('button', { name: '粘贴到远程' }))
    await waitFor(() =>
      expect(msgMessageWarning).toHaveBeenCalledWith('读取浏览器剪贴板失败，可在终端内按 Ctrl+V 粘贴'),
    )
  })

  it('SSH 隐藏分辨率下拉/尺寸文本（尺寸跟窗口走）；RDP 保留桌面形态', async () => {
    const { unmount } = render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    expect(screen.queryByText('分辨率')).toBeNull()
    expect(screen.queryByText('1280x800')).toBeNull()
    // effect cleanup on unmount: timer never attached (no resize) -> the clearTimeout branch is not taken,
    // and the ResizeObserver has been disconnected
    unmount()
    expect(resizeObserverDisconnected()).toBe(true)

    render(<GuacamoleModal {...props} />)
    fireEvent.change(screen.getByPlaceholderText('administrator'), {
      target: { value: 'alice' },
    })
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    expect(screen.getByText('分辨率')).toBeInTheDocument()
    // desktop protocols do not wire the reverse clipboard (keeps the existing forward-only behavior)
    expect(screen.queryByRole('button', { name: '粘贴到远程' })).toBeNull()
  })

  // ==== credential vault ====

  const savedCred = {
    id: 'c1', agentId: 'ag1', host: '10.0.0.9', port: 22, protocol: 'ssh' as const,
    username: 'cui', hasPassword: true, hasPrivateKey: false, updatedAt: '',
  }

  it('保险箱有已存凭据：默认一键连接态（不出手输表单），点连接走 use_saved 零凭据', async () => {
    vaultMocks.listVaultCredentials.mockResolvedValueOnce([savedCred])
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    const btn = await screen.findByRole('button', { name: /使用已保存凭据连接（cui）/ })
    // the saved state does not render the manual-entry form
    expect(screen.queryByPlaceholderText('root')).toBeNull()
    fireEvent.click(btn)
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    // zero credentials + useSaved: the server injects from the vault
    expect(createRemoteTicket).toHaveBeenCalledWith(
      expect.objectContaining({
        agentId: 'ag1', host: '10.0.0.9', port: 22, protocol: 'ssh',
        username: undefined, password: undefined, privateKey: undefined, useSaved: true,
      }),
    )
  })

  it('已存凭据态可切「使用新凭据」回到手输表单', async () => {
    vaultMocks.listVaultCredentials.mockResolvedValueOnce([savedCred])
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    await screen.findByRole('button', { name: /使用已保存凭据连接/ })
    fireEvent.click(screen.getByRole('button', { name: '使用新凭据' }))
    expect(screen.getByPlaceholderText('root')).toBeInTheDocument()
  })

  it('无已存凭据：手输表单照常 + 保存勾选项', () => {
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    expect(screen.getByPlaceholderText('root')).toBeInTheDocument()
    expect(screen.getByText(/保存凭据到服务器/)).toBeInTheDocument()
  })

  it('勾选保存提交：先过二次验证再保存并连接（已有 vault token 时直连）', async () => {
    vaultMocks.hasVaultToken.mockReturnValueOnce(true)
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByPlaceholderText('(可选) 口令认证'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByText(/保存凭据到服务器/))
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    expect(vaultMocks.saveVaultCredential).toHaveBeenCalledWith(
      expect.objectContaining({ agentId: 'ag1', host: '10.0.0.9', port: 22, username: 'ops', password: 'pw' }),
    )
  })

  it('勾选保存但未过二次验证：先弹验证框，不取票据', async () => {
    vaultMocks.hasVaultToken.mockReturnValueOnce(false)
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByPlaceholderText('(可选) 口令认证'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByText(/保存凭据到服务器/))
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    expect(await screen.findByText('验证以保存凭据')).toBeInTheDocument()
    expect(createRemoteTicket).not.toHaveBeenCalled()
  })

  it('二次验证通过后续做保存并连接；回查逐段不匹配后命中切换已存态', async () => {
    vaultMocks.hasVaultToken.mockReturnValue(false)
    // mount probe has no hit -> manual-entry form; of the post-save lookups, the first 4 entries each trip one
    // && mismatch edge of find (agent/host/port/protocol), the last entry matches all (hit branch)
    vaultMocks.listVaultCredentials
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce([
        { ...savedCred, agentId: 'other' },
        { ...savedCred, host: '1.1.1.1' },
        { ...savedCred, port: 2222 },
        { ...savedCred, protocol: 'rdp' as const },
        savedCred,
      ])
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByPlaceholderText('(可选) 口令认证'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByText(/保存凭据到服务器/))
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    expect(await screen.findByText('验证以保存凭据')).toBeInTheDocument()
    expect(vaultMocks.saveVaultCredential).not.toHaveBeenCalled()
    // submit the second verification -> handleVaultVerified continues the staged save-connect
    fireEvent.change(screen.getByPlaceholderText('登录密码'), { target: { value: 'admin-pw' } })
    fireEvent.click(screen.getByRole('button', { name: /验\s*证/ }))
    await waitFor(() =>
      expect(vaultMocks.verifyVault).toHaveBeenCalledWith({ password: 'admin-pw', totpCode: undefined }),
    )
    await waitFor(() =>
      expect(vaultMocks.saveVaultCredential).toHaveBeenCalledWith(
        expect.objectContaining({ agentId: 'ag1', host: '10.0.0.9', port: 22, protocol: 'ssh', username: 'ops', password: 'pw' }),
      ),
    )
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
    expect(vaultMocks.listVaultCredentials).toHaveBeenCalledTimes(2)
  })

  it('保存到保险箱失败：仅警告不阻断连接', async () => {
    vaultMocks.hasVaultToken.mockReturnValue(true)
    vaultMocks.saveVaultCredential.mockRejectedValueOnce(new Error('vault down'))
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.change(screen.getByPlaceholderText('root'), { target: { value: 'ops' } })
    fireEvent.change(screen.getByPlaceholderText('(可选) 口令认证'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByText(/保存凭据到服务器/))
    fireEvent.click(screen.getByRole('button', { name: /连\s*接/ }))
    await waitFor(() =>
      expect(msgMessageWarning).toHaveBeenCalledWith('连接已发起，但凭据保存到保险箱失败'),
    )
    await waitFor(() => expect(clientMock.connect).toHaveBeenCalled())
  })

  it('删除已存凭据：先二次验证（可取消），通过后删除并回手输表单', async () => {
    vaultMocks.hasVaultToken.mockReturnValue(false)
    vaultMocks.listVaultCredentials.mockResolvedValueOnce([savedCred])
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.click(await screen.findByRole('button', { name: '删除已存' }))
    expect(await screen.findByText('验证以删除已存凭据')).toBeInTheDocument()
    // "cancel" inside the verify dialog (the saved-panel state has no manual-entry form, the cancel button is unique). antd Modal
    // leave animation does not advance in jsdom, so a disappearance assertion is unreachable -- use behavior assertions instead: cancel verifies nothing and deletes nothing
    fireEvent.click(screen.getByRole('button', { name: /取\s*消/ }))
    expect(vaultMocks.verifyVault).not.toHaveBeenCalled()
    expect(vaultMocks.deleteVaultCredential).not.toHaveBeenCalled()
    // delete again -> the verify dialog reopens -> submit passes -> doDeleteSaved succeeds
    fireEvent.click(screen.getByRole('button', { name: '删除已存' }))
    await screen.findByText('验证以删除已存凭据')
    fireEvent.change(screen.getByPlaceholderText('登录密码'), { target: { value: 'admin-pw' } })
    fireEvent.click(screen.getByRole('button', { name: /验\s*证/ }))
    await waitFor(() => expect(vaultMocks.deleteVaultCredential).toHaveBeenCalledWith('c1'))
    // delete succeeds -> the saved panel switches back to the manual-entry form
    await waitFor(() => expect(screen.getByPlaceholderText('root')).toBeInTheDocument())
    expect(screen.queryByRole('button', { name: '删除已存' })).not.toBeInTheDocument()
  })

  it('已有 vault token：删除直连不弹验证；删除失败仅提示且面板保留', async () => {
    vaultMocks.hasVaultToken.mockReturnValue(true)
    vaultMocks.listVaultCredentials.mockResolvedValueOnce([savedCred])
    vaultMocks.deleteVaultCredential.mockRejectedValueOnce(new Error('down'))
    render(<GuacamoleModal {...props} protocol="ssh" port={22} />)
    fireEvent.click(await screen.findByRole('button', { name: '删除已存' }))
    await waitFor(() => expect(vaultMocks.deleteVaultCredential).toHaveBeenCalledWith('c1'))
    expect(screen.queryByText('验证以删除已存凭据')).not.toBeInTheDocument()
    await waitFor(() => expect(msgMessageError).toHaveBeenCalledWith('删除失败，请重试'))
    expect(await screen.findByRole('button', { name: '删除已存' })).toBeInTheDocument()
  })
})

// fire the stub callbacks of every ResizeObserver still mounted in the window (jsdom has no ResizeObserver,
// see src/test/setup.ts for the stub and trigger)
function triggerResize(width: number, height: number): number {
  return (window as unknown as { __triggerResize: (w: number, h: number) => number }).__triggerResize(
    width,
    height,
  )
}

function resizeObservers(): Array<{ disconnected: boolean; targets: Set<Element> }> {
  return (window as unknown as { __resizeObservers: Array<{ disconnected: boolean; targets: Set<Element> }> })
    .__resizeObservers
}

function resizeObserverCount(): number {
  return resizeObservers().filter((ro) => ro.targets.size > 0).length
}

function resizeObserverDisconnected(): boolean {
  const all = resizeObservers()
  return all.length > 0 && all.every((ro) => ro.disconnected)
}

// build a paste event with (or deliberately without) clipboardData. Must bubble -- the listener is
// at document level, so dispatching on input only arrives via bubbling (real browser paste always bubbles)
function pasteEvent(data?: { getData: (t: string) => string }): ClipboardEvent {
  const ev = new Event('paste', { bubbles: true }) as ClipboardEvent
  if (data) {
    Object.defineProperty(ev, 'clipboardData', { value: data })
  }
  return ev
}

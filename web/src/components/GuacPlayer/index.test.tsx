import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import GuacPlayer from './index'

// GuacPlayer: .guac playback -- Guacamole.SessionRecording handles parsing and playback,
// this component only mounts Display + playback controls + lifecycle (todo.md M3 D5)

const recMock = vi.hoisted(() => ({
  play: vi.fn(),
  pause: vi.fn(),
  seek: vi.fn(),
  connect: vi.fn(),
  disconnect: vi.fn(),
  getDisplay: vi.fn(),
  getDuration: vi.fn(() => 5000),
  getPosition: vi.fn(() => 0),
  isPlaying: vi.fn(() => false),
  onplay: undefined as unknown,
  onpause: undefined as unknown,
  onseek: undefined as unknown,
  onerror: undefined as unknown,
}))

// Tunnel base class mock: makeBlobTunnel overrides connect/disconnect (injects instruction stream),
// receiveInstruction/setState keep the mock for assertions
const tunnelMock = vi.hoisted(() => ({
  connect: vi.fn(),
  disconnect: vi.fn(),
  receiveInstruction: vi.fn(),
  setState: vi.fn(),
}))

vi.mock('guacamole-common-js', () => ({
  default: {
    SessionRecording: vi.fn(function () {
      return recMock
    }),
    // State.CLOSED constant is read by the duck tunnel's finalize/error paths, so it must hang off the constructor
    Tunnel: Object.assign(
      vi.fn(function () {
        return tunnelMock
      }),
      { State: { CLOSED: 4 } },
    ),
  },
}))

const blob = new Blob(['fake-guac'], { type: 'application/octet-stream' })

describe('GuacPlayer', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    recMock.getDisplay.mockReturnValue({
      getElement: () => {
        const el = document.createElement('div')
        el.setAttribute('data-testid', 'guac-display')
        return el
      },
    })
    recMock.getDuration.mockReturnValue(5000)
    recMock.isPlaying.mockReturnValue(false)
  })

  it('挂载 Display 并出播放控制；经 duck tunnel 构造并立即 connect 注入指令流', async () => {
    render(<GuacPlayer blob={blob} />)
    await waitFor(() => expect(recMock.getDisplay).toHaveBeenCalled())
    expect(screen.getByTestId('guac-display')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /播\s*放/ })).toBeInTheDocument()
    // The 1.5.0 SessionRecording(Blob) branch is broken upstream (always 0 frames): the component must take
    // the tunnel branch (constructor arg is a Tunnel instance) and call connect right after construction to trigger injection
    const Guacamole = (await import('guacamole-common-js')).default
    const ctor = Guacamole.SessionRecording as unknown as ReturnType<typeof vi.fn>
    expect(ctor).toHaveBeenCalledWith(expect.objectContaining({ receiveInstruction: expect.any(Function) }))
    expect(recMock.connect).toHaveBeenCalled()
  })

  it('播放时读 duration；isPlaying 切换到暂停态', async () => {
    render(<GuacPlayer blob={blob} />)
    await waitFor(() => expect(recMock.getDisplay).toHaveBeenCalled())

    fireEvent.click(screen.getByRole('button', { name: /播\s*放/ }))
    expect(recMock.play).toHaveBeenCalled()
    expect(recMock.getDuration).toHaveBeenCalled()

    recMock.isPlaying.mockReturnValue(true)
    await act(async () => {
      ;(recMock.onplay as () => void)?.()
    })
    expect(screen.getByRole('button', { name: /暂\s*停/ })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /暂\s*停/ }))
    expect(recMock.pause).toHaveBeenCalled()
  })

  it('effect 重跑时移除旧 Display，避免 canvas 残留', async () => {
    const { rerender } = render(<GuacPlayer blob={blob} />)
    const firstDisplay = await screen.findByTestId('guac-display')

    rerender(<GuacPlayer blob={new Blob(['next-guac'])} />)

    await screen.findByTestId('guac-display')
    expect(firstDisplay).not.toBeInTheDocument()
    expect(screen.getAllByTestId('guac-display')).toHaveLength(1)
  })

  it('onseek 更新位置显示（先播放让 duration 就绪）', async () => {
    render(<GuacPlayer blob={blob} />)
    await waitFor(() => expect(recMock.getDisplay).toHaveBeenCalled())
    // duration is read in the play event handler (to avoid set-state-in-effect)
    fireEvent.click(screen.getByRole('button', { name: /播\s*放/ }))

    await act(async () => {
      ;(recMock.onseek as (p: number) => void)?.(1234)
    })
    expect(screen.getByText(/1s \/ 5s/)).toBeInTheDocument()
  })

  it('onerror 抛错走 onError；卸载时 pause 并清理', async () => {
    const onError = vi.fn()
    const { unmount } = render(<GuacPlayer blob={blob} onError={onError} />)
    await waitFor(() => expect(recMock.getDisplay).toHaveBeenCalled())

    await act(async () => {
      ;(recMock.onerror as (s: { message: string }) => void)?.({ message: 'boom' })
    })
    expect(onError).toHaveBeenCalledWith('boom')

    recMock.pause.mockClear()
    unmount()
    expect(recMock.pause).toHaveBeenCalled()
  })

  it('SessionRecording 构造抛错走 onError（解析失败不炸界面）', async () => {
    const Guacamole = (await import('guacamole-common-js')).default
    ;(Guacamole.SessionRecording as unknown as ReturnType<typeof vi.fn>).mockImplementationOnce(
      // a new call needs function form (arrow functions are not constructors)
      function () {
        throw new Error('parse fail')
      },
    )
    const onError = vi.fn()
    render(<GuacPlayer blob={blob} onError={onError} />)
    await waitFor(() => expect(onError).toHaveBeenCalledWith('parse fail'))
  })

  it('构造抛非 Error：兜底「录制解析失败」；rec 未建时播放按钮早退', async () => {
    const Guacamole = (await import('guacamole-common-js')).default
    ;(Guacamole.SessionRecording as unknown as ReturnType<typeof vi.fn>).mockImplementationOnce(
      function () {
        throw 'plain-string'
      },
    )
    const onError = vi.fn()
    render(<GuacPlayer blob={blob} onError={onError} />)
    await waitFor(() => expect(onError).toHaveBeenCalledWith('录制解析失败'))
    // recRef not created: toggle's !rec guard returns early
    fireEvent.click(screen.getByRole('button', { name: /播\s*放/ }))
    expect(recMock.play).not.toHaveBeenCalled()
  })

  it('onerror 无 message 字段：兜底「录制回放失败」', async () => {
    const onError = vi.fn()
    render(<GuacPlayer blob={blob} onError={onError} />)
    await waitFor(() => expect(recMock.getDisplay).toHaveBeenCalled())
    await act(async () => {
      ;(recMock.onerror as (s: unknown) => void)?.(undefined)
    })
    expect(onError).toHaveBeenCalledWith('录制回放失败')
  })

  it('Slider 拖动触发 rec.seek 并以回调更新位置', async () => {
    const { container } = render(<GuacPlayer blob={blob} />)
    await screen.findByTestId('guac-display')
    // play first so duration is ready (5s), then push position to 1s via onseek
    fireEvent.click(screen.getByRole('button', { name: /播放/ }))
    ;(recMock.onseek as (p: number) => void)?.(1234)
    await screen.findByText((_, el) => el?.tagName === 'SPAN' && el.textContent === '1s / 5s')
    // mousedown on track -> onChange(v) -> seek(v, cb) -> cb writes back position (jsdom computed value is 0)
    recMock.seek.mockImplementation((_v: number, cb: () => void) => cb())
    fireEvent.mouseDown(container.querySelector('.ant-slider-rail') as HTMLElement, { clientX: 60, clientY: 10 })
    await screen.findByText((_, el) => el?.tagName === 'SPAN' && el.textContent === '5s / 5s')
    expect(recMock.seek).toHaveBeenCalled()
  })

  // ==== duck tunnel instruction injection (makeBlobTunnel's connect body) ====
  // recMock.connect is an empty stub and never falls back to tunnel.connect, so the blob instruction stream parser
  // (parseGuacInstructions) and the CLOSED finalize never run -- after render, drive
  // tunnel.connect manually (already overridden by makeBlobTunnel with the real implementation) to cover all parser branches
  const driveTunnel = async (text: string) => {
    const { unmount } = render(<GuacPlayer blob={new Blob([text])} />)
    await waitFor(() => expect(recMock.getDisplay).toHaveBeenCalled())
    tunnelMock.receiveInstruction.mockClear()
    tunnelMock.setState.mockClear()
    await act(async () => {
      ;(tunnelMock.connect as () => void)()
      await new Promise((r) => setTimeout(r, 0))
    })
    unmount()
  }

  it('duck tunnel：有效指令流全解析（前导分号跳过/指令收集/EOF 与分号双收口）', async () => {
    // ';4.size;;1.x': leading ';' skipped; double semicolon between two instructions takes the inner ';' exit side
    await driveTunnel(';4.size;;1.x')
    expect(tunnelMock.receiveInstruction).toHaveBeenNthCalledWith(1, 'size', [])
    expect(tunnelMock.receiveInstruction).toHaveBeenNthCalledWith(2, 'x', [])
    expect(tunnelMock.setState).toHaveBeenCalledWith(4)

    // '4.size': no trailing semicolon, inner while exits via i >= len (complements the ';' exit)
    await driveTunnel('4.size')
    expect(tunnelMock.receiveInstruction).toHaveBeenCalledWith('size', [])
    expect(tunnelMock.setState).toHaveBeenCalledWith(4)
  })

  it('duck tunnel：畸形流三形态（缺分隔点/长度非数字/长度越界）抛错后均收口 CLOSED', async () => {
    for (const bad of ['abc;', 'abc.size;', '99.size;']) {
      await driveTunnel(bad)
      expect(tunnelMock.receiveInstruction).not.toHaveBeenCalled()
      expect(tunnelMock.setState).toHaveBeenCalledWith(4)
    }
  })
})

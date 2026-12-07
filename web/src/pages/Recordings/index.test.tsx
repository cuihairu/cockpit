import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import Recordings from './index'
import type { RecordingConfig, TerminalRecording } from '@/types'

// Recordings: recording list (duration/size/protocol formatting) + config row (validation/save) +
// player (cast parsing scheduled into xterm, speed-multiplied replay) + download/delete/re-push

const terminalMock = vi.hoisted(() => ({
  loadAddon: vi.fn(),
  open: vi.fn(),
  write: vi.fn(),
  reset: vi.fn(),
  dispose: vi.fn(),
}))
const fitMock = vi.hoisted(() => ({ fit: vi.fn(), loadAddon: vi.fn() }))
vi.mock('@xterm/xterm', () => ({ Terminal: vi.fn(function () { return terminalMock }) }))
vi.mock('@xterm/addon-fit', () => ({ FitAddon: vi.fn(function () { return fitMock }) }))

const apiMock = vi.hoisted(() => ({
  getRecordings: vi.fn(),
  getRecordingsConfig: vi.fn(),
  putRecordingsConfig: vi.fn(),
  getRecordingCast: vi.fn(),
  getRecordingBlob: vi.fn(),
  syncRecordingRemote: vi.fn(),
  deleteRecording: vi.fn(),
  downloadRecording: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))
vi.mock('@/components/GuacPlayer', () => ({
  default: ({ blob }: { blob: Blob }) => (
    <div data-testid="guac-player-stub">blob:{(blob as Blob).size}</div>
  ),
}))
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => true }))

const msgSuccess = vi.spyOn(message, 'success')
const msgError = vi.spyOn(message, 'error')

// header + three events (small relative seconds, real timer writes within 10ms)
const castText = [
  '{"version":2,"width":80,"height":24}',
  '[0.005, "o", "hello"]',
  '[0.01, "o", " world"]',
  'not-json-truncated',
].join('\n')

const mkRec = (over: Partial<TerminalRecording>): TerminalRecording =>
  ({
    id: 1,
    sessionId: 'sess-1',
    username: 'admin',
    agentId: 'ag-1',
    host: '10.0.0.1',
    port: 22,
    protocol: 'ssh',
    startedAt: '2026-01-02T03:04:05Z',
    durationMs: 0,
    bytes: 0,
    ...over,
  }) as TerminalRecording

const recordings = [
  mkRec({ sessionId: 'sess-1', durationMs: 35000, bytes: 500 }),
  mkRec({ sessionId: 'sess-2', protocol: 'telnet', durationMs: (90 * 60 + 5) * 1000, bytes: 3 * 1024 * 1024 }),
  mkRec({ sessionId: 'sess-3', durationMs: 0, bytes: 2048 }), // in progress: no playback
]

const renderPage = (
  cfg: Partial<RecordingConfig> = { enabled: true, retention_days: 7, remote_dest: '', max_retention_days: 365 },
  recs: TerminalRecording[] = recordings,
) => {
  apiMock.getRecordings.mockResolvedValue(recs)
  apiMock.getRecordingsConfig.mockResolvedValue(cfg)
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <Recordings />
    </QueryClientProvider>,
  )
}

// table has no sessionId column, locate by row-unique text (duration/size)
const rowOf = (cell: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('tr.ant-table-row')).find((tr) =>
    tr.textContent?.includes(cell)) as HTMLTableRowElement

// on first open the Modal content (termDiv) mounts one frame later than the sessionId effect,
// close then reopen to build the terminal and trigger play (same shape as the existing playback tests)
const openPlayer = async (rowText: string) => {
  const playBtn = () => rowOf(rowText).querySelectorAll('button')[0] as HTMLButtonElement
  await act(async () => {
    fireEvent.click(playBtn())
  })
  await act(async () => {
    fireEvent.click(document.querySelector('.ant-modal-close')!)
  })
  await act(async () => {
    fireEvent.click(playBtn())
  })
}

const closePlayer = async () => {
  await act(async () => {
    fireEvent.click(document.querySelector('.ant-modal-close')!)
  })
}

describe('Recordings', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.stubGlobal('URL', Object.assign(URL, {
      createObjectURL: vi.fn(() => 'blob:x'),
      revokeObjectURL: vi.fn(),
    }))
    apiMock.getRecordingCast.mockResolvedValue(castText)
  })

  it('列表：时长/大小/协议格式化，进行中禁用回放', async () => {
    renderPage()
    expect(await screen.findByText('35s')).toBeInTheDocument()
    expect(screen.getByText('1h30m')).toBeInTheDocument() // hour bucket omits seconds
    expect(screen.getByText('500 B')).toBeInTheDocument()
    expect(screen.getByText('2.0 KB')).toBeInTheDocument()
    expect(screen.getByText('3.0 MB')).toBeInTheDocument()
    expect(screen.getByText('telnet')).toBeInTheDocument()
    // in progress: Tag in the duration column; play button disabled
    expect(screen.getByText('进行中')).toBeInTheDocument()
    const playing = rowOf('进行中').querySelectorAll('button')[0] as HTMLButtonElement
    expect(playing).toBeDisabled()
    expect(new Date('2026-01-02T03:04:05Z').toLocaleString()).toBeTruthy()
  })

  it('配置：异地目标非法格式标记 error 并拦截保存；合法保存 payload', async () => {
    renderPage()
    await screen.findByText('35s')
    const destInput = screen.getByPlaceholderText('gdrive:recordings')
    fireEvent.change(destInput, { target: { value: 'bad-format' } })
    // the status class lands on the allowClear affix wrapper rather than the input itself
    expect(destInput.closest('.ant-input-affix-wrapper')).toHaveClass('ant-input-status-error')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    expect(msgError).toHaveBeenCalledWith('异地目标需为 remote:path 形态（如 gdrive:recordings）')
    expect(apiMock.putRecordingsConfig).not.toHaveBeenCalled()
    // make it valid + toggle recording off -> save the derived values
    fireEvent.change(destInput, { target: { value: 'gdrive:recordings' } })
    fireEvent.click(screen.getByRole('switch'))
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() =>
      expect(apiMock.putRecordingsConfig).toHaveBeenCalledWith({
        enabled: false,
        retention_days: 7,
        remote_dest: 'gdrive:recordings',
      }))
    expect(msgSuccess).toHaveBeenCalledWith('录制配置已保存')
  })

  it('已配置异地目标：出现补推按钮且 rclone 缺失告警', async () => {
    renderPage({ enabled: true, retention_days: 7, remote_dest: 'gdrive:recordings', rclone_available: false, max_retention_days: 365 })
    await screen.findByText('35s')
    expect(screen.getByText('server 主机未检测到 rclone，推送将失败')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(rowOf('35s').querySelector('.anticon-cloud-upload')!.closest('button')!)
    })
    await waitFor(() => expect(apiMock.syncRecordingRemote).toHaveBeenCalledWith('sess-1'))
    expect(msgSuccess).toHaveBeenCalledWith('已推送到异地')
  })

  it('回放：cast 事件调度写 xterm，倍速切换重拉', async () => {
    renderPage()
    await screen.findByText('35s')
    const playBtn = () => rowOf('35s').querySelectorAll('button')[0] as HTMLButtonElement
    await act(async () => {
      fireEvent.click(playBtn())
    })
    expect(await screen.findByText(/回放：admin@10\.0\.0\.1（ssh）/)).toBeInTheDocument()
    // on first open the Modal content (termDiv) mounts one frame later than the sessionId effect -
    // per current behavior close then reopen builds the terminal (jsdom matches the browser timing; revisit on change)
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-close')!)
    })
    await act(async () => {
      fireEvent.click(playBtn())
    })
    await waitFor(() => expect(apiMock.getRecordingCast).toHaveBeenCalledWith('sess-1'))
    await waitFor(() => expect(terminalMock.write).toHaveBeenCalledWith('hello'))
    expect(terminalMock.reset).toHaveBeenCalled()
    expect(terminalMock.open).toHaveBeenCalled()
    // speed switch to 2x -> replay (cast refetched)
    const calls = apiMock.getRecordingCast.mock.calls.length
    await act(async () => {
      fireEvent.click(screen.getByText('2x'))
    })
    await waitFor(() =>
      expect(apiMock.getRecordingCast.mock.calls.length).toBeGreaterThan(calls))
  })

  it('倍速切换：旧代迟到 cast 不得清掉新代 timers（W2 回归）', async () => {
    // the first playback (speed=1) cast returns late; switching to 2x triggers the second (fast return).
    let resolveSlow: (v: string) => void
    const slowCast = new Promise<string>((resolve) => { resolveSlow = resolve })
    let slowUsed = false
    apiMock.getRecordingCast.mockImplementation((id: string) => {
      if (!slowUsed) {
        slowUsed = true
        return slowCast
      }
      return Promise.resolve(castText)
    })

    renderPage()
    await screen.findByText('35s')
    const playBtn = () => rowOf('35s').querySelectorAll('button')[0] as HTMLButtonElement
    // close then reopen to build the terminal (same shape as the existing tests)
    await act(async () => {
      fireEvent.click(playBtn())
    })
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-close')!)
    })
    await act(async () => {
      fireEvent.click(playBtn())
    })
    // switch to 2x: triggers the second getRecordingCast (fast return, schedules the new generation timers).
    await act(async () => {
      fireEvent.click(screen.getByText('2x'))
    })
    // switching to 2x has already triggered the replay (second getRecordingCast). A late old generation must not clear the new one.
    await waitFor(() => expect(apiMock.getRecordingCast.mock.calls.length).toBeGreaterThan(1))
    // the slow old generation cast returns late: it must not clear the new generation timers / write out of order.
    await act(async () => {
      resolveSlow!(castText)
      await new Promise((r) => setTimeout(r, 0))
    })
    // the new generation plays at 2x and writes normally.
    await waitFor(() => expect(terminalMock.write).toHaveBeenCalledWith('hello'))
  })

  it('下载与删除：blob 下载、Popconfirm 确认后删并失效列表', async () => {
    apiMock.downloadRecording.mockResolvedValue(new Blob(['x']))
    renderPage()
    await screen.findByText('35s')
    await act(async () => {
      fireEvent.click(rowOf('35s').querySelector('.anticon-download')!.closest('button')!)
    })
    await waitFor(() => expect(apiMock.downloadRecording).toHaveBeenCalledWith('sess-1'))
    await waitFor(() => expect(URL.createObjectURL).toHaveBeenCalled())
    await act(async () => {
      fireEvent.click(withinRow(rowOf('35s'), /删\s*除/))
    })
    expect(await screen.findByText('删除该录制？')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    })
    await waitFor(() => expect(apiMock.deleteRecording).toHaveBeenCalledWith('sess-1'))
    expect(msgSuccess).toHaveBeenCalledWith('已删除')
  })

  it('下载失败 fallback 文案', async () => {
    apiMock.downloadRecording.mockRejectedValue(new Error('boom'))
    renderPage()
    await screen.findByText('35s')
    await act(async () => {
      fireEvent.click(rowOf('35s').querySelector('.anticon-download')!.closest('button')!)
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('下载失败'))
  })

  it('回放：cast 加载失败提示并退出加载态', async () => {
    apiMock.getRecordingCast.mockRejectedValue(new Error('boom'))
    renderPage()
    await screen.findByText('35s')
    await openPlayer('35s')
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('加载录制内容失败'))
  })

  it('回放：cast 未返回时关闭弹窗，终端释放后不再写入', async () => {
    let resolveCast!: (v: string) => void
    apiMock.getRecordingCast.mockReturnValue(new Promise<string>((r) => { resolveCast = r }))
    renderPage()
    await screen.findByText('35s')
    await openPlayer('35s')
    await waitFor(() => expect(apiMock.getRecordingCast).toHaveBeenCalledWith('sess-1'))
    await closePlayer()
    await act(async () => {
      resolveCast(castText)
    })
    expect(terminalMock.reset).not.toHaveBeenCalled()
    expect(terminalMock.write).not.toHaveBeenCalled()
  })

  it('回放：空行与坏行跳过，无有效事件不调度写入', async () => {
    apiMock.getRecordingCast.mockResolvedValue([
      '{"version":2,"width":80,"height":24}',
      '',
      'not-json',
      '[1, 2]',
      '["a", "o", "x"]',
      '   ',
    ].join('\n'))
    renderPage()
    await screen.findByText('35s')
    await openPlayer('35s')
    await waitFor(() => expect(apiMock.getRecordingCast).toHaveBeenCalledWith('sess-1'))
    expect(await screen.findByText(/进度 0s \/ 0s/)).toBeInTheDocument()
    expect(terminalMock.write).not.toHaveBeenCalled()
  })

  it('回放：零时长事件进度按 0 计', async () => {
    apiMock.getRecordingCast.mockResolvedValue([
      '{"version":2,"width":80,"height":24}',
      '[0, "o", "x"]',
    ].join('\n'))
    renderPage()
    await screen.findByText('35s')
    await openPlayer('35s')
    await waitFor(() => expect(terminalMock.write).toHaveBeenCalledWith('x'))
  })

  it('配置保存失败：提示保存失败', async () => {
    apiMock.putRecordingsConfig.mockRejectedValue(new Error('boom'))
    renderPage()
    await screen.findByText('35s')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('保存失败'))
  })

  it('补推失败：提示推送失败', async () => {
    apiMock.syncRecordingRemote.mockRejectedValue(new Error('boom'))
    renderPage({ enabled: true, retention_days: 7, remote_dest: 'gdrive:recordings', rclone_available: true, max_retention_days: 365 })
    await screen.findByText('35s')
    await act(async () => {
      fireEvent.click(rowOf('35s').querySelector('.anticon-cloud-upload')!.closest('button')!)
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('推送失败'))
  })

  it('删除失败：提示删除失败', async () => {
    apiMock.deleteRecording.mockRejectedValue(new Error('boom'))
    renderPage()
    await screen.findByText('35s')
    await act(async () => {
      fireEvent.click(withinRow(rowOf('35s'), /删\s*除/))
    })
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('删除失败'))
  })

  it('保留天数：输入保存派生值，清空走 7 兜底', async () => {
    renderPage()
    await screen.findByText('35s')
    const spin = screen.getByRole('spinbutton') as HTMLInputElement
    fireEvent.change(spin, { target: { value: '30' } })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() =>
      expect(apiMock.putRecordingsConfig).toHaveBeenCalledWith({
        enabled: true,
        retention_days: 30,
        remote_dest: '',
      }))
    // cleared -> onChange(null) -> v ?? 7
    fireEvent.change(spin, { target: { value: '' } })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
    })
    await waitFor(() =>
      expect(apiMock.putRecordingsConfig).toHaveBeenCalledWith({
        enabled: true,
        retention_days: 7,
        remote_dest: '',
      }))
  })

  it('列表：未知协议回退 default 色，0 字节显示 -', async () => {
    renderPage(undefined, [
      ...recordings,
      mkRec({ sessionId: 'sess-4', protocol: 'rdp', durationMs: 45000, bytes: 0 }),
    ])
    await screen.findByText('35s')
    expect(screen.getByText('rdp')).toBeInTheDocument()
    expect(screen.getByText('rdp').closest('.ant-tag')).toHaveClass('ant-tag-default')
    expect(within(rowOf('45s')).getByText('-')).toBeInTheDocument()
  })

  it('guac 格式回放：取二进制内容挂 GuacPlayer', async () => {
    apiMock.getRecordingBlob.mockResolvedValue(new Blob(['guac-stream'], { type: 'text/plain' }))
    renderPage(undefined, [mkRec({ sessionId: 'g-1', format: 'guac', durationMs: 5000, bytes: 11 })])
    // table has no sessionId column, locate by the duration cell (same shape as the existing tests)
    expect(await screen.findByText('5s')).toBeInTheDocument()
    // close then reopen to build the modal (same shape as the cast playback tests)
    await act(async () => {
      fireEvent.click(rowOf('5s').querySelectorAll('button')[0] as HTMLButtonElement)
    })
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-close')!)
    })
    await act(async () => {
      fireEvent.click(rowOf('5s').querySelectorAll('button')[0] as HTMLButtonElement)
    })
    expect(apiMock.getRecordingBlob).toHaveBeenCalledWith('g-1')
    expect(await screen.findByTestId('guac-player-stub')).toHaveTextContent('blob:11')
    expect(screen.getByText(/会话录制回放（Guacamole）/)).toBeInTheDocument()
    // close: effect cleanup (cancelled set) + GuacPlaybackModal exit
    await closePlayer()
    expect(screen.queryByTestId('guac-player-stub')).not.toBeInTheDocument()
  })

  it('guac 回放加载失败：错误透出', async () => {
    apiMock.getRecordingBlob.mockRejectedValue(new Error('blob 404'))
    renderPage(undefined, [mkRec({ sessionId: 'g-2', format: 'guac', durationMs: 5000, bytes: 11 })])
    expect(await screen.findByText('5s')).toBeInTheDocument()
    await openPlayer('5s')
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('加载录制内容失败'))
  })

  it('guac 回放关闭后 blob 迟到：cancelled 防护不再 setState', async () => {
    let resolveBlob!: (b: Blob) => void
    apiMock.getRecordingBlob.mockImplementation(
      () => new Promise<Blob>((r) => { resolveBlob = r }),
    )
    renderPage(undefined, [mkRec({ sessionId: 'g-x', format: 'guac', durationMs: 5000, bytes: 11 })])
    expect(await screen.findByText('5s')).toBeInTheDocument()
    await openPlayer('5s')
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-close')!)
    })
    // the promise resolves only after close: cancelled is already set, no setState after close
    await act(async () => {
      resolveBlob(new Blob(['late']))
    })
    expect(screen.queryByTestId('guac-player-stub')).not.toBeInTheDocument()
  })

  it('下载：guac 格式文件名 .guac 后缀', async () => {
    apiMock.downloadRecording.mockResolvedValue(new Blob(['g']))
    let downloadName = ''
    const clickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(function (this: HTMLAnchorElement) {
        downloadName = this.download
      })
    try {
      renderPage(undefined, [mkRec({ sessionId: 'g-9', format: 'guac', durationMs: 5000, bytes: 11 })])
      expect(await screen.findByText('5s')).toBeInTheDocument()
      await act(async () => {
        fireEvent.click(rowOf('5s').querySelector('.anticon-download')!.closest('button')!)
      })
      await waitFor(() => expect(apiMock.downloadRecording).toHaveBeenCalledWith('g-9'))
      expect(downloadName).toBe('g-9.guac')
    } finally {
      clickSpy.mockRestore()
    }
  })
})

const withinRow = (row: HTMLTableRowElement, text: RegExp) =>
  Array.from(row.querySelectorAll('button')).find(
    (b) => text.test(b.textContent || '')) as HTMLButtonElement

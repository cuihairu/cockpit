import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { message } from 'antd'
import BackupCodesDisplay from './index'

// BackupCodesDisplay: recovery codes display -- default blur/show-hide toggle/per-code copy status/copy all

const writeText = vi.fn().mockResolvedValue(undefined)
Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })

describe('BackupCodesDisplay', () => {
  beforeEach(() => {
    writeText.mockClear()
    vi.useFakeTimers()
    // restore the global clipboard mock (in case a previous test replaced it, prevents cross-test pollution).
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('默认模糊，列表带 blurred 类；点「显示代码」解除', () => {
    const { container } = render(<BackupCodesDisplay codes={['a1', 'b2']} />)
    expect(container.querySelector('.backup-codes-list')?.className).toContain('blurred')
    fireEvent.click(screen.getByText('显示代码'))
    expect(container.querySelector('.backup-codes-list')?.className).not.toContain('blurred')
    fireEvent.click(screen.getByText('隐藏代码'))
    expect(container.querySelector('.backup-codes-list')?.className).toContain('blurred')
  })

  it('渲染序号与码值；自定义 title/warning', () => {
    render(<BackupCodesDisplay codes={['a1', 'b2']} title="T" warning="W" />)
    expect(screen.getByText('T')).toBeInTheDocument()
    expect(screen.getByText('W')).toBeInTheDocument()
    expect(screen.getByText('1.')).toBeInTheDocument()
    expect(screen.getByText('2.')).toBeInTheDocument()
    expect(screen.getByText('a1', { selector: 'code' })).toBeInTheDocument()
  })

  it('点单码图标复制对应码并标记 copied，2s 后重置', async () => {
    const { container } = render(<BackupCodesDisplay codes={['a1', 'b2']} />)
    const item = container.querySelectorAll('.backup-code-item')[0]
    const btn = item.querySelector('button')!
    await act(async () => {
      fireEvent.click(btn)
    })
    expect(writeText).toHaveBeenCalledWith('a1')
    expect(btn.className).toContain('copied')
    act(() => {
      vi.advanceTimersByTime(2100)
    })
    expect(btn.className).not.toContain('copied')
  })

  it('2 秒内复制两个码时两个高亮分别重置', async () => {
    const { container } = render(<BackupCodesDisplay codes={['a1', 'b2']} />)
    const first = container.querySelectorAll('.backup-code-item')[0].querySelector('button')!
    const second = container.querySelectorAll('.backup-code-item')[1].querySelector('button')!

    await act(async () => {
      fireEvent.click(first)
    })
    act(() => {
      vi.advanceTimersByTime(1900)
    })
    await act(async () => {
      fireEvent.click(second)
    })

    expect(first.className).toContain('copied')
    expect(second.className).toContain('copied')
    act(() => {
      vi.advanceTimersByTime(120)
    })
    expect(first.className).not.toContain('copied')
    expect(second.className).toContain('copied')
    act(() => {
      vi.advanceTimersByTime(2000)
    })
    expect(second.className).not.toContain('copied')
  })

  it('clipboard 不存在：不抛 TypeError、提示不支持（W4 回归）', () => {
    const orig = navigator.clipboard
    Object.defineProperty(navigator, 'clipboard', { value: undefined, configurable: true })
    try {
      const warnSpy = vi.spyOn(message, 'warning')
      render(<BackupCodesDisplay codes={['a1', 'b2']} />)
      fireEvent.click(screen.getByText('全部复制'))
      expect(warnSpy).toHaveBeenCalledWith('当前环境不支持剪贴板')
      expect(writeText).not.toHaveBeenCalled()
    } finally {
      Object.defineProperty(navigator, 'clipboard', { value: orig, configurable: true })
    }
  })

  it('writeText 拒绝：提示复制失败不报成功（W4 回归）', async () => {
    writeText.mockRejectedValueOnce(new Error('denied'))
    const warnSpy = vi.spyOn(message, 'warning')
    render(<BackupCodesDisplay codes={['a1', 'b2']} />)
    await act(async () => {
      fireEvent.click(screen.getByText('全部复制'))
    })
    expect(warnSpy).toHaveBeenCalledWith('复制失败，请手动复制')
    const successSpy = vi.spyOn(message, 'success')
    expect(successSpy).not.toHaveBeenCalledWith('所有备份码已复制到剪贴板')
  })

  it('全部复制以换行拼接', () => {
    render(<BackupCodesDisplay codes={['a1', 'b2', 'c3']} />)
    fireEvent.click(screen.getByText('全部复制'))
    expect(writeText).toHaveBeenCalledWith('a1\nb2\nc3')
  })
})

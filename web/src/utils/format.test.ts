import { describe, expect, it } from 'vitest'
import {
  formatBytes,
  formatDuration,
  formatOfflineDuration,
  formatOfflineThreshold,
  formatPercent,
  formatUptime,
  parseOfflineThreshold,
} from './format'

describe('format', () => {
  it('formatBytes 量级与小数位（B 整数、KB/MB 一位、GB/TB 两位）', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(500)).toBe('500 B')
    expect(formatBytes(1024)).toBe('1.0 KB')
    expect(formatBytes(1536)).toBe('1.5 KB')
    expect(formatBytes(3 * 1024 * 1024)).toBe('3.0 MB')
    expect(formatBytes(4 * 1024 ** 3)).toBe('4.00 GB')
    expect(formatBytes(1024 ** 4)).toBe('1.00 TB')
  })

  it('formatDuration 紧凑档位（秒/分秒/时分，小时档不带秒）', () => {
    expect(formatDuration(35000)).toBe('35s')
    expect(formatDuration((12 * 60 + 5) * 1000)).toBe('12m5s')
    expect(formatDuration((90 * 60) * 1000)).toBe('1h30m')
  })

  it('formatUptime 中文档位', () => {
    expect(formatUptime(5 * 60)).toBe('5分钟')
    expect(formatUptime(5 * 3600 + 12 * 60)).toBe('5小时 12分钟')
    expect(formatUptime(3 * 86400 + 4 * 3600)).toBe('3天 4小时')
  })

  it('formatPercent 保留一位小数', () => {
    expect(formatPercent(12.34)).toBe('12.3%')
    expect(formatPercent(0)).toBe('0.0%')
  })

  it('formatOfflineDuration 档位（分钟/小时/天）与空值短路', () => {
    const now = Date.now() / 1000
    expect(formatOfflineDuration(now)).toBe('1 分钟')
    expect(formatOfflineDuration(now - 30 * 60)).toBe('30 分钟')
    expect(formatOfflineDuration(now - 2 * 3600)).toBe('2 小时')
    expect(formatOfflineDuration(now - 25 * 3600)).toBe('1 天')
    expect(formatOfflineDuration(now - 3 * 86400)).toBe('3 天')
    // Future value (clock drift) and missing values
    expect(formatOfflineDuration(now + 60)).toBe('1 分钟')
    expect(formatOfflineDuration(undefined)).toBe('')
    expect(formatOfflineDuration(0)).toBe('')
  })

  it('parseOfflineThreshold 自由口径：留空全清、英文/中文单位换算分钟、裸数字无效', () => {
    // Empty / whitespace only = all offline
    expect(parseOfflineThreshold('')).toEqual({ kind: 'all' })
    expect(parseOfflineThreshold('   ')).toEqual({ kind: 'all' })
    // English units (case insensitive, spaces allowed)
    expect(parseOfflineThreshold('30m')).toEqual({ kind: 'minutes', minutes: 30 })
    expect(parseOfflineThreshold('2H')).toEqual({ kind: 'minutes', minutes: 120 })
    expect(parseOfflineThreshold('7d')).toEqual({ kind: 'minutes', minutes: 10080 })
    expect(parseOfflineThreshold('90 m')).toEqual({ kind: 'minutes', minutes: 90 })
    // Chinese units
    expect(parseOfflineThreshold('30分钟')).toEqual({ kind: 'minutes', minutes: 30 })
    expect(parseOfflineThreshold('2小时')).toEqual({ kind: 'minutes', minutes: 120 })
    expect(parseOfflineThreshold('7天')).toEqual({ kind: 'minutes', minutes: 10080 })
    // Bare number (ambiguous: minutes vs hours unclear), unknown unit, decimal/negative -> invalid
    expect(parseOfflineThreshold('2')).toEqual({ kind: 'invalid' })
    expect(parseOfflineThreshold('2w')).toEqual({ kind: 'invalid' })
    expect(parseOfflineThreshold('1.5h')).toEqual({ kind: 'invalid' })
    expect(parseOfflineThreshold('-3h')).toEqual({ kind: 'invalid' })
  })

  it('formatOfflineThreshold 口径文案：0 全清、整除天/小时优先、其余分钟', () => {
    expect(formatOfflineThreshold(0)).toBe('全部离线')
    expect(formatOfflineThreshold(10080)).toBe('7 天')
    expect(formatOfflineThreshold(120)).toBe('2 小时')
    expect(formatOfflineThreshold(90)).toBe('90 分钟')
    expect(formatOfflineThreshold(45)).toBe('45 分钟')
  })
})

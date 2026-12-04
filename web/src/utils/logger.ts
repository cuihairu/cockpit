/**
 * Unified logging utility
 * Production logs errors only; development can log more
 */

const isDev = import.meta.env.MODE === 'development'

type LogLevel = 'info' | 'warn' | 'error' | 'debug'

class Logger {
  private formatMessage(level: LogLevel, ...args: unknown[]): string {
    const timestamp = new Date().toISOString()
    const message = args.map(arg => {
      if (typeof arg === 'object') {
        try {
          return JSON.stringify(arg)
        } catch {
          return String(arg)
        }
      }
      return String(arg)
    }).join(' ')
    return `[${timestamp}] [${level.toUpperCase()}] ${message}`
  }

  info(...args: unknown[]): void {
    if (isDev) {
      console.info(...args)
    }
  }

  warn(...args: unknown[]): void {
    if (isDev) {
      console.warn(...args)
    }
  }

  error(...args: unknown[]): void {
    // Errors are always logged
    console.error(this.formatMessage('error', ...args))
  }

  debug(...args: unknown[]): void {
    if (isDev) {
      console.log(...args)
    }
  }
}

export const logger = new Logger()

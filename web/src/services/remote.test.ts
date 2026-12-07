import { beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('axios', () => {
  const instance = {
    get: vi.fn().mockResolvedValue({}),
    post: vi.fn().mockResolvedValue({}),
    put: vi.fn().mockResolvedValue({}),
    delete: vi.fn().mockResolvedValue({}),
    interceptors: {
      request: { use: vi.fn() },
      response: { use: vi.fn() },
    },
  }
  return { default: { create: vi.fn(() => instance) } }
})

import axios from 'axios'

// jsdom's location does not allow assigning href directly; replace it wholesale with a writable object
const locationStub = { href: '' }
vi.stubGlobal('location', locationStub)
import {
  createRemoteSession,
  createRemoteTicket,
  deleteRemoteSession,
  getRemoteSession,
  getRemoteSessions,
} from './remote'

const mockInstance = axios.create() as unknown as Record<'get' | 'post' | 'put' | 'delete', ReturnType<typeof vi.fn>>

// interceptors.use recorded during module load is unreliable under the vitest mock;
// resetModules replays module registration to reliably obtain the handler
async function captureInterceptors() {
  vi.resetModules()
  await import('./remote')
  const ax = (await import('axios')).default as unknown as {
    create: () => {
      interceptors: {
        request: { use: { mock: { calls: unknown[][] } } }
        response: { use: { mock: { calls: unknown[][] } } }
      }
    }
  }
  return ax.create().interceptors
}

describe('remote 服务', () => {
  beforeEach(() => {
    for (const m of [mockInstance.get, mockInstance.post, mockInstance.put, mockInstance.delete]) {
      m.mockClear()
      m.mockResolvedValue({})
    }
    localStorage.clear()
  })

  it('createRemoteTicket 转蛇形 body 并映射 expires_at', async () => {
    mockInstance.post.mockResolvedValue({ ticket: 't1', expires_at: '2026-01-01T00:00:00Z' })
    const ticket = await createRemoteTicket({
      agentId: 'ag', host: 'h', port: 22, protocol: 'ssh', username: 'u', password: 'p',
    })
    expect(mockInstance.post).toHaveBeenCalledWith('/tickets', {
      agent_id: 'ag', host: 'h', port: 22, protocol: 'ssh',
      username: 'u', password: 'p', domain: undefined, width: undefined, height: undefined,
    })
    expect(ticket).toEqual({ ticket: 't1', expiresAt: '2026-01-01T00:00:00Z' })
  })

  it('sessions CRUD', async () => {
    mockInstance.get.mockResolvedValue({ data: [{ id: 's1' }] })
    await expect(getRemoteSessions()).resolves.toEqual([{ id: 's1' }])
    expect(mockInstance.get).toHaveBeenCalledWith('/sessions')

    await createRemoteSession({ agentId: 'ag', protocol: 'vnc', host: 'h', port: 5900 })
    expect(mockInstance.post).toHaveBeenCalledWith('/sessions', { agentId: 'ag', protocol: 'vnc', host: 'h', port: 5900 })

    await getRemoteSession('s1')
    expect(mockInstance.get).toHaveBeenCalledWith('/sessions/s1')

    await deleteRemoteSession('s1')
    expect(mockInstance.delete).toHaveBeenCalledWith('/sessions/s1')
  })
})

describe('remote 拦截器', () => {
  it('请求拦截器注入 Bearer，无 token 不注入', async () => {
    const { request } = await captureInterceptors()
    type ReqCfg = { headers: Record<string, string> }
    const [onReq] = request.use.mock.calls[0] as [(c: ReqCfg) => ReqCfg]
    localStorage.setItem('token', 'tk')
    expect(onReq({ headers: {} }).headers.Authorization).toBe('Bearer tk')
    localStorage.removeItem('token')
    expect(onReq({ headers: {} }).headers.Authorization).toBeUndefined()
  })

  it('请求拦截器错误分支原样 reject', async () => {
    const { request } = await captureInterceptors()
    const [, onErr] = request.use.mock.calls[0] as [unknown, (e: Error) => Promise<never>]
    await expect(onErr(new Error('boom'))).rejects.toThrow('boom')
  })

  it('响应拦截器直通 data；401 清凭证跳登录；非 401 原样 reject', async () => {
    const { response } = await captureInterceptors()
    const [onRes, onResErr] = response.use.mock.calls[0] as [
      (r: { data: unknown }) => unknown,
      (e: unknown) => Promise<never>,
    ]
    expect(onRes({ data: 'x' })).toBe('x')

    localStorage.setItem('token', 't')
    localStorage.setItem('username', 'u')
    await expect(onResErr({ response: { status: 401 } })).rejects.toMatchObject({ response: { status: 401 } })
    expect(localStorage.getItem('token')).toBeNull()
    expect(locationStub.href).toBe('/login')

    await expect(onResErr(new Error('net'))).rejects.toThrow('net')
  })
})

describe('remote 凭据保险箱', () => {
  beforeEach(() => {
    for (const m of [mockInstance.get, mockInstance.post, mockInstance.put, mockInstance.delete]) {
      m.mockClear()
      m.mockResolvedValue({})
    }
  })

  it('verifyVault 记录 token；save/delete 带 X-Vault-Token；list 映射元数据', async () => {
    const { verifyVault, hasVaultToken, saveVaultCredential, deleteVaultCredential, listVaultCredentials } =
      await import('./remote')

    // after vi.resetModules (interceptor tests) module state has been reset -- confirm it is empty first
    expect(hasVaultToken()).toBe(false)

    mockInstance.post.mockResolvedValue({ token: 'vt-9', expires_at: '2026-01-01T00:00:00Z' })
    const r = await verifyVault({ password: 'pw' })
    expect(r).toEqual({ token: 'vt-9', expiresAt: '2026-01-01T00:00:00Z' })
    expect(mockInstance.post).toHaveBeenCalledWith('/vault/verify', { password: 'pw', totp_code: undefined })
    expect(hasVaultToken()).toBe(true)

    await saveVaultCredential({ agentId: 'ag', host: 'h', port: 22, protocol: 'ssh', username: 'u', password: 'p' })
    expect(mockInstance.put).toHaveBeenCalledWith(
      '/vault/credentials',
      {
        agent_id: 'ag', host: 'h', port: 22, protocol: 'ssh',
        username: 'u', password: 'p', private_key: undefined, domain: undefined,
      },
      { headers: { 'X-Vault-Token': 'vt-9' } },
    )

    mockInstance.get.mockResolvedValue({ data: [{ id: 'c1' }] })
    await expect(listVaultCredentials()).resolves.toEqual([{ id: 'c1' }])

    await deleteVaultCredential('c1')
    expect(mockInstance.delete).toHaveBeenCalledWith('/vault/credentials/c1', {
      headers: { 'X-Vault-Token': 'vt-9' },
    })
  })

  // vault calls before second-factor verification carry no X-Vault-Token (vaultHeaders empty side),
  // and when the list response lacks data it falls back to an empty array (?? [] branch)
  it('未二次验证时 vault 头为空对象；list 缺 data 兜底空数组', async () => {
    vi.resetModules()
    const { saveVaultCredential: save, listVaultCredentials: list, hasVaultToken } =
      await import('./remote')
    expect(hasVaultToken()).toBe(false)

    mockInstance.put.mockResolvedValue({})
    await save({ agentId: 'ag', host: 'h', port: 22, protocol: 'ssh', username: 'u' })
    expect(mockInstance.put).toHaveBeenCalledWith(
      '/vault/credentials',
      expect.objectContaining({ agent_id: 'ag' }),
      { headers: {} },
    )

    mockInstance.get.mockResolvedValue({ data: null })
    await expect(list()).resolves.toEqual([])
    mockInstance.get.mockResolvedValue({})
    await expect(list()).resolves.toEqual([])
  })

  it('createRemoteTicket useSaved → use_saved: true', async () => {
    const { createRemoteTicket: create } = await import('./remote')
    mockInstance.post.mockResolvedValue({ ticket: 't2', expires_at: '' })
    await create({ agentId: 'ag', host: 'h', port: 22, protocol: 'ssh', useSaved: true })
    expect(mockInstance.post).toHaveBeenCalledWith('/tickets', expect.objectContaining({ use_saved: true }))
  })

  it('vault 401 不触发登录跳转（只代表二次验证缺失）', async () => {
    const { response } = await captureInterceptors()
    const [, onResErr] = response.use.mock.calls[0] as [
      unknown,
      (e: unknown) => Promise<never>,
    ]
    locationStub.href = ''
    await expect(
      onResErr({ response: { status: 401 }, config: { url: '/vault/credentials' } }),
    ).rejects.toMatchObject({ response: { status: 401 } })
    expect(locationStub.href).toBe('')
  })
})

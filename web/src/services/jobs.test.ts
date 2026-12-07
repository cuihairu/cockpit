import { beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('axios', () => {
  const instance = {
    get: vi.fn().mockResolvedValue({}),
    post: vi.fn().mockResolvedValue({}),
    interceptors: {
      request: { use: vi.fn() },
      response: { use: vi.fn() },
    },
  }
  return { default: { create: vi.fn(() => instance) } }
})

import axios from 'axios'

// jsdom location does not allow assigning href directly, replace it wholesale with a writable object
const locationStub = { href: '' }
vi.stubGlobal('location', locationStub)
import { cancelJob, createJob, createJobWithApproval, getJob, listJobs } from './jobs'

const mockInstance = axios.create() as unknown as Record<'get' | 'post', ReturnType<typeof vi.fn>>

// interceptors.use recorded at module load time is unreliable under the vitest mock environment;
// resetModules replays the module registration so the handler can be captured reliably
async function captureInterceptors() {
  vi.resetModules()
  await import('./jobs')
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

describe('jobs 服务', () => {
  beforeEach(() => {
    for (const m of [mockInstance.get, mockInstance.post]) {
      m.mockClear()
      m.mockResolvedValue({})
    }
    localStorage.clear()
  })

  it('listJobs 解包 jobs 数组，过滤参数走 query', async () => {
    mockInstance.get.mockResolvedValue({ jobs: [{ id: 'j1', status: 'success' }] })
    await expect(listJobs()).resolves.toEqual([{ id: 'j1', status: 'success' }])
    expect(mockInstance.get).toHaveBeenCalledWith('', { params: undefined })
    // empty payload also falls back to an empty array
    mockInstance.get.mockResolvedValue({})
    await expect(listJobs()).resolves.toEqual([])
    // status filter passes through
    await listJobs({ status: 'cancelled' })
    expect(mockInstance.get).toHaveBeenCalledWith('', { params: { status: 'cancelled' } })
  })

  it('createJob 透传 type/target/parameters', async () => {
    mockInstance.post.mockResolvedValue({ id: 'j1', status: 'success' })
    const job = await createJob({
      type: 'agent.exec',
      target: 'a1',
      parameters: { command: 'uptime', timeout_s: 30 },
    })
    expect(mockInstance.post).toHaveBeenCalledWith('', {
      type: 'agent.exec',
      target: 'a1',
      parameters: { command: 'uptime', timeout_s: 30 },
    })
    expect(job).toEqual({ id: 'j1', status: 'success' })
  })

  it('createJobWithApproval 提交审批（202，不直接建 Job）', async () => {
    mockInstance.post.mockResolvedValue({ id: 'ap1', status: 'pending' })
    const v = await createJobWithApproval({
      target: 'a1',
      parameters: { command: 'reboot-now', timeout_s: 60 },
    })
    expect(mockInstance.post).toHaveBeenCalledWith('', {
      approval: 'required',
      type: 'agent.exec',
      target: 'a1',
      parameters: { command: 'reboot-now', timeout_s: 60 },
    })
    expect(v.status).toBe('pending')
  })

  it('getJob 按 id 拼路径', async () => {
    mockInstance.get.mockResolvedValue({ id: 'j1' })
    await getJob('j1')
    expect(mockInstance.get).toHaveBeenCalledWith('/j1')
  })

  it('cancelJob POST cancel 路径（W3：pending 可撤）', async () => {
    mockInstance.post.mockResolvedValue({ id: 'j1', status: 'cancelled' })
    const job = await cancelJob('j1')
    expect(mockInstance.post).toHaveBeenCalledWith('/j1/cancel')
    expect(job.status).toBe('cancelled')
  })
})

describe('jobs 拦截器', () => {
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
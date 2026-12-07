import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import Proxy from './index'
import type { Agent } from '@/types'

// Proxy: agent select labels and disabling / nginx and traefik two branches (Descriptions/Alert/extra) /
// site table and config preview / create validation and edit save / delete

const apiMock = vi.hoisted(() => ({
  getAgents: vi.fn(),
  getProxyStatus: vi.fn(),
  getProxySites: vi.fn(),
  getProxySite: vi.fn(),
  applyProxySite: vi.fn(),
  deleteProxySite: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))
vi.mock('@/hooks/usePerm', () => ({ usePerm: () => true }))

const msgSuccess = vi.spyOn(message, 'success')
const msgError = vi.spyOn(message, 'error')

const mkAgent = (id: string, hostname: string, cap: string | null, offline = false, version = '1.24'): Agent =>
  ({
    id,
    hostname,
    ip: '1.2.3.4',
    status: offline ? 'offline' : 'online',
    lastSeen: '0',
    capabilities: cap ? [{ type: cap, metadata: { version } }] : [],
  }) as unknown as Agent

const agents = [
  mkAgent('ag-1', 'gw-nginx', 'nginx-proxy'),
  mkAgent('ag-2', 'gw-traefik', 'traefik-proxy', false, 'v3.1'),
  mkAgent('ag-3', 'gw-offline', 'nginx-proxy', true),
  mkAgent('ag-4', 'plain', null),
]

const status = { backend: 'nginx' as const, installed: true, version: '1.24.0', confDir: '/etc/nginx/conf.d', siteCount: 2, reloadMode: 'signal' as const }
const sites = {
  sites: [
    { name: 'blog', serverNames: ['blog.example.com', 'www.example.com'], upstream: '127.0.0.1:3000', scheme: 'https' as const, tlsCert: '/c.pem', tlsKey: '/k.pem', websocket: true },
    { name: 'api', serverNames: ['api.example.com'], upstream: '127.0.0.1:9000', scheme: 'http' as const },
  ],
}

const renderPage = (over?: {
  agents?: Agent[]
  status?: unknown
  sites?: unknown
}) => {
  apiMock.getAgents.mockResolvedValue(over?.agents ?? agents)
  apiMock.getProxyStatus.mockResolvedValue(over?.status ?? status)
  apiMock.getProxySites.mockResolvedValue(over?.sites ?? sites)
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <Proxy />
    </QueryClientProvider>,
  )
}

const rowOf = (cell: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('tr.ant-table-row')).find((tr) =>
    tr.textContent?.includes(cell)) as HTMLTableRowElement

// pick the gateway host (the card extra Select, first in the DOM)
const pickAgent = async (label: string) => {
  fireEvent.mouseDown(document.querySelector('.ant-select-selector')!)
  const opt = await waitFor(() => {
    const el = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
      (o) => o.textContent?.startsWith(label))
    if (!el) throw new Error(`option not found: ${label}`)
    return el as HTMLElement
  })
  fireEvent.click(opt)
}

const modalOk = async () => {
  await act(async () => {
    fireEvent.click(document.querySelector('.ant-modal-footer .ant-btn-primary')!)
  })
}

describe('Proxy', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('下拉标签：后端与版本、离线与未检测提示；未选时空态', async () => {
    renderPage()
    expect(await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')).toBeInTheDocument()
    expect(apiMock.getProxyStatus).not.toHaveBeenCalled()
    fireEvent.mouseDown(document.querySelector('.ant-select-selector')!)
    await waitFor(() =>
      expect(document.querySelectorAll('.ant-select-item-option').length).toBeGreaterThan(0))
    const optText = (label: string) => {
      const el = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
        (o) => o.textContent?.startsWith(label))
      return { el, text: el?.textContent ?? '' }
    }
    expect(optText('gw-nginx').text).toBe('gw-nginx（Nginx 1.24）')
    expect(optText('gw-traefik').text).toBe('gw-traefik（Traefik v3.1）')
    expect(optText('gw-offline').text).toBe('gw-offline（Nginx 1.24）（离线）')
    expect(optText('plain').text).toBe('plain（未检测到 Nginx/Traefik）')
    expect((optText('gw-offline').el as HTMLElement).classList.contains('ant-select-item-option-disabled')).toBe(true)
    expect((optText('plain').el as HTMLElement).classList.contains('ant-select-item-option-disabled')).toBe(true)
  })

  it('选 nginx 主机：Descriptions、信息 Alert 与站点表', async () => {
    renderPage()
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    await act(async () => {
      await pickAgent('gw-nginx')
    })
    expect(await screen.findByText('blog')).toBeInTheDocument()
    expect(screen.getByText('Nginx')).toBeInTheDocument()
    expect(screen.getByText('1.24.0')).toBeInTheDocument()
    expect(screen.getByText('/etc/nginx/conf.d')).toBeInTheDocument()
    expect(screen.getByText('nginx -s reload')).toBeInTheDocument() // reloadMode=signal default text
    expect(screen.getByText(/应用前先 nginx -t 校验/)).toBeInTheDocument()
    // site row: domain Tag, HTTPS Tag, WebSocket support
    expect(screen.getByText('blog.example.com')).toBeInTheDocument()
    expect(screen.getByText('HTTPS')).toBeInTheDocument()
    expect(screen.getByText('支持')).toBeInTheDocument()
    expect(screen.getByText('api.example.com')).toBeInTheDocument()
    expect(screen.getByText('HTTP')).toBeInTheDocument()
  })

  it('traefik 分支：热加载文案、YAML 自检 Alert 与高级指令禁用', async () => {
    renderPage()
    // renderPage already mocks the nginx status; override it to traefik here (the call happens after picking the host)
    apiMock.getProxyStatus.mockResolvedValue({
      backend: 'traefik', installed: true, version: 'v3.1', confDir: '/etc/traefik/dynamic', siteCount: 1, reloadMode: 'hot',
    })
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    await act(async () => {
      await pickAgent('gw-traefik')
    })
    expect(await screen.findByText('Traefik')).toBeInTheDocument()
    expect(screen.getByText('热加载（file provider）')).toBeInTheDocument()
    expect(screen.getByText(/经 YAML 自检，失败不落盘/)).toBeInTheDocument()
    // create modal: extra TextArea disabled
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /新建站点/ }))
    })
    const extra = await screen.findByPlaceholderText('client_max_body_size 50m;')
    expect((extra as HTMLTextAreaElement).disabled).toBe(true)
  })

  it('配置预览与读取失败 fallback', async () => {
    apiMock.getProxySite.mockResolvedValue({ name: 'blog', content: 'server { listen 443; }' })
    renderPage()
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    await act(async () => {
      await pickAgent('gw-nginx')
    })
    expect(await screen.findByText('blog')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(within(rowOf('blog')).getByRole('button', { name: /配\s*置/ }))
    })
    expect(await screen.findByText('配置预览：blog')).toBeInTheDocument()
    expect(screen.getByText(/server \{ listen 443; \}/)).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-modal-close')!)
    apiMock.getProxySite.mockRejectedValue(new Error('boom'))
    await act(async () => {
      fireEvent.click(within(rowOf('blog')).getByRole('button', { name: /配\s*置/ }))
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('读取配置失败'))
  })

  it('编辑：回填且名称禁用，https 保存含证书', async () => {
    apiMock.applyProxySite.mockResolvedValue({})
    renderPage()
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    await act(async () => {
      await pickAgent('gw-nginx')
    })
    expect(await screen.findByText('blog')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(within(rowOf('blog')).getByRole('button', { name: /编辑/ }))
    })
    expect(await screen.findByText('编辑站点 blog')).toBeInTheDocument()
    expect((screen.getByPlaceholderText('如 blog') as HTMLInputElement).disabled).toBe(true)
    await modalOk()
    await waitFor(() =>
      expect(apiMock.applyProxySite).toHaveBeenCalledWith('ag-1', expect.objectContaining({
        name: 'blog',
        serverNames: ['blog.example.com', 'www.example.com'],
        scheme: 'https',
        tlsCert: '/c.pem',
        tlsKey: '/k.pem',
        websocket: true,
      })))
    expect(msgSuccess).toHaveBeenCalledWith('站点 blog 已应用')
  })

  it('编辑 http 站点：tlsCert/tlsKey 不入参（scheme 条件分支）', async () => {
    apiMock.applyProxySite.mockResolvedValue({})
    renderPage()
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    await act(async () => {
      await pickAgent('gw-nginx')
    })
    expect(await screen.findByText('api')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(within(rowOf('api')).getByRole('button', { name: /编辑/ }))
    })
    expect(await screen.findByText('编辑站点 api')).toBeInTheDocument()
    await modalOk()
    await waitFor(() => expect(apiMock.applyProxySite).toHaveBeenCalled())
    const site = apiMock.applyProxySite.mock.calls[0][1] as Record<string, unknown>
    expect(site.scheme).toBe('http')
    expect(site.tlsCert).toBeUndefined()
    expect(site.tlsKey).toBeUndefined()
  })

  it('新建：名称与上游格式校验；https 切换出证书必填', async () => {
    renderPage()
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    await act(async () => {
      await pickAgent('gw-nginx')
    })
    await screen.findByText('blog')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /新建站点/ }))
    })
    await modalOk()
    // required fields
    expect(await screen.findByText('请输入站点名称')).toBeInTheDocument()
    // name format + upstream format
    fireEvent.change(screen.getByPlaceholderText('如 blog'), { target: { value: 'Bad Name' } })
    fireEvent.change(screen.getByPlaceholderText('127.0.0.1:3000'), { target: { value: 'http://x' } })
    await modalOk()
    expect(await screen.findByText('小写字母/数字开头，可用 - 和 _，最长 64 字符')).toBeInTheDocument()
    expect(screen.getByText('形如 127.0.0.1:3000')).toBeInTheDocument()
    // switch to https then submit: cert/private key required errors appear (message needs validation to trigger)
    // the Radio HTTPS collides with the table column Tag name, locate the second radio button structurally
    fireEvent.click(document.querySelectorAll('.ant-radio-button-wrapper')[1])
    expect(await screen.findByText('证书路径')).toBeInTheDocument()
    await modalOk()
    expect(await screen.findByText('https 需要证书绝对路径')).toBeInTheDocument()
    expect(screen.getByText('https 需要私钥绝对路径')).toBeInTheDocument()
  })

  it('应用失败：applyError Alert 原样展示；删除走 Popconfirm', async () => {
    apiMock.applyProxySite.mockRejectedValue(Object.assign(new Error('x'), { response: { data: { error: 'nginx: [emerg] invalid host' } } }))
    apiMock.deleteProxySite.mockResolvedValue({})
    renderPage()
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    await act(async () => {
      await pickAgent('gw-nginx')
    })
    expect(await screen.findByText('blog')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(within(rowOf('api')).getByRole('button', { name: /编辑/ }))
    })
    await screen.findByText('编辑站点 api')
    await modalOk()
    // apply failure: Modal stays open and the error summary is shown
    expect(await screen.findByText(/nginx: \[emerg\] invalid host/)).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-modal-close')!)
    // delete: Popconfirm confirm text includes the backend name
    await act(async () => {
      fireEvent.click(within(rowOf('blog')).getByRole('button', { name: /删\s*除/ }))
    })
    expect(await screen.findByText('将从 Nginx 移除 blog，确认？')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    })
    await waitFor(() => expect(apiMock.deleteProxySite).toHaveBeenCalledWith('ag-1', 'blog'))
    expect(msgSuccess).toHaveBeenCalledWith('站点 blog 已删除')
  })

  it('删除失败：错误提示；配置预览 footer 关闭按钮', async () => {
    apiMock.deleteProxySite.mockRejectedValue(new Error('boom'))
    apiMock.getProxySite.mockResolvedValue({ name: 'api', content: 'server {}' })
    renderPage()
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    await act(async () => {
      await pickAgent('gw-nginx')
    })
    expect(await screen.findByText('blog')).toBeInTheDocument()
    await act(async () => {
      fireEvent.click(within(rowOf('blog')).getByRole('button', { name: /配\s*置/ }))
    })
    expect(await screen.findByText('配置预览：blog')).toBeInTheDocument()
    // the footer close button (not the top-right X)
    fireEvent.click(screen.getByRole('button', { name: /关\s*闭/ }))
    // delete failure
    await act(async () => {
      fireEvent.click(within(rowOf('blog')).getByRole('button', { name: /删\s*除/ }))
    })
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    })
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('删除失败'))
  })

  it('下拉标签：无版本后端、hostname 缺省用 id；capabilities 缺省禁用', async () => {
    renderPage({
      agents: [
        { id: 'ag-nv', hostname: 'no-ver', ip: '1.1.1.1', status: 'online', lastSeen: '0',
          capabilities: [{ type: 'nginx-proxy' }] } as unknown as Agent,
        { id: 'ag-tv', hostname: 'tf-ver', ip: '1.1.1.2', status: 'online', lastSeen: '0',
          capabilities: [{ type: 'traefik-proxy' }] } as unknown as Agent,
        { id: 'ag-noid', ip: '1.1.1.3', status: 'online', lastSeen: '0',
          capabilities: [{ type: 'nginx-proxy', metadata: {} }] } as unknown as Agent,
        { id: 'ag-nocaps', hostname: 'nocaps', ip: '1.1.1.4', status: 'online', lastSeen: '0' } as unknown as Agent,
      ],
    })
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    fireEvent.mouseDown(document.querySelector('.ant-select-selector')!)
    await waitFor(() =>
      expect(document.querySelectorAll('.ant-select-item-option').length).toBeGreaterThan(0))
    const optText = (label: string) =>
      Array.from(document.querySelectorAll('.ant-select-item-option')).find(
        (o) => o.textContent?.startsWith(label))?.textContent ?? ''
    expect(optText('no-ver')).toBe('no-ver（Nginx）')
    expect(optText('tf-ver')).toBe('tf-ver（Traefik）')
    // hostname missing -> shown as the id
    expect(optText('ag-noid')).toBe('ag-noid（Nginx）')
    // capabilities missing -> disabled with a not-detected hint
    expect(optText('nocaps')).toBe('nocaps（未检测到 Nginx/Traefik）')
  })

  it('systemctl 生效方式与无版本展示；站点空文案', async () => {
    renderPage({
      agents: [mkAgent('ag-1', 'gw-nginx', 'nginx-proxy')],
      status: {
        backend: 'nginx', installed: true, version: '', confDir: '/etc/nginx/conf.d', siteCount: 0, reloadMode: 'systemctl',
      },
      sites: { sites: [] },
    })
    await act(async () => {
      await pickAgent('gw-nginx')
    })
    expect(await screen.findByText('systemctl')).toBeInTheDocument()
    // empty version -> "installed"
    expect(screen.getByText('已安装')).toBeInTheDocument()
    expect(screen.getByText('暂无站点，点击「新建站点」下发第一个配置')).toBeInTheDocument()
  })

  it('未安装展示未检测到；traefik 无 confDir 用「配置目录」兜底', async () => {
    renderPage({
      agents: [mkAgent('ag-2', 'gw-traefik', 'traefik-proxy', false, 'v3.1')],
      status: { backend: 'traefik', installed: false, siteCount: 0, reloadMode: 'hot' },
      sites: { sites: [] },
    })
    await act(async () => {
      await pickAgent('gw-traefik')
    })
    expect(await screen.findByText('未检测到')).toBeInTheDocument()
    expect(screen.getByText(/只管理 配置目录 下的 cockpit-site-\*\.yml/)).toBeInTheDocument()
  })

  it('域名格式校验：非法域名提交被拒', async () => {
    // edit a site with an invalid domain directly (tags input produces no tag in jsdom), submit after refill triggers the validator
    apiMock.applyProxySite.mockResolvedValue({})
    renderPage({
      sites: {
        sites: [
          { name: 'bad', serverNames: ['bad domain!'], upstream: '127.0.0.1:80', scheme: 'http' as const },
        ],
      },
    })
    await screen.findByText('选择一台安装了 Nginx 或 Traefik 的主机开始管理')
    await act(async () => {
      await pickAgent('gw-nginx')
    })
    await screen.findByText('bad')
    await act(async () => {
      fireEvent.click(within(rowOf('bad')).getByRole('button', { name: /编辑/ }))
    })
    await screen.findByText('编辑站点 bad')
    await modalOk()
    expect(await screen.findByText('域名只能含字母/数字/点/连字符/通配符 *')).toBeInTheDocument()
    expect(apiMock.applyProxySite).not.toHaveBeenCalled()
  })
})

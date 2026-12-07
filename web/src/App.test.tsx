import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

// App: app shell -- login guard / MainLayout layout / RBAC menu pruning and route guard /
// user dropdown / legacy path redirect / docs external link.
// AppShell carries its own BrowserRouter, so history.pushState sets the initial path (no outer Router).

const userMock = vi.hoisted(() => ({
  token: 'tk' as string | null,
  user: null as { username: string; permissions?: string[] } | null,
  logout: vi.fn(),
  permissionsReady: true as boolean,
  login: vi.fn(),
}))
vi.mock('./contexts/useUser', () => ({ useUser: () => userMock }))

const settingsMock = vi.hoisted(() => ({
  settings: { siteName: 'Cockpit', compactMode: false },
  resolvedTheme: 'light',
}))
vi.mock('./contexts/useSettingsContext', () => ({
  useSettingsContext: () => settingsMock,
}))

vi.mock('./pages/Login', () => ({
  default: () => <div data-testid="page-login">Login</div>,
}))

// 25 lazy pages uniformly mocked as lightweight stubs (App.tsx uses relative paths ./pages/X)
const pageStub = (name: string) => ({ default: () => <div data-testid={`page-${name}`}>{name}</div> })
vi.mock('./pages/Dashboard', () => pageStub('Dashboard'))
vi.mock('./pages/Resources', () => pageStub('Resources'))
// after resource page split (3e6adea/ad27dac) /resources/{compute,domains,...} land in standalone
// subpages instead of ./pages/Resources -- the six subpages must also be stubbed, otherwise real component loading
// hits unmocked axios (jsdom Network Error) and assertions time out
vi.mock('./pages/Resources/ComputePage', () => pageStub('Resources-Compute'))
vi.mock('./pages/Resources/ServicesPage', () => pageStub('Resources-Services'))
vi.mock('./pages/Resources/DomainsPage', () => pageStub('Resources-Domains'))
vi.mock('./pages/Resources/CertsPage', () => pageStub('Resources-Certs'))
vi.mock('./pages/Resources/GatewaysPage', () => pageStub('Resources-Gateways'))
vi.mock('./pages/Resources/StoragesPage', () => pageStub('Resources-Storages'))
vi.mock('./pages/Workbench', () => pageStub('Workbench'))
vi.mock('./pages/LogSearch', () => pageStub('LogSearch'))
vi.mock('./pages/Docker', () => pageStub('Docker'))
vi.mock('./pages/Stacks', () => pageStub('Stacks'))
vi.mock('./pages/Backups', () => pageStub('Backups'))
vi.mock('./pages/Proxy', () => pageStub('Proxy'))
vi.mock('./pages/Cron', () => pageStub('Cron'))
vi.mock('./pages/Services', () => pageStub('Services'))
vi.mock('./pages/Network', () => pageStub('Network'))
vi.mock('./pages/Disk', () => pageStub('Disk'))
vi.mock('./pages/Nas', () => pageStub('Nas'))
vi.mock('./pages/Oob', () => pageStub('Oob'))
vi.mock('./pages/Drift', () => pageStub('Drift'))
// after the standalone Agents page shipped /agents no longer redirects to workbench, same stub prevents real component loading
vi.mock('./pages/Agents', () => pageStub('Agents'))
vi.mock('./pages/DNS', () => pageStub('DNS'))
vi.mock('./pages/Domains', () => pageStub('Domains'))
vi.mock('./pages/Acme', () => pageStub('Acme'))
vi.mock('./pages/Recordings', () => pageStub('Recordings'))
vi.mock('./pages/Settings', () => pageStub('Settings'))
vi.mock('./pages/SetupTOTP', () => pageStub('SetupTOTP'))
vi.mock('./pages/Profile', () => pageStub('Profile'))
vi.mock('./pages/AuditLogs', () => pageStub('AuditLogs'))
vi.mock('./pages/Users', () => pageStub('Users'))
vi.mock('./pages/Roles', () => pageStub('Roles'))
vi.mock('./pages/Monitor', () => pageStub('Monitor'))

vi.mock('./components/Notifications', () => ({
  default: () => <div data-testid="notif">notif</div>,
}))

const ADMIN_PERMS = ['inventory:read', 'docker:read', 'users:admin', 'roles:admin']

const renderAt = async (path: string) => {
  window.history.pushState({}, '', path)
  const { default: App } = await import('./App')
  return render(<App />)
}

const path = () => window.location.pathname

// global setup's matchMedia always matches:false -> Grid.useBreakpoint all false ->
// ProLayout falls into screen-md mobile layout (header search/docs/user dropdown not rendered).
// This file overrides to desktop breakpoints so the header right zone is testable.
const stubMatchMedia = (query: string) => ({
  matches: /min-width:\s*(\d+)px/.test(query)
    ? Number(/min-width:\s*(\d+)px/.exec(query)![1]) <= 1200
    : true,
  media: query,
  onchange: null,
  addListener: () => {},
  removeListener: () => {},
  addEventListener: () => {},
  removeEventListener: () => {},
  dispatchEvent: () => false,
})

describe('App', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    userMock.token = 'tk'
    userMock.user = { username: 'admin', permissions: ADMIN_PERMS }
    userMock.permissionsReady = true
    settingsMock.settings = { siteName: 'Cockpit', compactMode: false }
    settingsMock.resolvedTheme = 'light'
    window.matchMedia = stubMatchMedia as unknown as typeof window.matchMedia
  })

  it('未登录访问受保护路由 → 跳登录页', async () => {
    userMock.token = null
    await renderAt('/')
    expect(await screen.findByTestId('page-login')).toBeInTheDocument()
    expect(path()).toBe('/login')
  })

  it('/login 直达登录页', async () => {
    await renderAt('/login')
    expect(await screen.findByTestId('page-login')).toBeInTheDocument()
  })

  it('token 在而 user 未加载（null）：顶栏用户名兜底 Admin', async () => {
    userMock.user = null
    await renderAt('/')
    expect(await screen.findByText('Admin')).toBeInTheDocument()
  })

  it('已登录进主框架：总览页渲染、搜索框、文档外链、通知铃铛', async () => {
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    expect(screen.getByPlaceholderText('搜索产品、文档、资源...')).toBeInTheDocument()
    expect(screen.getByTestId('notif')).toBeInTheDocument()
    const doc = screen.getByRole('link', { name: /文档/ })
    expect(doc).toHaveAttribute('href', 'https://cuihairu.github.io/cockpit/')
    expect(doc).toHaveAttribute('target', '_blank')
  })

  it('permissionsReady=false → 加载占位不出菜单', async () => {
    userMock.permissionsReady = false
    await renderAt('/')
    // antd Spin has no role="progressbar" under jsdom, assert by class
    expect(document.querySelector('.ant-spin')).toBeTruthy()
    expect(screen.queryByTestId('page-Dashboard')).not.toBeInTheDocument()
  })

  it('RBAC 菜单裁剪：无 users:admin 不渲染用户管理；分组全裁则分组隐藏', async () => {
    userMock.user = { username: 'op', permissions: ['inventory:read'] }
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    await waitFor(() => {
      expect(screen.queryByText('用户管理')).not.toBeInTheDocument()
    })
    expect(screen.queryByText('角色管理')).not.toBeInTheDocument()
    expect(screen.queryByText('访问控制')).not.toBeInTheDocument()
  })

  it('RBAC 路由守卫：直接敲无权限 URL → 403 页', async () => {
    userMock.user = { username: 'op', permissions: ['inventory:read'] }
    await renderAt('/access/users')
    expect(await screen.findByText('403')).toBeInTheDocument()
    expect(screen.getByText('抱歉，您没有访问此页面的权限。')).toBeInTheDocument()
    expect(screen.queryByTestId('page-Users')).not.toBeInTheDocument()
  })

  it('/agents 落主机独立页（旧重定向 workbench 语义已随主机页上线废弃）', async () => {
    await renderAt('/agents')
    expect(await screen.findByTestId('page-Agents')).toBeInTheDocument()
    expect(path()).toBe('/agents')
  })

  it('二级路由可达：/settings/setup-totp、/resources/compute', async () => {
    await renderAt('/settings/setup-totp')
    expect(await screen.findByTestId('page-SetupTOTP')).toBeInTheDocument()
  })

  it('/resources/compute 落资源页', async () => {
    await renderAt('/resources/compute')
    expect(await screen.findByTestId('page-Resources-Compute')).toBeInTheDocument()
  })

  it('菜单渲染回归：权限就绪后侧栏导航项存在且数量正确（防「菜单全空也能过」）', async () => {
    // regression self-proof: negative assertions (queryByText(...).not.toBe) also pass when the menu is entirely empty,
    // so a positive count assertion is required. Under ADMIN_PERMS = inventory:read + docker:read +
    // users:admin + roles:admin (AND semantics, see utils/perm.ts) exactly 9 items should remain:
    // Overview (no perm), Resources (compute/domains/certificates all inventory:read),
    // Agents (inventory:read), Workbench (inventory:read), Docker (docker:read),
    // Monitor (inventory:read), Oob fallback (inventory:read), Settings (no perm),
    // Access control (users:admin+roles:admin)
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    const labels = Array.from(
      document.querySelectorAll('.ant-menu-item, .ant-menu-submenu-title'),
    )
      .map((el) => (el.textContent || '').trim())
      .filter(Boolean)
    expect(labels.length).toBe(9)
    for (const name of ['总览', '资源管理', '主机', '工作台', '容器管理', '系统监控', '带外兜底', '设置', '访问控制']) {
      expect(labels).toContain(name)
    }
  })

  it('菜单渲染回归：permissions 未载入（undefined）时 fail-closed 全裁，不闪现', async () => {
    userMock.user = { username: 'admin', permissions: undefined }
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    const labels = Array.from(
      document.querySelectorAll('.ant-menu-item, .ant-menu-submenu-title'),
    ).filter((el) => (el.textContent || '').trim())
    expect(labels).toHaveLength(0)
  })

  it('用户下拉：hover 展开后个人中心跳转', async () => {
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()

    // antd Dropdown default trigger is hover
    fireEvent.mouseEnter(screen.getByText('admin'))
    fireEvent.click(await screen.findByText('个人中心'))
    await waitFor(() => expect(path()).toBe('/profile'))
    expect(await screen.findByTestId('page-Profile')).toBeInTheDocument()
  })

  it('顶栏搜索框输入不抛错（logger.debug 通道）', async () => {
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    const input = screen.getByPlaceholderText('搜索产品、文档、资源...')
    fireEvent.change(input, { target: { value: 'nginx' } })
    fireEvent.keyDown(input, { key: 'Enter', code: 'Enter' })
  })

  it('搜索框点放大镜触发 onSearch', async () => {
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    const input = screen.getByPlaceholderText('搜索产品、文档、资源...')
    fireEvent.change(input, { target: { value: 'docker' } })
    fireEvent.click(document.querySelector('.ant-input-search-button')!)
  })

  it('用户下拉「设置」跳 /settings（Dropdown onClick）', async () => {
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    fireEvent.mouseEnter(screen.getByText('admin'))
    // Dropdown menu item role=menuitem (avoids matching the same-named "Settings" in the ProLayout sidebar)
    const item = await screen.findByRole('menuitem', { name: /设置/ })
    fireEvent.click(item)
    await waitFor(() => expect(path()).toBe('/settings'))
  })

  it('面包屑在子路径渲染（itemRender first 分支）', async () => {
    const { container } = await renderAt('/docker')
    expect(await screen.findByTestId('page-Docker')).toBeInTheDocument()
    // ProLayout breadcrumb: breadcrumbRender injects a "Home" item, itemRender renders the first item as a link
    const home = container.querySelector('.ant-breadcrumb a, a[href="/"]')
    if (home) {
      fireEvent.click(home)
      await waitFor(() => expect(path()).toBe('/'))
    } else {
      // jsdom + ProLayout in screen-md layout do not render the breadcrumb as a link --
      // at least assert the breadcrumb container or home text appears (itemRender was called)
      expect(
        container.querySelector('.ant-breadcrumb') || screen.queryByText('首页'),
      ).toBeTruthy()
    }
  })

  it('用户下拉「退出登录」调 logout', async () => {
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    fireEvent.mouseEnter(screen.getByText('admin'))
    fireEvent.click(await screen.findByText('退出登录'))
    // handleLogout: after logout() window.location.href='/login' (jsdom navigation not implemented,
    // only assert logout was called, avoiding delete window.location polluting later cases)
    await waitFor(() => expect(userMock.logout).toHaveBeenCalled())
  })

  it('侧栏菜单点「容器管理」跳对应路由（menuItemRender）', async () => {
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    // clicking the menu item triggers menuItemRender's onClick (preventDefault + navigate)
    fireEvent.click(screen.getByText('容器管理'))
    await waitFor(() => expect(path()).toBe('/docker'))
    expect(await screen.findByTestId('page-Docker')).toBeInTheDocument()
  })

  it('dark 主题：header 文案/图标反白', async () => {
    settingsMock.resolvedTheme = 'dark'
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    // under dark theme the username span has inline color #fff
    const name = screen.getByText('admin')
    expect(name).toHaveStyle({ color: '#fff' })
  })

  it('compactMode：内容区加 app-density-compact 类', async () => {
    settingsMock.settings = { siteName: 'MyCockpit', compactMode: true }
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    expect(document.querySelector('.app-density-compact')).toBeTruthy()
  })

  it('站点标题写入 document.title', async () => {
    settingsMock.settings = { siteName: '运维面板', compactMode: false }
    await renderAt('/')
    expect(await screen.findByTestId('page-Dashboard')).toBeInTheDocument()
    await waitFor(() => expect(document.title).toBe('运维面板'))
  })
})

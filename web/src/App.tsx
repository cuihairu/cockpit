import { useEffect, lazy, Suspense, useMemo } from 'react'
import { BrowserRouter, Routes, Route, Navigate, matchRoutes, useLocation, useNavigate } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { App as AntdApp, Grid, Result, Spin, theme as antdTheme } from 'antd'
import ProLayout, { ProLayoutProps } from '@ant-design/pro-layout'
import { Button, Dropdown, Avatar, Space, Input, ConfigProvider } from 'antd'
import {
  DashboardOutlined,
  ApiOutlined,
  DesktopOutlined,
  ClusterOutlined,
  HddOutlined,
  DatabaseOutlined,
  SettingOutlined,
  UserOutlined,
  LogoutOutlined,
  QuestionCircleOutlined,
  AppstoreOutlined,
  ContainerOutlined,
  RocketOutlined,
  CloudUploadOutlined,
  DeploymentUnitOutlined,
  ClockCircleOutlined,
  PlayCircleOutlined,
  ApartmentOutlined,
  ThunderboltOutlined,
  SafetyCertificateOutlined,
  SafetyOutlined,
  GlobalOutlined,
  LinkOutlined,
  VideoCameraOutlined,
  FileSearchOutlined,
  TeamOutlined,
  AuditOutlined,
  SearchOutlined,
} from '@ant-design/icons'
import Login from './pages/Login'
import NotificationDropdown from './components/Notifications'
import ErrorBoundary from './components/ErrorBoundary'
import { SettingsProvider } from './contexts/SettingsContext'
import { UserProvider } from './contexts/UserContext'
import { useSettingsContext } from './contexts/useSettingsContext'
import { useUser } from './contexts/useUser'
import { permAll } from '@/utils/perm'
import { logger } from '@/utils/logger'
import { BrandLogo } from '@/components/BrandLogo'
import { ThemeColorSwatches } from '@/components/ThemeColorSwatches'
import { MobileTabBar } from '@/components/MobileTabBar'
import { resolveThemePreset } from '@/theme/themePresets'
import { resolveSkinTokens } from '@/theme/themeSkins'
import './App.less'

// Route-level code splitting
const Dashboard = lazy(() => import('./pages/Dashboard'))
const ComputePage = lazy(() => import('./pages/Resources/ComputePage'))
const ServicesResPage = lazy(() => import('./pages/Resources/ServicesPage'))
const DomainsPage = lazy(() => import('./pages/Resources/DomainsPage'))
const CertsPage = lazy(() => import('./pages/Resources/CertsPage'))
const GatewaysPage = lazy(() => import('./pages/Resources/GatewaysPage'))
const StoragesPage = lazy(() => import('./pages/Resources/StoragesPage'))
const CloudAccountsPage = lazy(() => import('./pages/Resources/CloudAccountsPage'))
const CloudInstancesPage = lazy(() => import('./pages/Resources/CloudInstancesPage'))
const Workbench = lazy(() => import('./pages/Workbench'))
const LogSearch = lazy(() => import('./pages/LogSearch'))
const Docker = lazy(() => import('./pages/Docker'))
const Stacks = lazy(() => import('./pages/Stacks'))
const Backups = lazy(() => import('./pages/Backups'))
const Proxy = lazy(() => import('./pages/Proxy'))
const Cron = lazy(() => import('./pages/Cron'))
const Jobs = lazy(() => import('./pages/Jobs'))
const Approvals = lazy(() => import('./pages/Approvals'))
const Workflows = lazy(() => import('./pages/Workflows'))
const Services = lazy(() => import('./pages/Services'))
const Network = lazy(() => import('./pages/Network'))
const Disk = lazy(() => import('./pages/Disk'))
const Firewall = lazy(() => import('./pages/Firewall'))
const Nas = lazy(() => import('./pages/Nas'))
const Oob = lazy(() => import('./pages/Oob'))
const Drift = lazy(() => import('./pages/Drift'))
const Agents = lazy(() => import('./pages/Agents'))
const DNS = lazy(() => import('./pages/DNS'))
const Domains = lazy(() => import('./pages/Domains'))
const Acme = lazy(() => import('./pages/Acme'))
const Recordings = lazy(() => import('./pages/Recordings'))
const Settings = lazy(() => import('./pages/Settings'))
const SetupTOTP = lazy(() => import('./pages/SetupTOTP'))
const Profile = lazy(() => import('./pages/Profile'))
const AuditLogs = lazy(() => import('./pages/AuditLogs'))
const Users = lazy(() => import('./pages/Users'))
const Roles = lazy(() => import('./pages/Roles'))
const Monitor = lazy(() => import('./pages/Monitor'))

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      refetchOnWindowFocus: false,
      retry: 1,
    },
  },
})

// Page loading fallback
const PageLoading = () => (
  <div style={{ display: 'flex', justifyContent: 'center', alignItems: 'center', height: '50vh' }}>
    <Spin size="large" />
  </div>
)

// Route config. perm: the permission point required to enter (read level, aligned with the GET
// semantics of the backend requiredPerms); omitted = login is enough (Dashboard/Settings — the Settings page
// contains a personal security Tab, module-level trimming is done inside the page). Arrays are AND semantics.
interface PermRouteItem {
  path: string
  name?: string
  icon?: React.ReactNode
  perm?: string | string[]
  routes?: PermRouteItem[]
}

const routeConfig: PermRouteItem = {
  path: '/',
  routes: [
    {
      path: '/',
      name: '总览',
      icon: <DashboardOutlined />,
    },
    {
      path: '/resources',
      name: '资源管理',
      icon: <AppstoreOutlined />,
      routes: [
        {
          path: '/resources/compute',
          name: '计算实例',
          perm: 'inventory:read',
        },
        {
          path: '/resources/domains',
          name: '域名',
          perm: 'inventory:read',
        },
        {
          path: '/resources/certificates',
          name: '证书',
          perm: 'inventory:read',
        },
        {
          path: '/acme',
          name: '证书签发',
          perm: 'acme:read',
        },
        {
          path: '/resources/services',
          name: '服务',
          perm: 'services:read',
        },
        {
          path: '/resources/gateways',
          name: '网关',
          perm: 'proxy:read',
        },
        {
          path: '/resources/storages',
          name: '存储',
          perm: 'nas:read',
        },
        {
          path: '/resources/cloud-accounts',
          name: '云账号',
          perm: 'cloud:read',
        },
        {
          path: '/resources/cloud-instances',
          name: '云实例',
          perm: 'cloud:read',
        },
      ],
    },
    {
      path: '/workbench',
      name: '工作台',
      icon: <ApiOutlined />,
      perm: 'inventory:read',
    },
    {
      path: '/agents',
      name: '主机',
      icon: <DesktopOutlined />,
      perm: 'inventory:read',
    },
    {
      path: '/logsearch',
      name: '日志检索',
      icon: <FileSearchOutlined />,
      perm: 'logs:read',
    },
    {
      path: '/docker',
      name: '容器管理',
      icon: <ContainerOutlined />,
      perm: 'docker:read',
    },
    {
      path: '/stacks',
      name: '应用部署',
      icon: <RocketOutlined />,
      perm: 'stack:read',
    },
    {
      path: '/backups',
      name: '备份管理',
      icon: <CloudUploadOutlined />,
      perm: 'backup:read',
    },
    {
      path: '/proxy',
      name: '反向代理',
      icon: <DeploymentUnitOutlined />,
      perm: 'proxy:read',
    },
    {
      path: '/cron',
      name: '定时任务',
      icon: <ClockCircleOutlined />,
      perm: 'cron:read',
    },
    {
      path: '/jobs',
      name: 'Job 执行',
      icon: <PlayCircleOutlined />,
      perm: 'jobs:read',
    },
    {
      path: '/approvals',
      name: '审批门',
      icon: <AuditOutlined />,
      perm: 'approvals:read',
    },
    {
      path: '/workflows',
      name: 'Workflow 编排',
      icon: <ApartmentOutlined />,
      perm: 'workflows:read',
    },
    {
      path: '/services',
      name: '服务管理',
      icon: <ThunderboltOutlined />,
      perm: 'services:read',
    },
    {
      path: '/network',
      name: '组网观测',
      icon: <ClusterOutlined />,
      perm: 'overlay:read',
    },
    {
      path: '/disk',
      name: '磁盘健康',
      icon: <HddOutlined />,
      perm: 'smart:read',
    },
    {
      path: '/firewall',
      name: '防火墙',
      icon: <SafetyOutlined />,
      perm: 'firewall:read',
    },
    {
      path: '/nas',
      name: '存储池',
      icon: <DatabaseOutlined />,
      perm: 'nas:read',
    },
    {
      path: '/oob',
      name: '带外兜底',
      icon: <ApiOutlined />,
      perm: 'inventory:read',
    },
    {
      path: '/drift',
      name: '漂移检测',
      icon: <SafetyCertificateOutlined />,
      perm: 'drift:read',
    },
    {
      path: '/dns',
      name: 'DNS 管理',
      icon: <GlobalOutlined />,
      perm: 'dns:read',
    },
    {
      path: '/domains',
      name: '域名绑定',
      icon: <LinkOutlined />,
      perm: 'dns:read',
    },
    {
      path: '/monitor',
      name: '系统监控',
      icon: <DashboardOutlined />,
      perm: 'inventory:read',
    },
    {
      path: '/recordings',
      name: '会话录制',
      icon: <VideoCameraOutlined />,
      perm: 'recordings:read',
    },
    {
      path: '/settings',
      name: '设置',
      icon: <SettingOutlined />,
    },
    {
      path: '/access',
      name: '访问控制',
      icon: <TeamOutlined />,
      routes: [
        {
          path: '/access/users',
          name: '用户管理',
          perm: 'users:admin',
        },
        {
          path: '/access/roles',
          name: '角色管理',
          perm: 'roles:admin',
        },
      ],
    },
  ],
}

// Protected route component
const ProtectedRoute = ({ children }: { children: React.ReactNode }) => {
  const { token } = useUser()
  if (!token) {
    return <Navigate to="/login" replace />
  }
  return <>{children}</>
}

// Menu trimming (RBAC P1 note 6): items without permission are not rendered; a group with all children trimmed is hidden too.
// When permissions are not loaded (undefined), trim everything — wait for /api/me to be ready before showing the menu
const filterMenuRoutes = (routes: PermRouteItem[], granted: string[] | undefined): PermRouteItem[] => {
  if (!granted) return []
  return routes
    .map((r) => ({ ...r, routes: r.routes ? filterMenuRoutes(r.routes, granted) : undefined }))
    .filter((r) => (!r.perm || permAll(granted, r.perm)) && (!r.routes || r.routes.length > 0))
}

// Flatten into (path → perm) pairs for route guard matchRoutes matching
const flattenPermRoutes = (routes: PermRouteItem[]): { path: string; perm?: string | string[] }[] =>
  routes.flatMap((r) => [{ path: r.path, perm: r.perm }, ...flattenPermRoutes(r.routes ?? [])])

const allPermRoutes = flattenPermRoutes(routeConfig.routes ?? [])

// 403 page (when the route guard rejects; the backend RBAC remains authoritative, the guard is pure UX — directly typing a URL
// to a page without permission is intercepted here; API calls inside the page get 403 from the backend)
const ForbiddenPage = () => (
  <Result
    status="403"
    title="403"
    subTitle="抱歉，您没有访问此页面的权限。"
  />
)

// Main layout component
const MainLayout = () => {
  const location = useLocation()
  const navigate = useNavigate()
  const { settings, resolvedTheme } = useSettingsContext()
  const { user, logout, permissionsReady } = useUser()
  // Narrow screens (< 768px): the mix top menu would overflow, force side;
  // under the side layout ProLayout has its own narrow-screen Drawer menu (see mobile-design.md D3)
  const screens = Grid.useBreakpoint()
  const isMobile = !screens.md

  // RBAC P1 note 6: trim the menu by permissions; the route guard checks permission for the current path
  const granted = user?.permissions
  const visibleRoutes = useMemo(
    () => filterMenuRoutes(routeConfig.routes ?? [], granted),
    [granted]
  )
  const permDenied = useMemo(() => {
    const matches = matchRoutes(allPermRoutes, { pathname: location.pathname })
    const perm = matches?.[matches.length - 1]?.route.perm
    return !!perm && !(granted && permAll(granted, perm))
  }, [location.pathname, granted])

  useEffect(() => {
    document.title = settings.siteName
  }, [settings.siteName])

  // No menu or routes until /api/me returns (fail-closed, to avoid flashing unauthorized content).
  // Placed after all hooks (rules-of-hooks)
  if (!permissionsReady) {
    return <PageLoading />
  }

  const handleLogout = () => {
    logout()
    window.location.href = '/login'
  }

  const userMenuItems = [
    {
      key: 'profile',
      icon: <UserOutlined />,
      label: '个人中心',
      onClick: () => {
        navigate('/profile')
      },
    },
    {
      key: 'settings',
      icon: <SettingOutlined />,
      label: '设置',
      onClick: () => {
        navigate('/settings')
      },
    },
    {
      type: 'divider' as const,
    },
    {
      key: 'logout',
      icon: <LogoutOutlined />,
      label: '退出登录',
      onClick: handleLogout,
    },
  ]

  const RightContent = () => (
    <Space size="middle">
      <Button
        type="text"
        icon={<QuestionCircleOutlined />}
        href="https://cuihairu.github.io/cockpit/"
        target="_blank"
        style={{ color: resolvedTheme === 'dark' ? '#fff' : '#4E5969' }}
      >
        <span className="header-doc-text">文档</span>
      </Button>
      <ThemeColorSwatches />
      <NotificationDropdown />
      <Dropdown menu={{ items: userMenuItems }} placement="bottomRight">
        <Space style={{ cursor: 'pointer' }}>
          <Avatar size="small" icon={<UserOutlined />} />
          <span style={{ color: resolvedTheme === 'dark' ? '#fff' : '#1D2129', fontSize: 14 }}>
            {user?.username || 'Admin'}
          </span>
        </Space>
      </Dropdown>
    </Space>
  )

  const HeaderContent = () => (
    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', flex: 1 }}>
      <Input.Search
        placeholder="搜索产品、文档、资源..."
        style={{ maxWidth: 500, width: '100%' }}
        size="middle"
        enterButton={<Button aria-label="搜索" icon={<SearchOutlined />} />}
        onSearch={(value) => logger.debug('Search:', value)}
      />
    </div>
  )

  return (
    <>
      <ProLayout
        fixSiderbar
        layout={isMobile || settings.compactMode ? 'side' : 'mix'}
        theme={resolvedTheme}
        colorWeak={false}
        title={settings.siteName}
        logo={<BrandLogo size={26} color={resolveThemePreset(settings.themeColor).color} />}
        navTheme={resolvedTheme === 'dark' ? 'realDark' : 'light'}
        contentWidth="Fluid"
        location={{ pathname: location.pathname }}
        route={{ path: '/', routes: visibleRoutes } as ProLayoutProps['route']}
        fixedHeader
        siderWidth={208}
        headerContentRender={HeaderContent}
        rightContentRender={RightContent}
        headerTitleRender={(logo, title) => (
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            {logo}
            {title}
          </div>
        )}
        menuItemRender={(menuItemProps, defaultDom) => {
          return (
            <a
              href={menuItemProps.path}
              onClick={(e) => {
                e.preventDefault()
                navigate(menuItemProps.path || '/')
              }}
            >
              {defaultDom}
            </a>
          )
        }}
        breadcrumbRender={(routers = []) => {
          return [
            {
              path: '/',
              breadcrumbName: '首页',
            },
            ...routers,
          ]
        }}
        itemRender={(route, _params, routes, _paths) => {
          const first = routes.indexOf(route) === 0
          return first ? (
            <a href="/" onClick={(e) => { e.preventDefault(); navigate('/') }}>
              {route.breadcrumbName}
            </a>
          ) : (
            <span>{route.breadcrumbName}</span>
          )
        }}
        menuHeaderRender={false}
      >
        <div className={settings.compactMode ? 'app-density-compact' : undefined}>
          <Suspense fallback={<PageLoading />}>
            {permDenied ? <ForbiddenPage /> : (
            <Routes>
              <Route path="/" element={<Dashboard />} />
              <Route path="/resources/compute" element={<ComputePage />} />
              <Route path="/resources/services" element={<ServicesResPage />} />
              <Route path="/resources/domains" element={<DomainsPage />} />
              <Route path="/resources/certificates" element={<CertsPage />} />
              <Route path="/resources/gateways" element={<GatewaysPage />} />
              <Route path="/resources/storages" element={<StoragesPage />} />
              <Route path="/resources/cloud-accounts" element={<CloudAccountsPage />} />
              <Route path="/resources/cloud-instances" element={<CloudInstancesPage />} />
              <Route path="/workbench" element={<Workbench />} />
              <Route path="/logsearch" element={<LogSearch />} />
              <Route path="/agents" element={<Agents />} />
              <Route path="/docker" element={<Docker />} />
              <Route path="/stacks" element={<Stacks />} />
              <Route path="/backups" element={<Backups />} />
              <Route path="/proxy" element={<Proxy />} />
              <Route path="/cron" element={<Cron />} />
              <Route path="/jobs" element={<Jobs />} />
              <Route path="/approvals" element={<Approvals />} />
              <Route path="/workflows" element={<Workflows />} />
              <Route path="/services" element={<Services />} />
              <Route path="/network" element={<Network />} />
              <Route path="/disk" element={<Disk />} />
              <Route path="/firewall" element={<Firewall />} />
              <Route path="/nas" element={<Nas />} />
              <Route path="/oob" element={<Oob />} />
              <Route path="/drift" element={<Drift />} />
              <Route path="/dns" element={<DNS />} />
              <Route path="/domains" element={<Domains />} />
              <Route path="/acme" element={<Acme />} />
              <Route path="/recordings" element={<Recordings />} />
              <Route path="/monitor" element={<Monitor />} />
              <Route path="/settings" element={<Settings />} />
              <Route path="/settings/setup-totp" element={<SetupTOTP />} />
              <Route path="/settings/audit-logs" element={<AuditLogs />} />
              <Route path="/access/users" element={<Users />} />
              <Route path="/access/roles" element={<Roles />} />
              <Route path="/profile" element={<Profile />} />
            </Routes>
            )}
          </Suspense>
        </div>
      </ProLayout>
      {/* Narrow-screen bottom navigation (self-hides by breakpoint inside the component): driven by the permission-trimmed route tree */}
      <MobileTabBar routes={visibleRoutes} />
    </>
  )
}

const AppShell = () => {
  const { settings, resolvedTheme } = useSettingsContext()
  // The neutral palette comes from the current skin × current tier (same source as the CSS variables written by SettingsContext),
  // keeping antd built-in components (popups/dropdowns/tables) in sync with the hand-drawn styles in App.less
  const skin = resolveSkinTokens(settings.themeSkin, resolvedTheme, resolveThemePreset(settings.themeColor).color)

  return (
    <ConfigProvider
      theme={{
        algorithm: resolvedTheme === 'dark' ? antdTheme.darkAlgorithm : antdTheme.defaultAlgorithm,
        token: {
          colorPrimary: resolveThemePreset(settings.themeColor).color,
          borderRadius: 4,
          fontFamily: '-apple-system, BlinkMacSystemFont, "Inter", "Segoe UI", Roboto, "Helvetica Neue", sans-serif',
          fontSize: 13,
          colorText: skin.text,
          colorTextSecondary: skin.textMuted,
          colorTextTertiary: skin.textMuted,
          colorTextPlaceholder: skin.textMuted,
          colorTextDescription: skin.textMuted,
          colorBorder: skin.border,
          colorBorderSecondary: skin.borderSoft,
          colorBgLayout: skin.bg,
          colorBgContainer: skin.surface,
          colorBgElevated: skin.surface,
          colorFillAlter: skin.surfaceAlt,
          controlHeight: 32,
        },
        components: {
          Layout: {
            headerBg: skin.chrome,
            siderBg: skin.chrome,
            bodyBg: skin.bg,
          },
          Card: { borderRadiusLG: 4 },
          Button: { borderRadius: 4 },
          Table: { borderRadius: 4 },
          Input: { borderRadius: 4 },
          Select: { borderRadius: 4 },
          Modal: { borderRadiusLG: 6 },
        },
      }}
    >
      <AntdApp>
        <BrowserRouter>
          <Routes>
            <Route path="/login" element={<Login />} />
            <Route
              path="/*"
              element={
                <ProtectedRoute>
                  <MainLayout />
                </ProtectedRoute>
              }
            />
          </Routes>
        </BrowserRouter>
      </AntdApp>
    </ConfigProvider>
  )
}

const App = () => (
  <ErrorBoundary>
    <QueryClientProvider client={queryClient}>
      <UserProvider>
        <SettingsProvider>
          <AppShell />
        </SettingsProvider>
      </UserProvider>
    </QueryClientProvider>
  </ErrorBoundary>
)

export default App

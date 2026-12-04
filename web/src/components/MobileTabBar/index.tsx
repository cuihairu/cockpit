import { Dropdown, Grid } from 'antd'
import {
  AppstoreOutlined,
  ContainerOutlined,
  DashboardOutlined,
  DesktopOutlined,
  SettingOutlined,
} from '@ant-design/icons'
import type { ReactNode } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'

import './index.less'

// Structural subset: isomorphic to App.tsx's PermRouteItem (product of filterMenuRoutes);
// the component is unaware of perm semantics — already pruned before being passed in.
export interface MobileNavRoute {
  path: string
  name?: string
  routes?: MobileNavRoute[]
}

interface TabDef {
  path: string
  label: string
  icon: ReactNode
}

// The fixed four slots are picked by mobile-scenario frequency (Overview for status, hosts/containers for key actions, settings for connection changes);
// all other destinations collapse into "More"; visibility follows the passed-in route tree pruning (slots without permission hide automatically),
// consistent with mobile-design.md's "view on phone, change on desktop" positioning.
const FIXED_TABS: TabDef[] = [
  { path: '/', label: '总览', icon: <DashboardOutlined /> },
  { path: '/agents', label: '主机', icon: <DesktopOutlined /> },
  { path: '/docker', label: '容器', icon: <ContainerOutlined /> },
  { path: '/settings', label: '设置', icon: <SettingOutlined /> },
]

// More panel: expand the tree into leaves, parent name as a disambiguating prefix (same-named labels such as "Domains" vs "Domain bindings")
const flattenLeaves = (routes: MobileNavRoute[], parent?: string): { path: string; label: string }[] =>
  routes.flatMap((r) => {
    if (r.routes?.length) {
      return flattenLeaves(r.routes, r.name)
    }
    if (!r.name) return []
    return [{ path: r.path, label: parent ? `${parent} · ${r.name}` : r.name }]
  })

const routeInTree = (routes: MobileNavRoute[], path: string): boolean =>
  routes.some((r) => r.path === path || (r.routes?.length ? routeInTree(r.routes, path) : false))

// Bottom navigation (<768px): fixed to bottom + safe-area handling; desktop (>=md) renders nothing.
export const MobileTabBar = ({ routes }: { routes: MobileNavRoute[] }) => {
  const location = useLocation()
  const navigate = useNavigate()
  const screens = Grid.useBreakpoint()
  // Don't render while the breakpoint is undetermined (first render {}) — avoids a first-frame flash on desktop, appears a frame later on mobile
  if (screens.md !== false) {
    return null
  }

  const visibleTabs = FIXED_TABS.filter((tab) => routeInTree(routes, tab.path))
  const moreLeaves = flattenLeaves(routes).filter((leaf) => !FIXED_TABS.some((t) => t.path === leaf.path))

  const isActive = (path: string) => (path === '/' ? location.pathname === '/' : location.pathname.startsWith(path))

  const items = moreLeaves.map((leaf) => ({
    key: leaf.path,
    label: leaf.label,
    onClick: () => navigate(leaf.path),
  }))

  return (
    <nav className="mobile-tabbar" aria-label="移动端主导航">
      {visibleTabs.map((tab) => (
        <a
          key={tab.path}
          href={tab.path}
          className={`mobile-tabbar-item${isActive(tab.path) ? ' active' : ''}`}
          onClick={(e) => {
            e.preventDefault()
            navigate(tab.path)
          }}
        >
          {tab.icon}
          <span>{tab.label}</span>
        </a>
      ))}
      <Dropdown
        menu={{
          items,
          selectable: false,
          style: { maxHeight: '60vh', overflowY: 'auto' },
        }}
        placement="topRight"
        trigger={['click']}
      >
        <a href="#" className="mobile-tabbar-item" onClick={(e) => e.preventDefault()}>
          <AppstoreOutlined />
          <span>更多</span>
        </a>
      </Dropdown>
    </nav>
  )
}

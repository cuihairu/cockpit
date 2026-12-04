// ============ Reverse proxy (Nginx site management) ============

// proxy.status: nginx installation status overview
export interface ProxyStatus {
  backend?: 'nginx' | 'traefik' // Backend is distinguished from M2; an older agent without this field counts as nginx
  installed: boolean
  version: string
  confDir: string
  siteCount: number
  reloadMode: 'systemctl' | 'signal' | 'hot'
}

// Declaration of a reverse-proxy site (isomorphic with ProxySite on the agent side)
export interface ProxySite {
  name: string
  serverNames: string[]
  upstream: string
  scheme: 'http' | 'https'
  tlsCert?: string
  tlsKey?: string
  websocket?: boolean
  extra?: string
}

// proxy.site.get: site metadata + the fully rendered configuration text
export interface ProxySiteDetail {
  name: string
  site: ProxySite
  content: string
}

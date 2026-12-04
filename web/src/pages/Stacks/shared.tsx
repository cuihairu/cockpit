import axios from 'axios'
import dayjs from 'dayjs'

// Tail line-count options (kept consistent with container logs)
export const tailOptions = [
  { value: 50, label: '50 行' },
  { value: 100, label: '100 行' },
  { value: 200, label: '200 行' },
  { value: 500, label: '500 行' },
  { value: 2000, label: '2000 行' },
]

// Stack name validation: lowercase letters, digits, hyphens, underscores
export const STACK_NAME_PATTERN = /^[a-z0-9][a-z0-9_-]*$/

// Default compose.yml template for a new Stack (annotated nginx example)
export const DEFAULT_COMPOSE_TEMPLATE = `# nginx 示例 Stack
# 编辑后点击「保存」，再通过「启动」按钮部署服务
services:
  nginx:
    image: nginx:latest
    restart: unless-stopped
    ports:
      - "8080:80"
`

// compose.yml local upload (the M1 "upload" path): the browser reads the file text into the editor,
// bypassing the server transport -- validation guards live here; pages only handle catch-side messaging.
export const COMPOSE_MAX_BYTES = 256 * 1024

// Declare only the fields used (structural subset of File); tests can mock with plain objects.
export interface ComposeFileLike {
  name: string
  size: number
  text(): Promise<string>
}

// Validate and read the compose file content; throws on invalid input (the message text is user-facing verbatim).
export const readComposeFile = async (file: ComposeFileLike): Promise<string> => {
  if (!/\.ya?ml$/i.test(file.name)) {
    throw new Error('仅支持 .yml / .yaml 文件')
  }
  if (file.size > COMPOSE_MAX_BYTES) {
    throw new Error(`文件超过 ${Math.round(COMPOSE_MAX_BYTES / 1024)}KB 上限`)
  }
  const text = await file.text()
  if (!text.trim()) {
    throw new Error('文件内容为空')
  }
  return text
}

// Extract the backend error message from an axios error (supports multi-line text, e.g. docker compose config output)
export const extractApiError = (err: unknown, fallback = '请求失败'): string => {
  if (axios.isAxiosError(err)) {
    const data: unknown = err.response?.data
    if (typeof data === 'string' && data.trim()) return data
    if (data && typeof data === 'object') {
      const obj = data as { error?: unknown; message?: unknown }
      const msg = obj.error ?? obj.message
      if (typeof msg === 'string' && msg.trim()) return msg
    }
    if (err.message) return err.message
  }
  if (err instanceof Error && err.message) return err.message
  return fallback
}

// Unix second timestamp -> readable time
export const formatTimestamp = (ts: number): string => {
  if (!ts) return '-'
  return dayjs.unix(ts).format('YYYY-MM-DD HH:mm:ss')
}

// Service run ratio -> Tag color: all running = green, partial = orange, all stopped = gray
export const serviceStatusColor = (running: number, total: number): 'success' | 'warning' | 'default' => {
  if (total > 0 && running >= total) return 'success'
  if (running > 0) return 'warning'
  return 'default'
}

// Last deploy status -> Tag color
export const lastStatusColor = (status: string): string => {
  switch (status) {
    case 'success':
    case 'ok':
      return 'success'
    case 'failed':
    case 'error':
      return 'error'
    case 'running':
      return 'processing'
    default:
      return 'default'
  }
}

// Service docker state -> Tag color (aligned with the container management page palette)
export const serviceStateColor: Record<string, string> = {
  running: 'green',
  created: 'blue',
  paused: 'orange',
  exited: 'default',
  dead: 'red',
  restarting: 'gold',
}

// Stack async task action -> Chinese label
export const taskActionLabel: Record<string, string> = {
  up: '启动',
  down: '停止',
  restart: '重启',
  pull: '拉取镜像',
  remove: '删除',
  delete: '删除',
}

// New-Stack template library (M1.5): common personal services
export interface StackTemplate {
  key: string
  label: string
  compose: string
}

export const STACK_TEMPLATES: StackTemplate[] = [
  {
    key: 'empty',
    label: '空模板',
    compose: `# 从零开始编写 compose.yml\nservices: {}\n`,
  },
  {
    key: 'nginx',
    label: 'Nginx 静态站',
    compose: DEFAULT_COMPOSE_TEMPLATE,
  },
  {
    key: 'wordpress',
    label: 'WordPress 博客',
    compose: `# WordPress + MySQL
services:
  db:
    image: mysql:8.0
    restart: unless-stopped
    environment:
      MYSQL_ROOT_PASSWORD: change-me
      MYSQL_DATABASE: wordpress
    volumes:
      - db_data:/var/lib/mysql
  wordpress:
    image: wordpress:latest
    restart: unless-stopped
    ports:
      - "8080:80"
    environment:
      WORDPRESS_DB_HOST: db
      WORDPRESS_DB_PASSWORD: change-me
    volumes:
      - wp_data:/var/www/html
    depends_on:
      - db
volumes:
  db_data:
  wp_data:
`,
  },
  {
    key: 'npm',
    label: 'Nginx Proxy Manager',
    compose: `# 反向代理 + 证书管理（默认账号 admin@example.com / changeme）
services:
  app:
    image: jc21/nginx-proxy-manager:latest
    restart: unless-stopped
    ports:
      - "80:80"
      - "81:81"
      - "443:443"
    volumes:
      - data:/data
      - letsencrypt:/etc/letsencrypt
volumes:
  data:
  letsencrypt:
`,
  },
  {
    key: 'uptime-kuma',
    label: 'Uptime Kuma 拨测',
    compose: `# 服务拨测面板
services:
  kuma:
    image: louislam/uptime-kuma:1
    restart: unless-stopped
    ports:
      - "3001:3001"
    volumes:
      - kuma_data:/app/data
volumes:
  kuma_data:
`,
  },
]

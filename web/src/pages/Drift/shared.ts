import type { DriftCheckItem } from '@/types'

// Shared presentation constants for the Drift page (used by the index.tsx list column and DiffModal titles)
export const KIND_LABEL: Record<DriftCheckItem['kind'], string> = {
  nginx: '反代站点',
  traefik: 'Traefik 站点',
  cron: '定时任务',
  stack: '应用部署',
}

export const KIND_COLOR: Record<DriftCheckItem['kind'], string> = {
  nginx: 'green',
  traefik: 'cyan',
  cron: 'blue',
  stack: 'purple',
}

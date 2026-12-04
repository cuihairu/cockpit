// Cross-reload resumable upload (file-manager-design.md M5 D23-D25): pending uploads are registered in
// localStorage (single-browser semantics, per-viewer convenience), and the resume cursor still takes the remote
// file size as authoritative (same source as the D16 probe)——zero new server state, zero new endpoints
export interface PendingUpload {
  agentId: string
  dir: string
  name: string
  size: number
  lastModified: number
  uploaded: number
  ts: number
}
export const PENDING_UPLOADS_KEY = 'cockpit-pending-uploads'
export const PENDING_UPLOADS_MAX = 10 // FIFO capacity
export const PENDING_UPLOADS_TTL_MS = 7 * 24 * 3600 * 1000

export const readPendingUploads = (): PendingUpload[] => {
  try {
    const raw = localStorage.getItem(PENDING_UPLOADS_KEY)
    if (!raw) return []
    const now = Date.now()
    return (JSON.parse(raw) as PendingUpload[]).filter((e) => now - e.ts < PENDING_UPLOADS_TTL_MS)
  } catch {
    return []
  }
}

export const writePendingUploads = (list: PendingUpload[]) => {
  try {
    localStorage.setItem(PENDING_UPLOADS_KEY, JSON.stringify(list.slice(-PENDING_UPLOADS_MAX)))
  } catch {
    // Private browsing/storage disabled: resume registrations stay silently absent, the main upload flow is unaffected
  }
}

export const persistPendingUpload = (e: PendingUpload) => {
  const list = readPendingUploads().filter(
    (x) => !(x.agentId === e.agentId && x.dir === e.dir && x.name === e.name),
  )
  list.push(e)
  writePendingUploads(list)
}

export const removePendingUpload = (agentId: string, dir: string, name: string) => {
  writePendingUploads(
    readPendingUploads().filter((x) => !(x.agentId === agentId && x.dir === dir && x.name === name)),
  )
}

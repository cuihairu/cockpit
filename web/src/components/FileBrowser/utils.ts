// Pure utility/read helpers (split out of FileBrowser/index.tsx by responsibility; no component state coupling)
import { Modal } from 'antd'
import { api } from '@/services/api'
import { formatBytes } from '@/utils/format'
import { EDIT_MAX_BYTES, IMAGE_MIME } from './constants'

// Promise wrapper around Modal.confirm (ambiguous points in the resume validation matrix go to the user for a verdict)
export const confirmAsync = (title: string, content: string): Promise<boolean> =>
  new Promise((resolve) => {
    Modal.confirm({ title, content, onOk: () => resolve(true), onCancel: () => resolve(false) })
  })

export const imageExt = (name: string): string | null => {
  const idx = name.lastIndexOf('.')
  if (idx < 0) return null
  const ext = name.slice(idx + 1).toLowerCase()
  return IMAGE_MIME[ext] ? ext : null
}

// Path → breadcrumb segments (absolute paths split on /)
export const pathSegments = (p: string): Array<{ label: string; path: string }> => {
  const segs = [{ label: '/', path: '/' }]
  let acc = ''
  for (const part of p.split('/').filter(Boolean)) {
    acc += `/${part}`
    segs.push({ label: part, path: acc })
  }
  return segs
}

export const joinPath = (dir: string, name: string) =>
  dir === '/' ? `/${name}` : `${dir}/${name}`

export const toBase64 = (bytes: Uint8Array): string => {
  let bin = ''
  const chunk = 0x8000
  for (let i = 0; i < bytes.length; i += chunk) {
    bin += String.fromCharCode(...bytes.subarray(i, i + chunk))
  }
  return btoa(bin)
}

// Read a full text file (≤EDIT_MAX_BYTES), reject if larger——the editor scenario does not need big files
export const readFullText = async (agentId: string, path: string): Promise<string> => {
  let offset = 0
  let out = ''
  for (;;) {
    const chunk = await api.readFileChunk(agentId, path, offset, EDIT_MAX_BYTES)
    if (chunk.size > EDIT_MAX_BYTES) {
      throw new Error(`文件超过 ${formatBytes(EDIT_MAX_BYTES)}，不支持在线编辑，请下载后本地编辑`)
    }
    const bytes = Uint8Array.from(atob(chunk.data), (c) => c.charCodeAt(0))
    out += new TextDecoder().decode(bytes)
    if (chunk.eof) return out
    offset = chunk.size
  }
}

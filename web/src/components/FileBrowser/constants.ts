// Constants and static configuration (split out of FileBrowser/index.tsx by responsibility; pure data, no side effects)
export const EDIT_MAX_BYTES = 1024 * 1024 // The editor only allows ≤1MB of text (consistent with server-side validation)
// Upload (file-manager-design.md M3 D15-D17): ≤10MB single-chunk fast path; larger files go through chunking
// (one 1MB chunk = the agent fileWriteChunkLimit at full size; the first chunk truncates to create the file, the rest append)
export const UPLOAD_MAX_BYTES = 10 * 1024 * 1024
export const UPLOAD_CHUNK_MAX_BYTES = 2 * 1024 * 1024 * 1024
export const UPLOAD_CHUNK_BYTES = 1024 * 1024
// Image preview (file-manager-design.md M2 D14): whitelisted extensions + 20MB cap
export const PREVIEW_MAX_BYTES = 20 * 1024 * 1024
export const PREVIEW_CHUNK_BYTES = 1024 * 1024 // agent file.read single-chunk limit
export const IMAGE_MIME: Record<string, string> = {
  jpg: 'image/jpeg',
  jpeg: 'image/jpeg',
  png: 'image/png',
  gif: 'image/gif',
  webp: 'image/webp',
  bmp: 'image/bmp',
  svg: 'image/svg+xml',
  ico: 'image/x-icon',
  avif: 'image/avif',
}

// Permission 3x3 grid: three groups (owner/group/others) x the r/w/x bits
export const PERM_GRID: Array<{ label: string; bits: [number, number, number] }> = [
  { label: '属主', bits: [0o400, 0o200, 0o100] },
  { label: '属组', bits: [0o040, 0o020, 0o010] },
  { label: '其他', bits: [0o004, 0o002, 0o001] },
]
export const PERM_HEADS = ['读', '写', '执行']

// Remote file domain types
// Agent remote file entry (direct child of a directory, not recursive)
export interface FileEntry {
  name: string
  size: number
  mode: string // Octal permission, e.g. "0644"
  uid?: number // Owner uid (unix; windows/old agent is -1 or absent)
  gid?: number
  mtime: number
  isDir: boolean
  isSymlink: boolean
  target: string // symlink target (only present when isSymlink)
}

// file.read chunk result
export interface FileReadResult {
  data: string // base64
  size: number
  eof: boolean
}

// file.search text search result (see file-manager-design.md D10-D11)
export interface FileSearchMatch {
  path: string // Relative to the search root directory
  line: number
  text: string // Matched line (already truncated to 200 chars on the agent side)
}

export interface FileSearchResult {
  matches: FileSearchMatch[]
  truncated: boolean
  scanned: number
  skipped: number
}

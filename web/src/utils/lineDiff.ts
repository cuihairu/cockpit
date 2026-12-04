// Line-level unified diff (for the drift diff view, see docs/guide/drift-design.md M3/D22).
// Hand-rolled LCS to avoid a dependency: lines map to integer keys first (integer compares
// inside the DP), then full-table DP + backtrack yields the unified diff (del = baseline-only / add = in current / same = equal).

export interface DiffLine {
  type: 'same' | 'del' | 'add'
  text: string
  oldLine?: number // 1-based line number of a del/same row on the baseline side
  newLine?: number // 1-based line number of an add/same row on the current side
}

export interface DiffResult {
  lines: DiffLine[]
  truncated: boolean // either side exceeded the line cap and was truncated
}

// Per-side line cap for truncation (full DP table <=1001x1001 keeps memory and rendering in budget)
export const DIFF_MAX_LINES = 1000

export function lineDiff(expected: string, current: string): DiffResult {
  const a = expected.split('\n')
  const b = current.split('\n')
  let truncated = false
  if (a.length > DIFF_MAX_LINES) {
    a.length = DIFF_MAX_LINES
    truncated = true
  }
  if (b.length > DIFF_MAX_LINES) {
    b.length = DIFF_MAX_LINES
    truncated = true
  }

  // Line text -> compact integer key
  const keys = new Map<string, number>()
  const idOf = (line: string): number => {
    let id = keys.get(line)
    if (id === undefined) {
      id = keys.size
      keys.set(line, id)
    }
    return id
  }
  const x = a.map(idOf)
  const y = b.map(idOf)

  // Full LCS length table (Uint32Array; the default 0 exactly covers the i==m / j==n borders)
  const m = x.length
  const n = y.length
  const stride = n + 1
  const dp = new Uint32Array((m + 1) * stride)
  for (let i = m - 1; i >= 0; i--) {
    for (let j = n - 1; j >= 0; j--) {
      dp[i * stride + j] =
        x[i] === y[j]
          ? dp[(i + 1) * stride + j + 1] + 1
          : Math.max(dp[(i + 1) * stride + j], dp[i * stride + j + 1])
    }
  }

  // Backtrack: equal moves diagonally; otherwise prefer delete (baseline side advances first), yielding a stable unified diff
  const lines: DiffLine[] = []
  let i = 0
  let j = 0
  let oldLine = 1
  let newLine = 1
  while (i < m && j < n) {
    if (x[i] === y[j]) {
      lines.push({ type: 'same', text: a[i], oldLine: oldLine++, newLine: newLine++ })
      i++
      j++
    } else if (dp[(i + 1) * stride + j] >= dp[i * stride + j + 1]) {
      lines.push({ type: 'del', text: a[i], oldLine: oldLine++ })
      i++
    } else {
      lines.push({ type: 'add', text: b[j], newLine: newLine++ })
      j++
    }
  }
  while (i < m) {
    lines.push({ type: 'del', text: a[i], oldLine: oldLine++ })
    i++
  }
  while (j < n) {
    lines.push({ type: 'add', text: b[j], newLine: newLine++ })
    j++
  }

  return { lines, truncated }
}

// ============ Two-column pairing (M5/D26) ============

// One comparison row: left = baseline side (del/same), right = current side (add/same);
// change rows allow one side to be absent (pure add / pure del / uneven add-del counts)
export interface DiffPair {
  type: 'same' | 'change'
  left?: DiffLine
  right?: DiffLine
}

// pairDiffLines: unified diff -> two-column row pairs: same passes through; consecutive
// del/add blocks pair up in order, the surplus side gets exclusive rows (the renderer stripes the empty side)
export function pairDiffLines(lines: DiffLine[]): DiffPair[] {
  const rows: DiffPair[] = []
  let i = 0
  while (i < lines.length) {
    if (lines[i].type === 'same') {
      rows.push({ type: 'same', left: lines[i], right: lines[i] })
      i++
      continue
    }
    const dels: DiffLine[] = []
    const adds: DiffLine[] = []
    while (i < lines.length && lines[i].type !== 'same') {
      ;(lines[i].type === 'del' ? dels : adds).push(lines[i])
      i++
    }
    for (let k = 0; k < Math.max(dels.length, adds.length); k++) {
      rows.push({ type: 'change', left: dels[k], right: adds[k] })
    }
  }
  return rows
}

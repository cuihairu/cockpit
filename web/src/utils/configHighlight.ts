// Lightweight coloring for config text (used by the drift diff view, see docs/guide/drift-design.md M5).
// Single-line stateless lexer covering the four content kinds cockpit ships: nginx conf / Traefik and
// compose YAML / cron JSON / .env. Colors in order: comment line -> line-leading key (yaml `key:`, env
// `KEY=`, json `"key":`) -> nginx first-word directive -> quoted string -> number -> `{}`; punctuation,
// unmatched text keeps the default color. Deliberately conservative: no cross-line parse state, no guessing
// at inline # comments (nginx/URL values may legitimately contain #); prefer missing over wrong.

export interface ConfigToken {
  text: string
  color?: string
}

const COLORS = {
  comment: '#8c8c8c',
  key: '#722ed1',
  string: '#08979c',
  number: '#d46b08',
  punct: '#8c8c8c',
} as const

// Line-leading key: indent/list-item prefix + bare word or quoted JSON key + `:` or `=` (env)
const KEY_RE = /^(\s*(?:-\s+)?)("[^"]+"|[A-Za-z_][\w.-]*)(:| =|=)/
// nginx directive/block leading word: recognized only when the whole line looks like `word ...;` or `word ... {`
const NGINX_RE = /^(\s*)([a-z][\w]*)(\s+)(.*[;{]\s*)$/

// Standalone number: no word chars or dots glued on either side (v2, hunter2, IP fragments stay uncolored, to avoid splitting them apart)
const stickyStr = /"[^"]*"?|'[^']*'?/y
const stickyNum = /(?<![\w.])\d+(?:\.\d+)?(?![\w.])/y
const splitNumPunct =
  /((?<![\w.])\d+(?:\.\d+)?(?![\w.]))|([{};])/g

export function highlightConfigLine(line: string): ConfigToken[] {
  if (/^\s*#/.test(line)) return [{ text: line, color: COLORS.comment }]

  const tokens: ConfigToken[] = []
  const push = (text: string, color?: string) => {
    if (text) tokens.push({ text, color })
  }

  let rest = line
  const key = KEY_RE.exec(rest)
  const nginx = key ? null : NGINX_RE.exec(rest)
  if (key) {
    push(key[1])
    push(key[2], COLORS.key) // quotes count as key color too (JSON key)
    push(key[3]) // the separator after the key (: / = / space=) keeps the default color — slice cuts it off along with the rest, so it must be pushed back explicitly
    rest = rest.slice(key[0].length)
  } else if (nginx) {
    push(nginx[1])
    push(nginx[2], COLORS.key)
    push(nginx[3])
    rest = nginx[4]
  }

  let plain = ''
  const flushPlain = () => {
    // Split standalone numbers and punctuation out of non-string segments
    for (const seg of plain.split(splitNumPunct)) {
      if (!seg) continue
      if (/^\d/.test(seg)) push(seg, COLORS.number)
      else if (/^[{};]$/.test(seg)) push(seg, COLORS.punct)
      else push(seg)
    }
    plain = ''
  }

  for (let i = 0; i < rest.length; ) {
    stickyStr.lastIndex = i
    const str = stickyStr.exec(rest)
    if (str && str.index === i) {
      flushPlain()
      push(str[0], COLORS.string)
      i += str[0].length
      continue
    }
    stickyNum.lastIndex = i
    const num = stickyNum.exec(rest)
    if (num && num.index === i) {
      flushPlain()
      push(num[0], COLORS.number)
      i += num[0].length
      continue
    }
    plain += rest[i]
    i++
  }
  flushPlain()
  return tokens
}

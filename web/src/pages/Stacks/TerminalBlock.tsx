// Dark terminal-style text block (aligns with the container page log modal styling)
const TerminalBlock = ({
  content,
  loading = false,
  maxHeight = 420,
  emptyText = '（无日志输出）',
}: {
  content: string
  loading?: boolean
  maxHeight?: number
  emptyText?: string
}) => (
  <div
    style={{
      maxHeight,
      overflow: 'auto',
      background: '#1e1e1e',
      color: '#d4d4d4',
      padding: 12,
      borderRadius: 6,
      fontSize: 12,
      fontFamily: "'Cascadia Code', 'Fira Code', 'Consolas', monospace",
      lineHeight: 1.6,
      whiteSpace: 'pre-wrap',
      wordBreak: 'break-all',
    }}
  >
    {loading ? (
      <span style={{ color: '#888' }}>加载中...</span>
    ) : content ? (
      content
    ) : (
      <span style={{ color: '#888' }}>{emptyText}</span>
    )}
  </div>
)

export default TerminalBlock

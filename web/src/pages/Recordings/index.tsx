import { useCallback, useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Button,
  Card,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Segmented,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import {
  VideoCameraOutlined,
  DownloadOutlined,
  PlayCircleOutlined,
  CloudUploadOutlined,
} from '@ant-design/icons'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import type { ColumnsType } from 'antd/es/table'
import { api } from '@/services/api'
import { formatBytes, formatDuration } from '@/utils/format'
import GuacPlayer from '@/components/GuacPlayer'
import type { TerminalRecording } from '@/types'
import { getApiErrorMessage } from '@/utils/apiError'
import { PermGuard } from '@/components/PermGuard'
import '@xterm/xterm/css/xterm.css'

// Session recording: persists the remote-control terminal output stream as asciinema v2 (recorded on the
// server side, see docs/guide/recording-design.md). List + lightweight replayer (schedules
// term.write by event time deltas) + download/delete. Only output is recorded, not input (input contains passwords).
// M2: config row (switch/retention/offsite target, D19 fills the M1 gap) + archive re-push button (D18).

const PROTOCOL_COLOR: Record<string, string> = {
  ssh: 'green',
  telnet: 'orange',
}

// asciinema v2 event: [relative seconds, type, data]
type CastEvent = [number, string, string]

interface CastFile {
  events: CastEvent[]
  totalSeconds: number
}

const parseCast = (text: string): CastFile => {
  const events: CastEvent[] = []
  for (const line of text.split('\n')) {
    if (!line.trim()) continue
    try {
      const parsed = JSON.parse(line)
      if (Array.isArray(parsed) && parsed.length >= 3 && typeof parsed[0] === 'number') {
        events.push([parsed[0], parsed[1], String(parsed[2])])
      }
    } catch {
      // Skip corrupted lines other than the header line (truncated tail events)
    }
  }
  const totalSeconds = events.length ? events[events.length - 1][0] : 0
  return { events, totalSeconds }
}

// Replayer props: recording metadata + open state
interface PlayerProps {
  recording: TerminalRecording | null
  onClose: () => void
}

// GuacPlaybackModal lightweight .guac playback: Guacamole.SessionRecording handles parsing and
// playback (todo.md M3 D5); this Modal only fetches the binary content + mounts GuacPlayer
const GuacPlaybackModal = ({ recording, onClose }: PlayerProps) => {
  const [blob, setBlob] = useState<Blob | null>(null)

  useEffect(() => {
    if (!recording) return
    let cancelled = false
    void api
      .getRecordingBlob(recording.sessionId)
      .then((b) => {
        if (!cancelled) setBlob(b)
      })
      .catch((err) => {
        if (!cancelled) message.error(getApiErrorMessage(err, '加载录制内容失败'))
      })
    return () => {
      cancelled = true
    }
  }, [recording])

  return (
    <Modal
      title={`会话录制回放（Guacamole）· ${recording?.host ?? ''}`}
      open={!!recording}
      onCancel={onClose}
      footer={null}
      width={1080}
    >
      {blob ? (
        <GuacPlayer blob={blob} />
      ) : (
        <div style={{ color: '#888', padding: 24 }}>加载录制内容…</div>
      )}
    </Modal>
  )
}

// PlaybackModal lightweight cast playback: writes xterm event by event with time deltas; a speed change restarts playback
const PlaybackModal = ({ recording, onClose }: PlayerProps) => {
  const termDivRef = useRef<HTMLDivElement>(null)
  const termRef = useRef<Terminal | null>(null)
  const timersRef = useRef<number[]>([])
  // Play generation: incremented on every play (including speed changes). An old-generation timer callback
  // skips on generation mismatch, avoiding a slow play clearing faster timers and stopping at the wrong speed (W2).
  const playGenRef = useRef(0)
  const [speed, setSpeed] = useState(1)
  const [loading, setLoading] = useState(false)
  const [progress, setProgress] = useState(0)
  const [totalSeconds, setTotalSeconds] = useState(0)

  const clearTimers = () => {
    timersRef.current.forEach((t) => window.clearTimeout(t))
    timersRef.current = []
  }

  const play = useCallback(
    async (rec: TerminalRecording, playSpeed: number) => {
      const gen = ++playGenRef.current
      setLoading(true)
      let cast: CastFile
      try {
        cast = parseCast(await api.getRecordingCast(rec.sessionId))
      } catch (err) {
        message.error(getApiErrorMessage(err, '加载录制内容失败'))
        setLoading(false)
        return
      }
      // The speed was switched while awaiting cast (generation incremented): a late cast from the old
      // generation must not clear the new generation's scheduled timers (root cause of the W2 wrong-speed stop).
      if (gen !== playGenRef.current) {
        setLoading(false)
        return
      }
      const term = termRef.current
      if (!term) {
        setLoading(false)
        return
      }
      term.reset()
      clearTimers()
      setTotalSeconds(cast.totalSeconds)
      setProgress(0)
      const total = cast.totalSeconds
      for (const ev of cast.events) {
        const [dt, , data] = ev
        const at = (dt * 1000) / playSpeed
        const timer = window.setTimeout(() => {
          // Speed was switched: this timer belongs to the old generation, skip (W2).
          if (gen !== playGenRef.current) {
            return
          }
          term.write(data)
          setProgress(total > 0 ? dt : 0)
        }, at)
        timersRef.current.push(timer)
      }
      setLoading(false)
    },
    [],
  )

  useEffect(() => {
    if (!recording || !termDivRef.current) return
    const term = new Terminal({
      convertEol: false,
      cursorBlink: false,
      disableStdin: true,
      scrollback: 10000,
      theme: { background: '#1e1e1e' },
    })
    const fit = new FitAddon()
    term.loadAddon(fit)
    term.open(termDivRef.current)
    fit.fit()
    termRef.current = term
    return () => {
      clearTimers()
      term.dispose()
      termRef.current = null
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [recording?.sessionId])

  useEffect(() => {
    if (recording && termRef.current) {
      void play(recording, speed)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [recording?.sessionId, speed])

  return (
    <Modal
      title={
        recording
          ? `回放：${recording.username}@${recording.host}（${recording.protocol}）`
          : '回放'
      }
      open={!!recording}
      onCancel={() => {
        clearTimers()
        onClose()
      }}
      footer={null}
      width={860}
      destroyOnHidden
    >
      <Space wrap style={{ marginBottom: 8 }}>
        <Segmented
          value={speed}
          onChange={(v) => setSpeed(v as number)}
          options={[
            { label: '1x', value: 1 },
            { label: '2x', value: 2 },
            { label: '4x', value: 4 },
            { label: '8x', value: 8 },
          ]}
        />
        <Typography.Text type="secondary">
          {loading ? '加载中…' : `进度 ${formatDuration(progress * 1000)} / ${formatDuration(totalSeconds * 1000)}`}
        </Typography.Text>
      </Space>
      <div
        ref={termDivRef}
        style={{ background: '#1e1e1e', padding: 8, borderRadius: 6, minHeight: 420 }}
      />
    </Modal>
  )
}

// Same pattern as the backend serverBackupRemoteDestRe: remote:path, the remote name does not start with -
const remoteDestPattern = /^[A-Za-z0-9][A-Za-z0-9._-]*:[^\s]+$/

// Recordings session recording list page
const Recordings = () => {
  const queryClient = useQueryClient()
  const [playing, setPlaying] = useState<TerminalRecording | null>(null)
  const [enabledInput, setEnabledInput] = useState<boolean | null>(null)
  const [retentionInput, setRetentionInput] = useState<number | null>(null)
  const [remoteDest, setRemoteDest] = useState<string | null>(null)
  const [savingCfg, setSavingCfg] = useState(false)
  const [syncingRemote, setSyncingRemote] = useState<string | null>(null)

  const { data: recordings = [], isLoading } = useQuery({
    queryKey: ['recordings'],
    queryFn: () => api.getRecordings(),
  })

  const { data: cfg } = useQuery({
    queryKey: ['recordings-config'],
    queryFn: () => api.getRecordingsConfig(),
  })

  // Edit state: derived from the server config when unchanged
  const effEnabled = enabledInput ?? (cfg?.enabled ?? true)
  const effRetention = retentionInput ?? (cfg?.retention_days ?? 7)
  const effRemoteDest = remoteDest ?? (cfg?.remote_dest || '')
  const rcloneReady = cfg?.rclone_available !== false

  const invalidateCfg = () =>
    queryClient.invalidateQueries({ queryKey: ['recordings-config'] })

  const saveConfig = async () => {
    const dest = effRemoteDest.trim()
    if (dest && !remoteDestPattern.test(dest)) {
      message.error('异地目标需为 remote:path 形态（如 gdrive:recordings）')
      return
    }
    setSavingCfg(true)
    try {
      await api.putRecordingsConfig({
        enabled: effEnabled,
        retention_days: effRetention,
        remote_dest: dest,
      })
      setEnabledInput(null)
      setRetentionInput(null)
      setRemoteDest(null)
      await invalidateCfg()
      message.success('录制配置已保存')
    } catch (err) {
      message.error(getApiErrorMessage(err, '保存失败'))
    } finally {
      setSavingCfg(false)
    }
  }

  const syncRemote = async (rec: TerminalRecording) => {
    setSyncingRemote(rec.sessionId)
    try {
      await api.syncRecordingRemote(rec.sessionId)
      message.success('已推送到异地')
    } catch (err) {
      message.error(getApiErrorMessage(err, '推送失败'))
    } finally {
      setSyncingRemote(null)
    }
  }

  const handleDelete = async (rec: TerminalRecording) => {
    try {
      await api.deleteRecording(rec.sessionId)
      message.success('已删除')
      await queryClient.invalidateQueries({ queryKey: ['recordings'] })
    } catch (err) {
      message.error(getApiErrorMessage(err, '删除失败'))
    }
  }

  const handleDownload = async (rec: TerminalRecording) => {
    try {
      const blob = await api.downloadRecording(rec.sessionId)
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `${rec.sessionId}${rec.format === 'guac' ? '.guac' : '.cast'}`
      a.click()
      URL.revokeObjectURL(url)
    } catch (err) {
      message.error(getApiErrorMessage(err, '下载失败'))
    }
  }

  const columns: ColumnsType<TerminalRecording> = [
    { title: '时间', dataIndex: 'startedAt', width: 170, render: (v: string) => new Date(v).toLocaleString() },
    { title: '用户', dataIndex: 'username', width: 100 },
    { title: '主机', dataIndex: 'host', ellipsis: true, render: (_, r) => `${r.host}:${r.port}` },
    {
      title: '协议',
      dataIndex: 'protocol',
      width: 90,
      render: (p: string) => <Tag color={PROTOCOL_COLOR[p] ?? 'default'}>{p}</Tag>,
    },
    {
      title: '格式',
      dataIndex: 'format',
      width: 80,
      render: (f?: string) =>
        f === 'guac' ? <Tag color="purple">guac</Tag> : <Tag>cast</Tag>,
    },
    {
      title: '时长',
      dataIndex: 'durationMs',
      width: 100,
      render: (v: number) => (v ? formatDuration(v) : <Tag color="processing">进行中</Tag>),
    },
    { title: '大小', dataIndex: 'bytes', width: 90, render: (v: number) => (v ? formatBytes(v) : '-') },
    {
      title: '操作',
      width: effRemoteDest ? 250 : 200,
      render: (_, rec) => (
        <Space>
          <Button
            size="small"
            icon={<PlayCircleOutlined />}
            disabled={!rec.durationMs}
            onClick={() => setPlaying(rec)}
          >
            回放
          </Button>
          <Button size="small" icon={<DownloadOutlined />} onClick={() => void handleDownload(rec)} />
          <PermGuard perm="recordings:write">
            {effRemoteDest && (
              <Tooltip title={`补推到 ${effRemoteDest}`}>
                <Button
                  size="small"
                  icon={<CloudUploadOutlined />}
                  loading={syncingRemote === rec.sessionId}
                  onClick={() => void syncRemote(rec)}
                />
              </Tooltip>
            )}
            <Popconfirm title="删除该录制？" onConfirm={() => void handleDelete(rec)}>
              <Button size="small" danger>
                删除
              </Button>
            </Popconfirm>
          </PermGuard>
        </Space>
      ),
    },
  ]

  return (
    <Card
      title={
        <Space>
          <VideoCameraOutlined />
          会话录制
        </Space>
      }
    >
      <Space wrap style={{ marginBottom: 16 }} align="center">
        <Typography.Text>录制</Typography.Text>
        <Switch checked={effEnabled} onChange={(v) => setEnabledInput(v)} />
        <Typography.Text>保留</Typography.Text>
        <InputNumber
          min={0}
          max={cfg?.max_retention_days ?? 365}
          value={effRetention}
          onChange={(v) => setRetentionInput(v ?? 7)}
          addonAfter="天"
          style={{ width: 110 }}
        />
        <Typography.Text type="secondary">（0 = 永久）</Typography.Text>
        <Typography.Text>异地目标</Typography.Text>
        <Tooltip title="rclone remote:path（如 gdrive:recordings）；录制结束后自动推送，凭据取 server 主机 rclone.conf，留空 = 不推送">
          <Input
            value={effRemoteDest}
            onChange={(e) => setRemoteDest(e.target.value)}
            placeholder="gdrive:recordings"
            style={{ width: 200 }}
            allowClear
            status={effRemoteDest.trim() && !remoteDestPattern.test(effRemoteDest.trim()) ? 'error' : undefined}
          />
        </Tooltip>
        {effRemoteDest.trim() && !rcloneReady && (
          <Typography.Text type="warning" style={{ fontSize: 12 }}>
            server 主机未检测到 rclone，推送将失败
          </Typography.Text>
        )}
        <Button size="small" loading={savingCfg} onClick={() => void saveConfig()}>
          保存
        </Button>
      </Space>
      <Table<TerminalRecording>
        rowKey="sessionId"
        columns={columns}
        dataSource={recordings}
        loading={isLoading}
        size="small"
        pagination={{ pageSize: 20, showSizeChanger: false }}
        locale={{ emptyText: '暂无录制（开启终端远控后自动录制输出流）' }}
      />
      <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 8 }}>
        录制终端输出流（asciinema v2 格式，可用 asciinema play 离线回放）；
        出于安全不录制键盘输入（含密码）。默认保留 7 天，过期自动清理。
      </Typography.Text>
      {playing && playing.format !== 'guac' && (
        <PlaybackModal recording={playing} onClose={() => setPlaying(null)} />
      )}
      {playing && playing.format === 'guac' && (
        <GuacPlaybackModal recording={playing} onClose={() => setPlaying(null)} />
      )}
    </Card>
  )
}

export default Recordings

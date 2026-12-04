import { useEffect, useRef, useState } from 'react'
import axios from 'axios'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Button,
  Collapse,
  Drawer,
  Empty,
  Input,
  Modal,
  Popconfirm,
  Select,
  Space,
  Table,
  Tabs,
  Tag,
  Timeline,
  Typography,
  Upload,
  message,
} from 'antd'
import type { RcFile } from 'antd/es/upload'
import {
  CloudDownloadOutlined,
  DeleteOutlined,
  EyeOutlined,
  PlayCircleOutlined,
  PoweroffOutlined,
  ReloadOutlined,
  SaveOutlined,
  SearchOutlined,
  UploadOutlined,
} from '@ant-design/icons'
import type { ColumnsType } from 'antd/es/table'
import { api } from '@/services/api'
import type { StackPort, StackService, StackView } from '@/types'
import { PermGuard } from '@/components/PermGuard'
import TerminalBlock from './TerminalBlock'
import {
  extractApiError,
  formatTimestamp,
  readComposeFile,
  serviceStateColor,
  serviceStatusColor,
  tailOptions,
  taskActionLabel,
} from './shared'

// Monospace font (same as the compose editor and logs)
const MONO_FONT = "'Cascadia Code', 'Fira Code', 'Consolas', monospace"

// Service table column definitions
const serviceColumns = (
  onLogs: (service: string) => void,
): ColumnsType<StackService> => [
  {
    title: '服务名',
    dataIndex: 'name',
    key: 'name',
    ellipsis: true,
  },
  {
    title: '镜像',
    dataIndex: 'image',
    key: 'image',
    ellipsis: true,
  },
  {
    title: '状态',
    dataIndex: 'state',
    key: 'state',
    width: 110,
    render: (state: string) => <Tag color={serviceStateColor[state] || 'default'}>{state}</Tag>,
  },
  {
    // Published ports (hostPort→containerPort/proto); unpublished ports do not enter the list.
    // The server-side sync logic only accepts tcp rows; the display here faithfully presents all protocols
    title: '端口',
    dataIndex: 'ports',
    key: 'ports',
    ellipsis: true,
    render: (ports: StackPort[] | undefined) => {
      if (!ports || ports.length === 0) return '-'
      return ports.map((p) => `${p.hostPort}→${p.containerPort}/${p.proto}`).join(', ')
    },
  },
  {
    title: '详情',
    dataIndex: 'status',
    key: 'status',
    ellipsis: true,
    render: (status: string) => status || '-',
  },
  {
    title: '操作',
    key: 'actions',
    width: 90,
    render: (_, record) => (
      <Button type="link" size="small" icon={<EyeOutlined />} onClick={() => onLogs(record.name)}>
        日志
      </Button>
    ),
  },
]

// Stack detail drawer: services, compose.yml, and deploy logs, three tabs
// Note: when switching Stacks, the parent remounts this component via a key to reset internal state
const StackDetail = ({
  open,
  stack,
  onClose,
}: {
  open: boolean
  stack: StackView | null
  onClose: () => void
}) => {
  const queryClient = useQueryClient()

  const [activeKey, setActiveKey] = useState('services')
  // The async task currently being watched (up / down / delete), set only in mutation callbacks
  const [taskMeta, setTaskMeta] = useState<{ taskId: string; action: string } | null>(null)
  // Tasks already handled (id:status), preventing the effect from re-triggering notifications
  const handledTaskRef = useRef('')
  // Whether the failed-task log modal has been manually closed by the user
  const [failLogDismissed, setFailLogDismissed] = useState(false)
  // Deploy log live stream (P2 ②): during a task run, open follow instead of 2s polling;
  // fall back to polling when follow cannot be opened (old agent / rate-limited)
  const [liveLog, setLiveLog] = useState('')
  const [followFailed, setFollowFailed] = useState(false)
  const followAbortRef = useRef<AbortController | null>(null)
  // Generic dark terminal modal content (YAML validation error output etc., set only in event callbacks)
  const [terminal, setTerminal] = useState<{ title: string; content: string } | null>(null)

  // compose.yml / .env edit drafts (null = not edited, show server content)
  const [composeDraft, setComposeDraft] = useState<string | null>(null)
  const [envDraft, setEnvDraft] = useState<string | null>(null)

  // Deploy log query conditions (take effect after clicking "query", null = not queried)
  const [logService, setLogService] = useState<string | undefined>(undefined)
  const [logTail, setLogTail] = useState(200)
  const [logQuery, setLogQuery] = useState<{ service?: string; tail: number } | null>(null)

  const agentId = stack?.agentId ?? ''
  const stackName = stack?.name ?? ''

  // When the task changes (new taskId), reset live stream state: clear logs, retry follow
  // (render-time derived reset, the official pattern; avoids set-state-in-effect)
  const [prevTaskId, setPrevTaskId] = useState('')
  if ((taskMeta?.taskId ?? '') !== prevTaskId) {
    setPrevTaskId(taskMeta?.taskId ?? '')
    setLiveLog('')
    setFollowFailed(false)
  }

  // Service list (detail endpoint)
  const {
    data: detail,
    isFetching: detailLoading,
    refetch: refetchDetail,
  } = useQuery({
    queryKey: ['stacks', 'detail', agentId, stackName],
    queryFn: () => api.getStackDetail(agentId, stackName),
    enabled: open && !!stack?.online && !!agentId && !!stackName,
  })

  // Async task polling: every 2 seconds while running, stops after finish or error
  const taskQuery = useQuery({
    queryKey: ['stacks', 'task', agentId, taskMeta?.taskId],
    queryFn: () => api.getStackTask(agentId, taskMeta!.taskId),
    enabled: open && !!agentId && !!taskMeta,
    refetchInterval: (query) => {
      if (query.state.error) return false
      const t = query.state.data
      if (t && t.status !== 'running') return false
      // While running, logs go through the follow stream (P2 ②); only fall back to 2s polling when follow fails
      return followFailed ? 2000 : false
    },
  })
  const taskData = taskQuery.data
  const refetchTask = taskQuery.refetch

  // Whether the task is still executing (derived from query data; treated as finished on error)
  const taskPending =
    !!taskMeta && !taskQuery.isError && (!taskData || taskData.status === 'running')

  // During a task run, open the log follow stream: incremental frames appended to liveLog; after eof (task terminal state)
  // fetch the final state once (full log for the failure modal; the completion notice reuses the existing effect).
  // Fall back to polling when the follow request fails (old agent does not know the new RPC / rate-limited)
  useEffect(() => {
    if (!open || !agentId || !taskMeta || !taskPending || followFailed) return
    const abort = new AbortController()
    followAbortRef.current = abort
    ;(async () => {
      try {
        const resp = await api.followStackTask(agentId, taskMeta.taskId, abort.signal)
        if (!resp.ok) throw new Error(`HTTP ${resp.status}`)
        const reader = resp.body?.getReader()
        if (!reader) throw new Error('当前浏览器不支持流式响应')
        const decoder = new TextDecoder()
        let buf = ''
        for (;;) {
          const { done, value } = await reader.read()
          if (done) break
          buf += decoder.decode(value, { stream: true })
          const frames = buf.split('\n')
          buf = frames.pop() ?? ''
          for (const f of frames) {
            if (!f.trim()) continue
            let frame: { data?: string; eof?: boolean; reason?: string }
            try {
              frame = JSON.parse(f) as { data?: string; eof?: boolean; reason?: string }
            } catch {
              continue
            }
            if (frame.eof) {
              // Task terminal state: fetch the full task once (final status + full log); the notice goes through the existing effect
              setLiveLog('')
              void refetchTask()
              followAbortRef.current = null
              return
            }
            if (frame.data != null) setLiveLog((prev) => prev + frame.data)
          }
        }
        // Stream ended without an eof frame (abnormal disconnect): fetch the final state once
        setLiveLog('')
        void refetchTask()
        followAbortRef.current = null
      } catch (err) {
        if ((err as Error).name === 'AbortError') return // an active disconnect does not count as failure
        setFollowFailed(true)
        followAbortRef.current = null
      }
    })()
    return () => {
      abort.abort()
      followAbortRef.current = null
    }
  }, [open, agentId, taskMeta, taskPending, followFailed, refetchTask])

  // compose.yml / .env contents (loaded when entering the tab)
  const { data: composeData, isFetching: composeLoading } = useQuery({
    queryKey: ['stacks', 'compose', agentId, stackName],
    queryFn: () => api.getStackCompose(agentId, stackName),
    enabled: open && activeKey === 'compose' && !!agentId && !!stackName,
  })

  // Editor display value: draft takes priority; when not edited, show server content
  const composeValue = composeDraft ?? composeData?.compose ?? ''
  const envValue = envDraft ?? composeData?.env ?? ''

  // Deploy logs
  const { data: logsData, isFetching: logsLoading, refetch: refetchLogs } = useQuery({
    queryKey: ['stacks', 'logs', agentId, stackName, logQuery],
    queryFn: () =>
      api.getStackLogs(agentId, stackName, { service: logQuery?.service, tail: logQuery?.tail }),
    enabled: open && activeKey === 'logs' && !!logQuery && !!agentId && !!stackName,
  })

  // Task query failed (e.g. task not found): notify once, no retry (polling already stopped by refetchInterval)
  useEffect(() => {
    if (taskQuery.isError) {
      message.error(`查询任务状态失败: ${extractApiError(taskQuery.error)}`)
    }
  }, [taskQuery.isError, taskQuery.error])

  // Task finished: one-time result notification and refresh of services and list (only external-system side effects, no setState)
  useEffect(() => {
    if (!taskData || !taskMeta || taskData.status === 'running') return
    const handleKey = `${taskData.id}:${taskData.status}`
    if (handledTaskRef.current === handleKey) return
    handledTaskRef.current = handleKey

    const label = taskActionLabel[taskMeta.action] || taskMeta.action
    if (taskData.status === 'success') {
      message.success(`${label}任务执行成功`)
    } else {
      message.error(`${label}任务执行失败`)
    }
    void refetchDetail()
    void queryClient.invalidateQueries({ queryKey: ['stacks'] })
    // Auto-close the drawer after a delete task succeeds
    if (taskMeta.action === 'delete' && taskData.status === 'success') {
      onClose()
    }
  }, [taskData, taskMeta, refetchDetail, queryClient, onClose])

  // Failed-task log modal: fully derived from query data; once closed it will not pop up again automatically
  const failedTaskLog = taskMeta && taskData?.status === 'failed' ? taskData.log : ''
  const failedTaskTitle = taskMeta
    ? `${taskActionLabel[taskMeta.action] || taskMeta.action}任务日志 — ${stackName}`
    : ''

  // Start / stop / restart / pull image
  const actionMutation = useMutation({
    mutationFn: ({ action }: { action: 'up' | 'down' | 'restart' | 'pull' }) =>
      api.stackAction(agentId, stackName, action),
    onSuccess: (res, vars) => {
      message.info(`${taskActionLabel[vars.action]}任务已下发，正在执行...`)
      setFailLogDismissed(false)
      setTaskMeta({ taskId: res.taskId, action: vars.action })
    },
    onError: (err) => {
      if (axios.isAxiosError(err) && err.response?.status === 409) {
        message.warning('该 Stack 已有任务在执行，请稍后再试')
        return
      }
      message.error(`操作失败: ${extractApiError(err)}`)
    },
  })

  // Save compose.yml / .env
  const saveMutation = useMutation({
    mutationFn: (data: { compose: string; env?: string }) =>
      api.saveStackCompose(agentId, stackName, data),
    onSuccess: (res) => {
      message.success(res.created ? 'Stack 创建成功' : '保存成功')
      // Return to the state showing server content, and refresh the list and services
      setComposeDraft(null)
      setEnvDraft(null)
      void queryClient.invalidateQueries({ queryKey: ['stacks'] })
    },
    onError: (err) => {
      if (axios.isAxiosError(err) && err.response?.status === 502) {
        // YAML validation failed: show the error output of docker compose config (possibly multi-line)
        message.error('YAML 校验失败，请检查 compose.yml 内容')
        setTerminal({
          title: 'YAML 校验失败 — docker compose config 错误输出',
          content: extractApiError(err),
        })
        return
      }
      message.error(`保存失败: ${extractApiError(err)}`)
    },
  })

  // Delete Stack (async: down first, then delete the directory)
  const deleteMutation = useMutation({
    mutationFn: () => api.deleteStack(agentId, stackName),
    onSuccess: (res) => {
      message.info('删除任务已下发，正在执行...')
      setFailLogDismissed(false)
      setTaskMeta({ taskId: res.taskId, action: 'delete' })
    },
    onError: (err) => {
      if (axios.isAxiosError(err) && err.response?.status === 409) {
        message.warning('该 Stack 已有任务在执行，请稍后再试')
        return
      }
      message.error(`删除失败: ${extractApiError(err)}`)
    },
  })

  const handleSaveCompose = () => {
    if (!composeValue.trim()) {
      message.warning('compose.yml 内容不能为空')
      return
    }
    saveMutation.mutate({ compose: composeValue, env: envValue })
  }

  // Local upload of compose.yml: read the file text and replace the edit draft (returning false blocks antd's
  // Upload flow — the content still goes through the saveStackCompose API of the "save" button)
  const handleComposeUpload = (file: RcFile) => {
    readComposeFile(file)
      .then((text) => {
        setComposeDraft(text)
        message.success(`已载入 ${file.name}，保存后生效`)
      })
      .catch((err) => message.error(`读取失败: ${(err as Error).message}`))
    return false
  }

  // Jump from the service table to the deploy logs filtered by that service
  const openServiceLog = (service: string) => {
    setLogService(service)
    setActiveKey('logs')
    setLogQuery({ service, tail: logTail })
  }

  const running = detail?.running ?? stack?.running ?? 0
  const total = detail?.total ?? stack?.total ?? 0

  // Deployment history (M1.5): recorded on the server side, refreshed on entering the tab or after a task finishes
  const { data: historyData, isFetching: historyLoading, refetch: refetchHistory } = useQuery({
    queryKey: ['stacks', 'history', agentId, stackName],
    queryFn: () => api.getStackHistory(agentId, stackName),
    enabled: open && !!agentId && !!stackName && activeKey === 'history',
  })
  useEffect(() => {
    if (activeKey === 'history') void refetchHistory()
  }, [activeKey, taskData?.status, refetchHistory])

  const historyItems = (historyData?.deployments ?? []).map((d) => {
    const label = taskActionLabel[d.action] || d.action
    const dot =
      d.status === 'success'
        ? 'green'
        : d.status === 'failed'
          ? 'red'
          : 'blue'
    const duration =
      d.finishedAt > 0 ? `${d.finishedAt - d.startedAt}s` : '进行中'
    return {
      color: dot,
      children: (
        <Space size={8} wrap>
          <Tag color={dot === 'blue' ? 'processing' : dot}>{label}</Tag>
          <Typography.Text style={{ fontSize: 12 }}>{formatTimestamp(d.startedAt)}</Typography.Text>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            {d.status === 'success' ? '成功' : d.status === 'failed' ? '失败' : '执行中'} · {duration}
          </Typography.Text>
        </Space>
      ),
    }
  })

  const serviceOptions = (detail?.services ?? stack?.services ?? []).map((s) => ({
    value: s.name,
    label: s.name,
  }))

  const tabItems = [
    {
      key: 'services',
      label: '服务',
      children: (
        <>
          <Space style={{ marginBottom: 16 }} wrap>
            <PermGuard perm="stack:write">
              <Button
                type="primary"
                icon={<PlayCircleOutlined />}
                disabled={taskPending}
                loading={actionMutation.isPending && actionMutation.variables?.action === 'up'}
                onClick={() => actionMutation.mutate({ action: 'up' })}
              >
                启动
              </Button>
              <Button
                icon={<PoweroffOutlined />}
                disabled={taskPending}
                loading={actionMutation.isPending && actionMutation.variables?.action === 'down'}
                onClick={() => actionMutation.mutate({ action: 'down' })}
              >
                停止
              </Button>
              <Button
                icon={<ReloadOutlined />}
                disabled={taskPending || running === 0}
                loading={actionMutation.isPending && actionMutation.variables?.action === 'restart'}
                onClick={() => actionMutation.mutate({ action: 'restart' })}
              >
                重启
              </Button>
              <Button
                icon={<CloudDownloadOutlined />}
                disabled={taskPending}
                loading={actionMutation.isPending && actionMutation.variables?.action === 'pull'}
                onClick={() => actionMutation.mutate({ action: 'pull' })}
              >
                拉取镜像
              </Button>
            </PermGuard>
            <Button
              icon={<ReloadOutlined />}
              loading={detailLoading}
              onClick={() => void refetchDetail()}
            >
              刷新
            </Button>
            {total > 0 && (
              <Tag color={serviceStatusColor(running, total)}>
                {running}/{total} 运行中
              </Tag>
            )}
            {taskPending && <Tag color="processing">任务执行中...</Tag>}
          </Space>
          <Table
            columns={serviceColumns(openServiceLog)}
            dataSource={detail?.services ?? []}
            rowKey="name"
            loading={detailLoading || taskPending}
            pagination={false}
            size="middle"
          />
        </>
      ),
    },
    {
      key: 'compose',
      label: 'compose.yml',
      children: (
        <Space direction="vertical" style={{ width: '100%' }} size={12}>
          <Space style={{ justifyContent: 'space-between', width: '100%' }} wrap>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              文件：{composeData?.composeFile || '-'}
              {composeData?.modifiedAt ? ` · 修改于 ${formatTimestamp(composeData.modifiedAt)}` : ''}
            </Typography.Text>
            <PermGuard perm="stack:write">
              <Space>
                <Upload accept=".yml,.yaml" showUploadList={false} beforeUpload={handleComposeUpload}>
                  <Button icon={<UploadOutlined />}>上传文件</Button>
                </Upload>
                <Button
                  type="primary"
                  icon={<SaveOutlined />}
                  loading={saveMutation.isPending}
                  onClick={handleSaveCompose}
                >
                  保存
                </Button>
              </Space>
            </PermGuard>
          </Space>
          <Input.TextArea
            value={composeValue}
            onChange={(e) => setComposeDraft(e.target.value)}
            placeholder={composeLoading ? '正在加载...' : '输入 compose.yml 内容'}
            rows={16}
            styles={{
              textarea: {
                background: '#1e1e1e',
                color: '#d4d4d4',
                fontFamily: MONO_FONT,
                fontSize: 12,
              },
            }}
          />
          <Collapse
            ghost
            items={[
              {
                key: 'env',
                label: '.env 环境变量',
                extra: (
                  <Typography.Text type="warning" style={{ fontSize: 12 }}>
                    敏感信息，保存后不会出现在审计日志
                  </Typography.Text>
                ),
                children: (
                  <Input.TextArea
                    value={envValue}
                    onChange={(e) => setEnvDraft(e.target.value)}
                    placeholder="KEY=value（每行一条）"
                    rows={6}
                    styles={{
                      textarea: {
                        background: '#1e1e1e',
                        color: '#d4d4d4',
                        fontFamily: MONO_FONT,
                        fontSize: 12,
                      },
                    }}
                  />
                ),
              },
            ]}
          />
        </Space>
      ),
    },
    {
      key: 'logs',
      label: '部署日志',
      children: (
        <Space direction="vertical" style={{ width: '100%' }} size={12}>
          <Space wrap>
            <Select
              style={{ width: 200 }}
              placeholder="全部服务"
              allowClear
              value={logService}
              onChange={setLogService}
              options={serviceOptions}
            />
            <Select style={{ width: 110 }} value={logTail} onChange={setLogTail} options={tailOptions} />
            <Button
              type="primary"
              icon={<SearchOutlined />}
              onClick={() => setLogQuery({ service: logService, tail: logTail })}
            >
              查询
            </Button>
            <Button
              icon={<ReloadOutlined />}
              loading={logsLoading}
              onClick={() => void refetchLogs()}
              disabled={!logQuery}
            >
              刷新
            </Button>
          </Space>
          <TerminalBlock content={logsData?.logs ?? ''} loading={logsLoading} maxHeight={520} />
        </Space>
      ),
    },
    {
      key: 'history',
      label: '历史',
      children: historyItems.length > 0 ? (
        <Timeline items={historyItems} />
      ) : (
        <Empty
          description={
            historyLoading ? '正在加载部署历史...' : '暂无部署记录，启动或停止 Stack 后这里会显示时间线'
          }
        />
      ),
    },
  ]

  return (
    <Drawer
      title={
        <Space size={8} wrap>
          <span>Stack 详情 — {stackName}</span>
          <Tag color={stack?.online ? 'success' : 'default'}>{stack?.online ? '在线' : '离线'}</Tag>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            Agent：{stack?.agentName}
          </Typography.Text>
        </Space>
      }
      open={open}
      onClose={onClose}
      width={840}
      destroyOnHidden
      footer={
        <div style={{ display: 'flex', justifyContent: 'space-between' }}>
          <PermGuard perm="stack:write">
            <Popconfirm
              title="删除 Stack"
              description={`确定要删除「${stackName}」吗？将停止并移除全部服务，且删除 Stack 目录，不可恢复。`}
              okText="删除"
              okButtonProps={{ danger: true }}
              cancelText="取消"
              onConfirm={() => deleteMutation.mutate()}
              disabled={taskPending}
            >
              <Button danger icon={<DeleteOutlined />} disabled={taskPending}>
                删除 Stack
              </Button>
            </Popconfirm>
          </PermGuard>
          <Button onClick={onClose}>关闭</Button>
        </div>
      }
    >
      {/* Task running: live deploy log (follow stream; shows the polling snapshot when follow fails) */}
      {taskPending && (
        <Collapse
          size="small"
          style={{ marginBottom: 12 }}
          defaultActiveKey={['livelog']}
          items={[
            {
              key: 'livelog',
              label: (
                <Space size={8}>
                  <span>部署日志（实时）</span>
                  {followFailed && <Tag>轮询中</Tag>}
                </Space>
              ),
              children: (
                <TerminalBlock
                  content={liveLog || taskData?.log || ''}
                  loading={!followFailed && !liveLog && !taskData?.log}
                  maxHeight={260}
                />
              ),
            },
          ]}
        />
      )}

      <Tabs activeKey={activeKey} onChange={setActiveKey} items={tabItems} />

      {/* Failed-task log modal (dark terminal style) */}
      <Modal
        title={failedTaskTitle}
        open={!!failedTaskLog && !failLogDismissed}
        onCancel={() => setFailLogDismissed(true)}
        footer={null}
        width={900}
        style={{ top: 50 }}
      >
        <TerminalBlock content={failedTaskLog} maxHeight={480} />
      </Modal>

      {/* Dark terminal modal: YAML validation error output etc. */}
      <Modal
        title={terminal?.title}
        open={!!terminal}
        onCancel={() => setTerminal(null)}
        footer={null}
        width={900}
        style={{ top: 50 }}
      >
        <TerminalBlock content={terminal?.content ?? ''} maxHeight={480} />
      </Modal>
    </Drawer>
  )
}

export default StackDetail

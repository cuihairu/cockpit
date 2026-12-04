import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Alert, Badge, Button, Card, Descriptions, Drawer, Empty, Input, Modal, Popconfirm, Select, Space, Spin, Table, Tag, Tooltip, Typography, message } from 'antd'
import { FileOutlined, FileTextOutlined, PoweroffOutlined, ReloadOutlined, SyncOutlined } from '@ant-design/icons'
import type { ColumnsType } from 'antd/es/table'
import { api } from '@/services/api'
import type { ServiceActionName, ServiceUnit, ServiceUnitFile } from '@/types'
import { getApiErrorMessage } from '@/utils/apiError'
import { usePerm } from '@/hooks/usePerm'
import LogsPanel from '@/workbench/LogsPanel'
import HealthPanel from './HealthPanel'
import ProbePanel from './ProbePanel'

// Service management (see docs/guide/service-design.md): unified observation + action ops for the
// systemd / Windows SCM dual backends (capability type=service, distinguished by metadata.backend).
// Source of truth is agent-side, the server purely forwards without persistence; actions are whitelist-validated and audit-logged.

// systemctl verb Chinese labels and semantic hints
const ACTION_LABELS: Record<ServiceActionName, string> = {
  start: '启动',
  stop: '停止',
  restart: '重启',
  reload: '重载',
  enable: '设自启',
  disable: '停自启',
  mask: '屏蔽',
  unmask: '解屏蔽',
}

// activeState → badge style
const ACTIVE_META: Record<string, { status: 'success' | 'processing' | 'error' | 'default' | 'warning'; label: string }> = {
  active: { status: 'success', label: 'active' },
  activating: { status: 'processing', label: 'activating' },
  failed: { status: 'error', label: 'failed' },
  inactive: { status: 'default', label: 'inactive' },
  deactivating: { status: 'warning', label: 'deactivating' },
}

// systemState → badge style (running green / degraded orange / others default)
const SYSTEM_META: Record<string, { status: 'success' | 'error' | 'default' | 'warning'; label: string }> = {
  running: { status: 'success', label: 'running' },
  degraded: { status: 'warning', label: 'degraded：有 unit 处于 failed 状态' },
  maintenance: { status: 'warning', label: 'maintenance' },
  stopping: { status: 'error', label: 'stopping' },
  offline: { status: 'default', label: 'offline' },
  unknown: { status: 'default', label: 'unknown' },
}

const Services = () => {
  // Service ops are all writes (start/stop/mask etc.); journal logs are reads, kept when write permission is absent
  const canWrite = usePerm('services:write')
  const queryClient = useQueryClient()
  const [selectedAgent, setSelectedAgent] = useState<string>()
  const [search, setSearch] = useState('')
  const [actingUnit, setActingUnit] = useState<string>()
  const [actionError, setActionError] = useState<{ unit: string; msg: string }>()
  // journal log drawer: unit whose logs are currently viewed (D11)
  const [logUnit, setLogUnit] = useState<string>()
  // unit file editing (D13)
  const [editUnit, setEditUnit] = useState<string>()
  const [unitFile, setUnitFile] = useState<ServiceUnitFile>()
  const [editContent, setEditContent] = useState('')
  const [fileLoading, setFileLoading] = useState(false)
  const [saving, setSaving] = useState(false)

  const { data: agents } = useQuery({ queryKey: ['agents'], queryFn: () => api.getAgents() })

  // Only agents with a service capability (systemd / Windows SCM / macOS launchd)
  // are selectable; backend decides backend-specific handling — only systemd has
  // reload and the global system-state concept (D9.6/D10.5)
  const agentOptions = useMemo(
    () =>
      (agents ?? []).map((a) => {
        const cap = (a.capabilities ?? []).find((c) => c.type === 'service')
        return {
          value: a.id,
          disabled: !cap || a.status === 'offline',
          label: `${a.hostname || a.id}${
            a.status === 'offline' ? '（离线）' : !cap ? '（未检测到服务管理）' : ''
          }`,
          // The capability fact is independent of the backend fallback value: backend's ?? 'systemd'
          // is only for backend type dispatch, not proof of capability; guards must rely on hasService
          hasService: !!cap,
          backend: (cap?.metadata?.backend as string | undefined) ?? 'systemd',
        }
      }),
    [agents],
  )
  const selectedBackend = agentOptions.find((o) => o.value === selectedAgent)?.backend
  // Whether the selected agent truly has the service capability (report T4): agentOptions already
  // marks agents without a service capability as disabled, but selectedAgent may retain
  // a no-capability value (direct page link / switch), where the backend 404 would flood the console.
  // Guard by capability: with no capability no query is issued — the empty-state UI fallback still shows.
  const selectedHasService = agentOptions.some(
    (o) => o.value === selectedAgent && o.hasService,
  )
  // The backend kind check (systemd/windows-scm/launchd) only applies to those that truly have the
  // service capability: with a retained no-capability value, backend is derived by the `?? 'systemd'`
  // fallback as always systemd; without syncing the hasService guard, systemd-specific UI (reload/
  // health panel/unit editing) would be wrongly rendered and a getAgentHealth query triggered
  // (report T4'). Hence isSystemd/isWindows must each further AND selectedHasService.
  const isSystemd = selectedHasService && selectedBackend === 'systemd'
  const isWindows = selectedHasService && selectedBackend === 'windows-scm'
  const serviceEnabled = !!selectedAgent && selectedHasService

  const statusKey = ['service-status', selectedAgent]
  const listKey = ['service-list', selectedAgent]

  const { data: status } = useQuery({
    queryKey: statusKey,
    queryFn: () => api.getServiceStatus(selectedAgent!),
    enabled: serviceEnabled,
  })
  const { data: listData, isLoading } = useQuery({
    queryKey: listKey,
    queryFn: () => api.getAgentServices(selectedAgent!),
    enabled: serviceEnabled,
    refetchInterval: 30_000,
  })

  const refresh = () => {
    queryClient.invalidateQueries({ queryKey: ['service-list', selectedAgent] })
    queryClient.invalidateQueries({ queryKey: ['service-status', selectedAgent] })
  }

  const actionMut = useMutation({
    mutationFn: ({ unit, action }: { unit: string; action: ServiceActionName }) =>
      api.serviceAction(selectedAgent!, unit, action),
    onSuccess: (_res, { unit, action }) => {
      setActionError(undefined)
      message.success(`${unit} ${ACTION_LABELS[action]}成功`)
      refresh()
    },
    onError: (err, { unit }) => {
      setActionError({ unit, msg: getApiErrorMessage(err, '操作失败') })
    },
    onSettled: (_res, _err, { unit }) => {
      if (actingUnit === unit) setActingUnit(undefined)
    },
  })

  const runAction = (unit: string, action: ServiceActionName) => {
    if (!selectedAgent) return
    setActingUnit(unit)
    actionMut.mutate({ unit, action })
  }

  // systemctl daemon-reload: refresh manager config (D12, run after unit file changes)
  const [reloading, setReloading] = useState(false)
  const daemonReload = async () => {
    if (!selectedAgent) return
    setReloading(true)
    try {
      await api.serviceDaemonReload(selectedAgent)
      message.success('systemd 配置已重新加载')
      refresh()
    } catch (err) {
      message.error(getApiErrorMessage(err, '重载配置失败'))
    } finally {
      setReloading(false)
    }
  }

  // unit file read/write (D13): shows the effective full text of systemctl cat; saving follows the
  // systemctl edit --full semantics (package-managed file copied to the /etc override slot) + auto daemon-reload
  const openUnitFile = async (name: string) => {
    if (!selectedAgent) return
    setEditUnit(name)
    setUnitFile(undefined)
    setFileLoading(true)
    try {
      const res = await api.getServiceUnitFile(selectedAgent, name)
      setUnitFile(res)
      setEditContent(res.content)
    } catch (err) {
      message.error(getApiErrorMessage(err, '读取 unit 文件失败'))
      setEditUnit(undefined)
    } finally {
      setFileLoading(false)
    }
  }
  const saveUnitFile = async () => {
    if (!selectedAgent || !editUnit) return
    setSaving(true)
    try {
      const res = await api.saveServiceUnitFile(selectedAgent, editUnit, editContent)
      message.success(`${editUnit} 已保存（${res.path}），配置已重载`)
      refresh()
      setEditUnit(undefined)
    } catch (err) {
      message.error(getApiErrorMessage(err, '保存失败'))
    } finally {
      setSaving(false)
    }
  }

  const columns: ColumnsType<ServiceUnit> = [
    {
      title: '服务',
      dataIndex: 'name',
      key: 'name',
      width: 280,
      render: (v: string, r) => (
        <Space size={8}>
          <Typography.Text code style={{ fontSize: 12 }}>
            {v.replace(/\.service$/, '')}
          </Typography.Text>
          {r.description && (
            <Typography.Text type="secondary" style={{ fontSize: 12 }} ellipsis={{ tooltip: r.description }}>
              {r.description}
            </Typography.Text>
          )}
        </Space>
      ),
    },
    {
      title: '状态',
      dataIndex: 'activeState',
      key: 'activeState',
      width: 140,
      render: (v: string, r) => {
        const meta = ACTIVE_META[v] ?? { status: 'default' as const, label: v }
        const badge = <Badge status={meta.status} text={`${meta.label}${r.subState ? ` (${r.subState})` : ''}`} />
        return v === 'failed' ? (
          <Tooltip title={`unit 处于失败状态，查看 journal 日志定位原因`}>{badge}</Tooltip>
        ) : (
          badge
        )
      },
    },
    {
      title: '自启',
      dataIndex: 'unitFileState',
      key: 'unitFileState',
      width: 110,
      render: (v: string) => {
        if (v === 'enabled') return <Tag color="green">自启</Tag>
        if (v === 'disabled') return <Tag>手动</Tag>
        if (v === 'static')
          return (
            <Tooltip title="static：被其他 unit 依赖或无 [Install] 段，不能也不需要单独设自启">
              <Tag color="blue">静态</Tag>
            </Tooltip>
          )
        if (v === 'alias') return <Tag color="blue">别名</Tag>
        if (v === 'linked') return <Tag color="blue">链接</Tag>
        if (v === 'masked') return <Tag color="red">屏蔽</Tag>
        return <Tag>{v || '—'}</Tag>
      },
    },
    {
      title: '操作',
      key: 'actions',
      width: 300,
      render: (_, r) => {
        const acting = actingUnit === r.name
        // Action visibility by current state: active → stop/restart/reload; inactive → start
        // (a masked service would always fail to start, so start is hidden and unmask shown instead); enabled ↔ disabled
        // → enable-at-boot toggle; mask/unmask are systemd-specific (mask is a hard ban, D3)
        const canToggleEnable = r.unitFileState === 'enabled' || r.unitFileState === 'disabled'
        const masked = r.unitFileState === 'masked'
        return (
          <Space size={4}>
            {canWrite &&
              (r.activeState === 'active' ? (
                <>
                  <Tooltip title="停止服务">
                    <Button
                      size="small"
                      type="text"
                      danger
                      icon={<PoweroffOutlined />}
                      loading={acting}
                      onClick={() => runAction(r.name, 'stop')}
                    />
                  </Tooltip>
                  <Button size="small" type="text" loading={acting} onClick={() => runAction(r.name, 'restart')}>
                    重启
                  </Button>
                  {/* launchd/SCM have no reload semantics (only the systemd backend supports it) */}
                  {isSystemd && (
                    <Button size="small" type="text" loading={acting} onClick={() => runAction(r.name, 'reload')}>
                      重载
                    </Button>
                  )}
                </>
              ) : (
                !masked && (
                  <Button
                    size="small"
                    type="text"
                    icon={<PoweroffOutlined />}
                    loading={acting}
                    onClick={() => runAction(r.name, 'start')}
                  >
                    启动
                  </Button>
                )
              ))}
            {canWrite &&
              isSystemd &&
              (masked ? (
                <Tooltip title="masked：unit 已链接到 /dev/null 彻底禁止启动，解除后才能再操作">
                  <Button size="small" type="text" loading={acting} onClick={() => runAction(r.name, 'unmask')}>
                    解屏蔽
                  </Button>
                </Tooltip>
              ) : (
                <Tooltip title="屏蔽：链接到 /dev/null 彻底禁止启动（比停自启更强），不影响正在运行的服务">
                  <Button size="small" type="text" danger loading={acting} onClick={() => runAction(r.name, 'mask')}>
                    屏蔽
                  </Button>
                </Tooltip>
              ))}
            {canWrite &&
              canToggleEnable &&
              (r.unitFileState === 'enabled' ? (
                <Button size="small" type="text" loading={acting} onClick={() => runAction(r.name, 'disable')}>
                  停自启
                </Button>
              ) : (
                <Button size="small" type="text" loading={acting} onClick={() => runAction(r.name, 'enable')}>
                  设自启
                </Button>
              ))}
            {/* journal log drawer (D11, only the systemd backend has journalctl) */}
            {isSystemd && (
              <Tooltip title="journal 日志">
                <Button
                  size="small"
                  type="text"
                  icon={<FileTextOutlined />}
                  onClick={() => setLogUnit(r.name)}
                />
              </Tooltip>
            )}
            {/* unit file editing (D13, systemd backend only) */}
            {canWrite && isSystemd && (
              <Tooltip title="编辑 unit 文件">
                <Button
                  size="small"
                  type="text"
                  icon={<FileOutlined />}
                  onClick={() => void openUnitFile(r.name)}
                />
              </Tooltip>
            )}
          </Space>
        )
      },
    },
  ]

  const services = listData?.services ?? []
  const filtered = search.trim()
    ? services.filter(
        (s) =>
          s.name.toLowerCase().includes(search.trim().toLowerCase()) ||
          s.description.toLowerCase().includes(search.trim().toLowerCase()),
      )
    : services
  // Active services on top: active → others → failed first as a hint
  const sorted = [...filtered].sort((a, b) => {
    const rank = (u: ServiceUnit) => (u.activeState === 'failed' ? 0 : u.activeState === 'active' ? 1 : 2)
    return rank(a) - rank(b) || a.name.localeCompare(b.name)
  })

  const sysMeta = status ? (SYSTEM_META[status.systemState] ?? { status: 'default' as const, label: status.systemState }) : null

  return (
    <div style={{ padding: 24 }}>
      <Card
        title="服务管理"
        extra={
          <Space wrap>
            <Input.Search
              allowClear
              placeholder="搜索服务名或描述"
              style={{ width: 220 }}
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
            <Select
              style={{ minWidth: 260 }}
              options={agentOptions}
              value={selectedAgent}
              onChange={(v) => {
                setSelectedAgent(v)
                setActionError(undefined)
              }}
              placeholder="选择主机"
              showSearch
              optionFilterProp="label"
            />
            {canWrite && isSystemd && selectedAgent && (
              <Popconfirm
                title="重新加载 systemd 配置"
                description="unit 文件有变更（手编/装卸包）后执行；不影响正在运行的服务"
                okText="重载"
                onConfirm={() => void daemonReload()}
              >
                <Button icon={<SyncOutlined />} loading={reloading}>
                  重载配置
                </Button>
              </Popconfirm>
            )}
            <Button icon={<ReloadOutlined />} disabled={!selectedAgent} onClick={refresh} />
          </Space>
        }
      >
        {!selectedAgent ? (
          <Empty
            description="选择一台主机管理服务"
            image={Empty.PRESENTED_IMAGE_SIMPLE}
          >
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              仅列出检测到服务管理 capability 的主机：Linux 需 systemd（systemctl + /run/systemd/system），Windows 由 SCM 内置支持
            </Typography.Text>
          </Empty>
        ) : (
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            {status && sysMeta && (
              <Descriptions
                size="small"
                column={{ xs: 1, sm: 4 }}
                items={[
                  // launchd/SCM have no global state concept; this item is hidden for non-systemd hosts
                  ...(isSystemd
                    ? [
                        {
                          key: 'state',
                          label: '系统状态',
                          children: <Badge status={sysMeta.status} text={sysMeta.label} />,
                        },
                      ]
                    : []),
                  { key: 'total', label: '服务总数', children: status.total },
                  { key: 'active', label: '运行中', children: status.active },
                  {
                    key: 'failed',
                    label: '失败',
                    children: status.failed > 0 ? <Typography.Text type="danger">{status.failed}</Typography.Text> : 0,
                  },
                ]}
              />
            )}
            <Alert
              type="info"
              showIcon
              style={{ marginBottom: 0 }}
              message={
                !selectedHasService
                  ? '未检测到服务管理能力：仅列出检测到 service capability 的主机，请重新选择。'
                  : isWindows
                    ? '所有启停/自启操作直接作用于 Windows 服务控制管理器并记入审计日志；不支持重载操作。'
                    : isSystemd
                      ? '所有启停/自启操作直接作用于 systemd 并记入审计日志；failed 服务失败状态会在系统状态中体现（degraded）。'
                      : '所有启停/自启操作直接作用于 launchd 并记入审计日志；停止为卸载服务（plist 保留，可再次启动），不支持重载操作。'
              }
            />
            {actionError && (
              <Alert
                type="error"
                showIcon
                closable
                message={`${actionError.unit} 操作失败`}
                description={<pre style={{ margin: 0, whiteSpace: 'pre-wrap', fontSize: 12 }}>{actionError.msg}</pre>}
                onClose={() => setActionError(undefined)}
              />
            )}
            <Table<ServiceUnit>
              rowKey="name"
              size="small"
              columns={columns}
              dataSource={sorted}
              loading={isLoading}
              scroll={{ x: 'max-content' }}
              pagination={{ pageSize: 20, showSizeChanger: false, showTotal: (n) => `共 ${n} 个服务` }}
              locale={{ emptyText: search ? '无匹配服务' : '未发现服务' }}
            />
            {/* Service health probes and self-healing (service-health-design.md policy layer; the
                panel ships its own 30s polling and offline gray state, switching with the selected
                host. v1 probe/self-heal boundary is Linux+systemd (D11); non-systemd backends do not render it */}
            {isSystemd && <HealthPanel agentId={selectedAgent} />}
          </Space>
        )}
      </Card>
      {/* Target liveness-probe panel (service detection agent B6): a global view of probe agents,
          presented separately from service self-healing (HealthPanel above) — two probe semantics coexist without mixing */}
      <ProbePanel />
      {/* unit file editing (D13): monospace editor showing the effective systemctl cat full text */}
      <Modal
        title={`编辑 unit 文件：${editUnit ?? ''}`}
        open={!!editUnit}
        onCancel={() => setEditUnit(undefined)}
        width={720}
        footer={[
          <Button key="cancel" onClick={() => setEditUnit(undefined)}>
            取消
          </Button>,
          <Button key="save" type="primary" loading={saving} disabled={fileLoading} onClick={() => void saveUnitFile()}>
            保存并重载
          </Button>,
        ]}
      >
        {fileLoading ? (
          <div style={{ textAlign: 'center', padding: 48 }}>
            <Spin />
          </div>
        ) : (
          unitFile && (
            <Space direction="vertical" style={{ width: '100%' }} size={8}>
              <Typography.Text code style={{ fontSize: 12 }}>
                {unitFile.fragmentPath}
              </Typography.Text>
              <Typography.Text type="warning" style={{ fontSize: 12 }}>
                包管文件保存时自动复制到 /etc/systemd/system 覆盖位（升级不丢）；保存后自动执行 daemon-reload
              </Typography.Text>
              <Input.TextArea
                value={editContent}
                onChange={(e) => setEditContent(e.target.value)}
                rows={18}
                style={{ fontFamily: 'SFMono-Regular, Consolas, monospace', fontSize: 12 }}
              />
            </Space>
          )
        )}
      </Modal>
      {/* journal log drawer (D11): embeds the same LogsPanel as Workbench, locked to the current unit as source */}
      {logUnit && selectedAgent && (
        <Drawer
          title={`日志：${logUnit}`}
          width="min(760px, 96vw)"
          open
          onClose={() => setLogUnit(undefined)}
        >
          <LogsPanel agentId={selectedAgent} initialSource={logUnit} />
        </Drawer>
      )}
    </div>
  )
}

export default Services

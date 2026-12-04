import {
  DeleteOutlined,
  EditOutlined,
  PlayCircleOutlined,
  PoweroffOutlined,
  CloudServerOutlined,
} from '@ant-design/icons'
import { Button, Space, Tag, Tooltip } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { ProbeHeartbeatCell } from '@/components/HeartbeatBar/ProbeHeartbeatCell'
import type { Certificate, ComputeInstance, Domain, Gateway, Service, Storage } from '@/types'

// Compute instance column definitions
export const computeColumns: ColumnsType<ComputeInstance> = [
  {
    title: '名称',
    dataIndex: 'name',
    key: 'name',
    sorter: (a, b) => a.name.localeCompare(b.name),
  },
  {
    title: '类型',
    dataIndex: 'type',
    key: 'type',
    width: 100,
    render: (type: string) => {
      const colorMap: Record<string, string> = {
        vm: 'blue',
        container: 'green',
        baremetal: 'orange',
      }
      return <Tag color={colorMap[type]}>{type.toUpperCase()}</Tag>
    },
  },
  {
    title: 'Agent',
    dataIndex: 'agentId',
    key: 'agentId',
    width: 120,
    ellipsis: true,
  },
  {
    title: '位置',
    key: 'location',
    width: 150,
    render: (_, record) => `${record.region || '-'}/${record.zone || '-'}`,
  },
  {
    title: '状态',
    dataIndex: 'status',
    key: 'status',
    width: 100,
    render: (status: string) => {
      const colorMap: Record<string, string> = {
        running: 'success',
        stopped: 'default',
        error: 'error',
      }
      return <Tag color={colorMap[status]}>{status}</Tag>
    },
  },
  {
    title: '配置',
    key: 'config',
    width: 180,
    render: (_, record) => {
      const cpu = record.cpuCores || 0
      const mem = record.memoryMb || 0
      const disk = record.diskGb || 0
      if (!cpu && !mem && !disk) return <span style={{ color: '#94a3b8' }}>—</span>
      return (
        <Space direction="vertical" size={0}>
          {cpu > 0 && <span>{cpu} 核</span>}
          {mem > 0 && <span>{mem >= 1024 ? `${(mem / 1024).toFixed(0)} GB` : `${mem} MB`}</span>}
          {disk > 0 && <span>{disk} GB</span>}
        </Space>
      )
    },
  },
  {
    title: 'IP',
    dataIndex: 'ipv4',
    key: 'ipv4',
    width: 140,
    render: (ip: string) => ip || '-',
  },
  {
    title: '操作',
    key: 'actions',
    width: 140,
    render: (_, record) => (
      <Space>
        {record.type === 'vm' || record.type === 'container' ? (
          <Tooltip title="暂未实现">
            <Button
              type="text"
              icon={record.status === 'running' ? <PoweroffOutlined /> : <PlayCircleOutlined />}
              size="small"
              disabled
            />
          </Tooltip>
        ) : (
          <Tooltip title="暂未实现">
            <Button type="text" icon={<CloudServerOutlined />} size="small" disabled />
          </Tooltip>
        )}
      </Space>
    ),
  },
]

// Common resource row actions (not implemented yet, disabled)
const commonActions = (
  <Space>
    <Tooltip title="暂未实现">
      <Button type="text" icon={<EditOutlined />} size="small" disabled />
    </Tooltip>
    <Tooltip title="暂未实现">
      <Button type="text" danger icon={<DeleteOutlined />} size="small" disabled />
    </Tooltip>
  </Space>
)

// Domain column definitions
export const domainColumns: ColumnsType<Domain> = [
  {
    title: '域名',
    dataIndex: 'domain',
    key: 'domain',
    render: (domain: string) => (
      <a href={`https://${domain}`} target="_blank" rel="noreferrer">
        {domain}
      </a>
    ),
  },
  {
    title: '状态',
    dataIndex: 'status',
    key: 'status',
    width: 100,
    render: (status: string) => {
      const colorMap: Record<string, string> = {
        active: 'success',
        expired: 'error',
        pending: 'warning',
      }
      return <Tag color={colorMap[status]}>{status}</Tag>
    },
  },
  { title: 'Provider', dataIndex: 'provider', key: 'provider', width: 120 },
  {
    title: '自动续费',
    dataIndex: 'autoRenew',
    key: 'autoRenew',
    width: 100,
    render: (autoRenew: boolean) => (
      <Tag color={autoRenew ? 'success' : 'default'}>{autoRenew ? '是' : '否'}</Tag>
    ),
  },
  {
    title: '过期时间',
    dataIndex: 'expiresAt',
    key: 'expiresAt',
    width: 120,
    render: (date: string) => (date ? new Date(date).toLocaleDateString() : '-'),
  },
  {
    title: '最近状态',
    key: 'heartbeat',
    width: 240,
    render: (_: unknown, record: Domain) => (
      <ProbeHeartbeatCell resourceType="domain" resourceId={record.id} />
    ),
  },
  { title: '操作', key: 'actions', width: 120, render: () => commonActions },
]

// Certificate column definitions
export const certificateColumns: ColumnsType<Certificate> = [
  { title: '域名', dataIndex: 'domain', key: 'domain' },
  {
    title: '状态',
    dataIndex: 'status',
    key: 'status',
    width: 100,
    render: (status: string) => {
      const colorMap: Record<string, string> = {
        valid: 'success',
        expiring: 'warning',
        expired: 'error',
      }
      return <Tag color={colorMap[status]}>{status}</Tag>
    },
  },
  { title: '签发者', dataIndex: 'issuer', key: 'issuer', width: 150 },
  {
    title: '过期时间',
    dataIndex: 'expiresAt',
    key: 'expiresAt',
    width: 120,
    render: (date: string) => (date ? new Date(date).toLocaleDateString() : '-'),
  },
  {
    title: '自动续费',
    dataIndex: 'autoRenew',
    key: 'autoRenew',
    width: 100,
    render: (autoRenew: boolean) => (
      <Tag color={autoRenew ? 'success' : 'default'}>{autoRenew ? '是' : '否'}</Tag>
    ),
  },
  {
    title: '最近状态',
    key: 'heartbeat',
    width: 240,
    render: (_: unknown, record: Certificate) => (
      <ProbeHeartbeatCell resourceType="certificate" resourceId={record.id} />
    ),
  },
  { title: '操作', key: 'actions', width: 120, render: () => commonActions },
]

// Service column definitions
export const serviceColumns: ColumnsType<Service> = [
  { title: '名称', dataIndex: 'name', key: 'name' },
  { title: '类型', dataIndex: 'type', key: 'type', width: 100 },
  {
    title: 'URL',
    dataIndex: 'url',
    key: 'url',
    ellipsis: true,
    render: (url: string) =>
      url ? (
        <a href={url} target="_blank" rel="noreferrer">
          {url}
        </a>
      ) : (
        '-'
      ),
  },
  {
    title: '状态',
    dataIndex: 'status',
    key: 'status',
    width: 100,
    render: (status: string) => {
      const colorMap: Record<string, string> = {
        up: 'success',
        down: 'error',
        degraded: 'warning',
      }
      return <Tag color={colorMap[status]}>{status}</Tag>
    },
  },
  {
    title: '响应时间',
    dataIndex: 'responseTimeMs',
    key: 'responseTimeMs',
    width: 100,
    render: (ms: number) => (ms ? `${ms}ms` : '-'),
  },
  {
    title: '最近状态',
    key: 'heartbeat',
    width: 240,
    render: (_: unknown, record: Service) => (
      <ProbeHeartbeatCell resourceType="service" resourceId={record.id} />
    ),
  },
  { title: '操作', key: 'actions', width: 120, render: () => commonActions },
]

// Gateway column definitions
export const gatewayColumns: ColumnsType<Gateway> = [
  { title: '名称', dataIndex: 'name', key: 'name' },
  { title: '类型', dataIndex: 'type', key: 'type', width: 120 },
  {
    title: 'Agent',
    dataIndex: 'agentId',
    key: 'agentId',
    width: 120,
    ellipsis: true,
  },
  {
    title: '地址',
    dataIndex: 'ipv4',
    key: 'ipv4',
    width: 140,
    render: (ip: string) => ip || '-',
  },
  {
    title: '上游',
    dataIndex: 'upstream',
    key: 'upstream',
    width: 140,
    render: (upstream: string) => upstream || '-',
  },
  {
    title: '状态',
    dataIndex: 'status',
    key: 'status',
    width: 100,
    render: (status: string) => {
      const colorMap: Record<string, string> = {
        online: 'success',
        offline: 'default',
        error: 'error',
      }
      return status ? <Tag color={colorMap[status]}>{status}</Tag> : '-'
    },
  },
  { title: '操作', key: 'actions', width: 120, render: () => commonActions },
]

// Storage column definitions
export const storageColumns: ColumnsType<Storage> = [
  { title: '名称', dataIndex: 'name', key: 'name' },
  { title: '类型', dataIndex: 'type', key: 'type', width: 120 },
  {
    title: 'Agent',
    dataIndex: 'agentId',
    key: 'agentId',
    width: 120,
    ellipsis: true,
  },
  {
    title: '路径',
    dataIndex: 'path',
    key: 'path',
    ellipsis: true,
    render: (path: string) => path || '-',
  },
  {
    title: '容量',
    key: 'capacity',
    width: 180,
    render: (_, record) => {
      const total = Number(record.totalGb || 0)
      const used = Number(record.usedGb || 0)
      if (!total && !used) {
        return '-'
      }
      return `${used || 0} / ${total || 0} GB`
    },
  },
  {
    title: '状态',
    dataIndex: 'status',
    key: 'status',
    width: 100,
    render: (status: string) => {
      const colorMap: Record<string, string> = {
        online: 'success',
        offline: 'default',
        error: 'error',
      }
      return status ? <Tag color={colorMap[status]}>{status}</Tag> : '-'
    },
  },
  { title: '操作', key: 'actions', width: 120, render: () => commonActions },
]

import { useState } from 'react'
import { Button, Card, Space, Tabs, Table, Tooltip } from 'antd'
import { PlusOutlined, ReloadOutlined } from '@ant-design/icons'
import type { ColumnsType } from 'antd/es/table'
import { useSettingsContext } from '@/contexts/useSettingsContext'
import { useResources } from './useResources'
import {
  certificateColumns,
  computeColumns,
  domainColumns,
  gatewayColumns,
  serviceColumns,
  storageColumns,
} from './columns'

const PAGE_SIZE = 20

const Resources = () => {
  const { settings } = useSettingsContext()
  const [activeTab, setActiveTab] = useState('compute')
  const { loading, computeInstances, domains, certificates, services, gateways, storages, fetchAll } =
    useResources()

  // Build resource tables uniformly, eliminating duplicated JSX (DRY)
  const buildTable = <T extends { id: string }>(
    columns: ColumnsType<T>,
    dataSource: T[],
  ) => (
    <Table
      columns={columns}
      dataSource={dataSource}
      rowKey="id"
      loading={loading}
      pagination={{ pageSize: PAGE_SIZE }}
    />
  )

  const tabItems = [
    {
      key: 'compute',
      label: `计算实例 (${computeInstances.length})`,
      children: buildTable(computeColumns, computeInstances),
    },
    {
      key: 'domains',
      label: `域名 (${domains.length})`,
      children: buildTable(domainColumns, domains),
    },
    {
      key: 'certificates',
      label: `证书 (${certificates.length})`,
      children: buildTable(certificateColumns, certificates),
    },
    {
      key: 'services',
      label: `服务 (${services.length})`,
      children: buildTable(serviceColumns, services),
    },
    {
      key: 'gateways',
      label: `网关 (${gateways.length})`,
      children: buildTable(gatewayColumns, gateways),
    },
    {
      key: 'storages',
      label: `存储 (${storages.length})`,
      children: buildTable(storageColumns, storages),
    },
  ]
  const visibleTabItems = settings.showResourceCount
    ? tabItems
    : tabItems.map((item) => ({
        ...item,
        label: item.label.replace(/\s*\(\d+\)$/, ''),
      }))

  return (
    <div className="page-container">
      <Card
        title="资源管理"
        extra={
          <Space>
            <Button icon={<ReloadOutlined />} onClick={fetchAll} loading={loading}>
              刷新
            </Button>
            <Tooltip title="请通过 inventory.yaml 管理资源">
              <Button type="primary" icon={<PlusOutlined />} disabled>
                添加资源
              </Button>
            </Tooltip>
          </Space>
        }
      >
        <Tabs activeKey={activeKeyFallback(activeTab, visibleTabItems)} onChange={setActiveTab} items={visibleTabItems} />
      </Card>
    </div>
  )
}

// Fallback for an invalid tab key (defense when items change); exported only so it is unit testable
export const activeKeyFallback = (activeKey: string, items: Array<{ key: string }>) => {
  if (items.some((item) => item.key === activeKey)) {
    return activeKey
  }
  return items[0]?.key || activeKey
}

export default Resources

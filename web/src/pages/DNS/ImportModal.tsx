import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Alert, Button, Modal, Space, Tag, Typography, Upload, message } from 'antd'
import { UploadOutlined } from '@ant-design/icons'
import type { UploadProps } from 'antd'
import { api } from '@/services/api'
import type { DNSImportResult, DNSRecordInput } from '@/types'
import { getApiErrorMessage } from '@/utils/apiError'

// Batch import modal (dns-design M4): read the .json locally (beforeUpload
// returns false so no upload starts, compose upload precedent) → parse preview →
// confirm import → created/updated/skipped/failed summary; invalidate on success.
// Import only adds/updates, never deletes (no replace mode, M4 not-doing list).

// Structural subset: avoid depending on jsdom File.text() support (same trick as readComposeFile)
interface ImportFileLike {
  name: string
  size: number
  text: () => Promise<string>
}

const IMPORT_MAX_BYTES = 1024 * 1024 // 1MB (server caps at 500 records; 1MB is far beyond)

// Parse the import file: must be a {records:[...]} shape (export files work
// as-is, other fields ignored); null means malformed (caller shows the error)
export const parseImportFile = async (file: ImportFileLike): Promise<DNSRecordInput[]> => {
  if (!/\.json$/i.test(file.name)) {
    throw new Error('仅支持 .json 文件')
  }
  if (file.size > IMPORT_MAX_BYTES) {
    throw new Error('文件超过 1MB 上限')
  }
  const text = await file.text()
  if (!text.trim()) {
    throw new Error('文件内容为空')
  }
  let parsed: unknown
  try {
    parsed = JSON.parse(text)
  } catch {
    throw new Error('不是合法的 JSON 文件')
  }
  const records = (parsed as { records?: unknown }).records
  if (!Array.isArray(records)) {
    throw new Error('文件缺少 records 数组（应使用「导出」产物或同构 JSON）')
  }
  return records.filter((r): r is DNSRecordInput => !!r && typeof r === 'object')
}

interface ImportModalProps {
  zoneId: string
  zoneName?: string
  open: boolean
  onClose: () => void
}

const ImportModal = ({ zoneId, zoneName, open, onClose }: ImportModalProps) => {
  const [records, setRecords] = useState<DNSRecordInput[] | null>(null)
  const [fileName, setFileName] = useState('')
  const [result, setResult] = useState<DNSImportResult | null>(null)
  const queryClient = useQueryClient()

  const reset = () => {
    setRecords(null)
    setFileName('')
    setResult(null)
  }

  const beforeUpload: UploadProps['beforeUpload'] = (file) => {
    setResult(null)
    parseImportFile(file as unknown as ImportFileLike)
      .then((rs) => {
        if (rs.length === 0) {
          setRecords(null)
          message.error('records 数组为空')
          return
        }
        setRecords(rs)
        setFileName(file.name)
      })
      .catch((err: Error) => {
        setRecords(null)
        message.error(err.message)
      })
    return false // local read only, no upload
  }

  const importMutation = useMutation({
    mutationFn: () => api.importDNSRecords(zoneId, records as DNSRecordInput[]),
    onSuccess: (res) => {
      setResult(res)
      queryClient.invalidateQueries({ queryKey: ['dns-records', zoneId] })
    },
    // Callback must return void: the thenable returned by antd message is awaited
    // by react-query, stalling the mutation error-state rollback (button stuck loading)
    onError: (err) => {
      message.error(getApiErrorMessage(err, '导入失败'))
    },
  })

  return (
    <Modal
      title={`批量导入记录${zoneName ? ` · ${zoneName}` : ''}`}
      open={open}
      onCancel={() => {
        onClose()
        reset()
      }}
      destroyOnClose
      footer={[
        <Button key="cancel" onClick={() => { onClose(); reset() }}>
          关闭
        </Button>,
        <Button
          key="ok"
          type="primary"
          disabled={!records || importMutation.isPending}
          loading={importMutation.isPending}
          onClick={() => {
            if (result) {
              onClose()
              reset()
            } else {
              importMutation.mutate()
            }
          }}
        >
          {result ? '完成' : `导入 ${records ? records.length : 0} 条`}
        </Button>,
      ]}
    >
      {result ? (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          <Space wrap>
            共 {result.total} 条：
            <Tag color="green">新建 {result.created}</Tag>
            <Tag color="orange">更新 {result.updated}</Tag>
            <Tag>跳过 {result.skipped}</Tag>
            <Tag color={result.failed.length ? 'red' : 'default'}>失败 {result.failed.length}</Tag>
          </Space>
          {result.failed.length > 0 && (
            <div style={{ maxHeight: 240, overflow: 'auto' }}>
              {result.failed.map((f) => (
                <Typography.Text key={f.index} type="danger" code style={{ display: 'block' }}>
                  #{f.index} {f.name}: {f.error}
                </Typography.Text>
              ))}
            </div>
          )}
        </Space>
      ) : (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          <Upload accept=".json" showUploadList={false} beforeUpload={beforeUpload}>
            <Button icon={<UploadOutlined />}>选择 JSON 文件</Button>
          </Upload>
          {records && (
            <Alert
              type="info"
              showIcon
              message={`已解析 ${records.length} 条记录（${fileName}）`}
              description="匹配键为 名称+类型+内容：命中且无差异跳过、有差异更新、未命中新建；已有同名同内容不同 TTL/代理的记录会被更新。导入不删除任何现有记录。"
            />
          )}
        </Space>
      )}
    </Modal>
  )
}

export default ImportModal

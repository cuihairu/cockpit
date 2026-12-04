import { useMemo, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Card,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Select,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import {
  CloudUploadOutlined,
  DeleteOutlined,
  DownloadOutlined,
  EditOutlined,
  PlusOutlined,
  SendOutlined,
} from '@ant-design/icons'
import type { ColumnsType } from 'antd/es/table'
import { api } from '@/services/api'
import type { AcmeCertView, AcmeDnsStatus } from '@/types'
import { getApiErrorMessage } from '@/utils/apiError'
import { PermGuard } from '@/components/PermGuard'

// ACME automatic certificate issuance page (see docs/guide/acme-design.md D11/D13):
// DNS-01 challenge, provider dispatched by dns.provider (Cloudflare/DNSPod/Alibaba Cloud;
// credential detection is independent of the DNS management page), staging directory by
// default (dummy certs never hit production rate limits), auto-renew inspection re-signs near expiry.

const ACME_DNS_PROVIDER_LABEL: Record<AcmeDnsStatus['provider'], string> = {
  cloudflare: 'Cloudflare',
  dnspod: 'DNSPod',
  alidns: '阿里云 DNS',
}

// Per-provider credential setup guide (mirrors the server-side Ready copy, D13)
const ACME_DNS_GUIDE: Record<AcmeDnsStatus['provider'], ReactNode> = {
  cloudflare: (
    <>
      在 config.yaml 设置 <Typography.Text code>dns.cloudflare.api_token</Typography.Text>
      ，或用环境变量 <Typography.Text code>CLOUDFLARE_API_TOKEN</Typography.Text> 注入后重启
      server。需要 Zone.DNS 编辑权限。
    </>
  ),
  dnspod: (
    <>
      在 config.yaml 设置 <Typography.Text code>dns.dnspod.login_token</Typography.Text>
      （格式 <Typography.Text code>ID,Token</Typography.Text>），或用环境变量{' '}
      <Typography.Text code>DNSPOD_LOGIN_TOKEN</Typography.Text> 注入后重启 server。
    </>
  ),
  alidns: (
    <>
      在 config.yaml 设置 <Typography.Text code>dns.alidns.access_key</Typography.Text> 与{' '}
      <Typography.Text code>dns.alidns.secret_key</Typography.Text>，或用环境变量{' '}
      <Typography.Text code>ALIYUN_ACCESS_KEY</Typography.Text> /{' '}
      <Typography.Text code>ALIYUN_ACCESS_KEY_SECRET</Typography.Text> 注入后重启 server。
    </>
  ),
}

const STATUS_META: Record<AcmeCertView['status'], { label: string; badge: 'success' | 'error' | 'default' }> = {
  issued: { label: '已签发', badge: 'success' },
  failed: { label: '失败', badge: 'error' },
  pending: { label: '待签发', badge: 'default' },
}

interface AcmeDeployFormRow {
  agentId?: string
  certPath?: string
  keyPath?: string
}

interface AcmeFormValues {
  domains: string[]
  caDirectory: 'staging' | 'production'
  autoRenew: boolean
  renewBeforeDays: number
  deployTargets?: AcmeDeployFormRow[]
}

const formatUnix = (unix: number) => (unix ? new Date(unix * 1000).toLocaleString() : '—')

const daysLeft = (iso: string) => {
  if (!iso) return null
  return Math.floor((new Date(iso).getTime() - Date.now()) / 86400000)
}

const Acme = () => {
  const queryClient = useQueryClient()
  const [editing, setEditing] = useState<AcmeCertView | null>(null)
  const [modalOpen, setModalOpen] = useState(false)
  const [accountOpen, setAccountOpen] = useState(false)
  const [emailForm] = Form.useForm<{ email: string }>()
  const [form] = Form.useForm<AcmeFormValues>()
  const [scanEdit, setScanEdit] = useState<{ on?: boolean; minutes?: number } | null>(null)
  const [savingScan, setSavingScan] = useState(false)
  const [issuingId, setIssuingId] = useState<number | null>(null)
  const [deployingId, setDeployingId] = useState<number | null>(null)

  const { data: certs = [], isLoading } = useQuery({ queryKey: ['acme-certs'], queryFn: () => api.getAcmeCerts(), retry: false, meta: { silent: true } as never })
  const { data: scanCfg } = useQuery({ queryKey: ['acme-scan-config'], queryFn: () => api.getAcmeScanConfig(), retry: false, meta: { silent: true } as never })
  const { data: account } = useQuery({ queryKey: ['acme-account'], queryFn: () => api.getAcmeAccount(), retry: false, meta: { silent: true } as never })
  const { data: agents } = useQuery({ queryKey: ['agents'], queryFn: () => api.getAgents() })

  // Deploy target candidates: online agents; Nginx-bearing ones are annotated (main use: reverse-proxy site references)
  const deployAgentOptions = useMemo(
    () =>
      (agents ?? []).map((a) => {
        const hasNginx = (a.capabilities ?? []).some((c) => c.type === 'nginx-proxy')
        return {
          value: a.id,
          disabled: a.status === 'offline',
          label: `${a.hostname || a.id}${hasNginx ? '（Nginx）' : ''}${a.status === 'offline' ? '（离线）' : ''}`,
        }
      }),
    [agents],
  )

  const savedInterval = scanCfg?.scan_interval_seconds ?? 0
  const scanOn = scanEdit?.on ?? savedInterval > 0
  const scanMinutes = scanEdit?.minutes ?? (savedInterval > 0 ? Math.round(savedInterval / 60) : 60)

  const invalidate = () => queryClient.invalidateQueries({ queryKey: ['acme-certs'] })

  const saveScanConfig = async () => {
    const seconds = scanOn ? scanMinutes * 60 : 0
    if (scanOn && (scanMinutes < 5 || scanMinutes > 1440)) {
      message.warning('间隔需在 5～1440 分钟之间')
      return
    }
    setSavingScan(true)
    try {
      await api.putAcmeScanConfig(seconds)
      setScanEdit(null)
      await queryClient.invalidateQueries({ queryKey: ['acme-scan-config'] })
      message.success(scanOn ? '已开启自动续期' : '已关闭自动续期')
    } catch (err) {
      message.error(getApiErrorMessage(err, '保存失败'))
    } finally {
      setSavingScan(false)
    }
  }

  const issueMut = useMutation({
    mutationFn: (id: number) => api.issueAcmeCert(id),
    onSuccess: (res) => {
      void invalidate()
      message.success(`签发成功：${res.primaryDomain}，有效期至 ${new Date(res.expiresAt).toLocaleDateString()}`)
    },
    onError: (err) => message.error(getApiErrorMessage(err, '签发失败')),
  })

  const deleteMut = useMutation({
    mutationFn: (id: number) => api.deleteAcmeCert(id),
    onSuccess: () => {
      void invalidate()
      message.success('已删除（不影响 CA 侧已签发的证书）')
    },
    onError: (err) => message.error(getApiErrorMessage(err, '删除失败')),
  })

  // Manual immediate deploy (D14)
  const deployMut = useMutation({
    mutationFn: (id: number) => api.deployAcmeCert(id),
    onSuccess: (res) => {
      void invalidate()
      const ok = (res.deployTargets ?? []).filter((t) => !t.lastDeployError).length
      const total = (res.deployTargets ?? []).length
      if (ok === total) message.success(`已部署到 ${total} 个目标`)
      else message.warning(`部署完成：成功 ${ok} / 共 ${total}（失败目标见部署列红标）`)
    },
    onError: (err) => message.error(getApiErrorMessage(err, '部署失败')),
  })

  const download = async (cert: AcmeCertView, part: 'cert' | 'issuer' | 'key') => {
    try {
      const body = await api.downloadAcmeCert(cert.id, part)
      const blob = new Blob([body], { type: 'application/x-pem-file' })
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `${cert.primaryDomain}.${part === 'cert' ? 'crt' : part === 'issuer' ? 'issuer' : 'key'}.pem`
      a.click()
      URL.revokeObjectURL(url)
      if (part === 'key') message.info('私钥已下载（该操作已记入审计日志）')
    } catch (err) {
      message.error(getApiErrorMessage(err, '下载失败'))
    }
  }

  const openCreate = () => {
    setEditing(null)
    form.setFieldsValue({ domains: [], caDirectory: 'staging', autoRenew: true, renewBeforeDays: 30 })
    setModalOpen(true)
  }

  const openEdit = (cert: AcmeCertView) => {
    setEditing(cert)
    form.setFieldsValue({
      domains: cert.domains,
      caDirectory: cert.caDirectory,
      autoRenew: cert.autoRenew,
      renewBeforeDays: cert.renewBeforeDays,
      deployTargets: (cert.deployTargets ?? []).map((t) => ({ agentId: t.agentId, certPath: t.certPath, keyPath: t.keyPath })),
    })
    setModalOpen(true)
  }

  const submit = async () => {
    const values = await form.validateFields().catch(() => undefined)
    if (!values) return
    const domains = values.domains.map((d) => d.trim().toLowerCase()).filter(Boolean)
    if (domains.length === 0) {
      message.warning('请至少填写一个域名')
      return
    }
    // Row completeness is intercepted inline by the Form.List required rules (validateFields failure returns early);
    // here we only guard against duplicate targets on the same agent. After the required check all three fields exist, narrowing out the optionals
    const rows = (values.deployTargets ?? []) as { agentId: string; certPath: string; keyPath: string }[]
    if (new Set(rows.map((t) => t.agentId)).size !== rows.length) {
      message.warning('同一 agent 只能有一个部署目标')
      return
    }
    const input = {
      domains,
      caDirectory: values.caDirectory,
      autoRenew: values.autoRenew,
      renewBeforeDays: values.renewBeforeDays,
      deployTargets: rows,
    }
    try {
      if (editing) {
        await api.updateAcmeCert(editing.id, input)
        message.success('已保存（域名/CA 变更后需重新签发）')
      } else {
        await api.createAcmeCert(input)
        message.success('已创建，点「签发」获取证书')
      }
      setModalOpen(false)
      await invalidate()
    } catch (err) {
      message.error(getApiErrorMessage(err, '保存失败'))
    }
  }

  const saveEmail = async () => {
    // Same as submit: swallow the validation-failure rejection (otherwise it leaks as unhandled rejection)
    const values = await emailForm.validateFields().catch(() => undefined)
    if (!values) return
    const email = values.email
    try {
      await api.putAcmeAccount(email.trim())
      setAccountOpen(false)
      await queryClient.invalidateQueries({ queryKey: ['acme-account'] })
      message.success('已保存')
    } catch (err) {
      message.error(getApiErrorMessage(err, '保存失败'))
    }
  }

  const columns: ColumnsType<AcmeCertView> = [
    {
      title: '状态',
      dataIndex: 'status',
      width: 90,
      render: (v: AcmeCertView['status'], r) => {
        const meta = STATUS_META[v] ?? STATUS_META.pending
        const badge = <Badge status={meta.badge} text={meta.label} />
        return v === 'failed' && r.lastError ? <Tooltip title={r.lastError}>{badge}</Tooltip> : badge
      },
    },
    {
      title: '域名',
      dataIndex: 'primaryDomain',
      render: (v: string, r) => (
        <Space size={4} wrap>
          <Typography.Text code>{v}</Typography.Text>
          {r.domains.length > 1 && <Tag>共 {r.domains.length} 个（含泛域名）</Tag>}
        </Space>
      ),
    },
    {
      title: 'CA',
      dataIndex: 'caDirectory',
      width: 90,
      render: (v: AcmeCertView['caDirectory']) =>
        v === 'production' ? <Tag color="green">正式</Tag> : <Tooltip title="Let's Encrypt staging：测试用假证书，不触生产限频"><Tag color="orange">测试</Tag></Tooltip>,
    },
    {
      title: '部署',
      width: 140,
      render: (_, r: AcmeCertView) => {
        // D14 multi-target: after an agent is bound, issue/renew pushes automatically and nginx sites reference it by absolute path;
        // per-target status shows inline (red badge = last push failed)
        if (!r.deployTargets?.length) return <Typography.Text type="secondary">—</Typography.Text>
        return (
          <Space size={4} wrap>
            {r.deployTargets.map((t) =>
              t.lastDeployError ? (
                <Tooltip key={t.id} title={`部署失败（${formatUnix(t.lastDeployAt)}）：${t.lastDeployError}`}>
                  <Tag color="red">{t.agentId} 失败</Tag>
                </Tooltip>
              ) : (
                <Tooltip key={t.id} title={`${t.agentId}：${t.certPath}`}>
                  <Tag color="green">{t.lastDeployAt ? new Date(t.lastDeployAt * 1000).toLocaleDateString() : '待推送'}</Tag>
                </Tooltip>
              ),
            )}
          </Space>
        )
      },
    },
    {
      title: '到期',
      dataIndex: 'expiresAt',
      width: 200,
      render: (v: string) => {
        const left = daysLeft(v)
        if (left === null) return '—'
        const color = left < 15 ? '#cf1322' : left < 30 ? '#d46b08' : undefined
        return (
          <span>
            {new Date(v).toLocaleDateString()}{' '}
            <Typography.Text type={color ? undefined : 'secondary'} style={{ color, fontSize: 12 }}>
              （剩 {left} 天）
            </Typography.Text>
          </span>
        )
      },
    },
    {
      title: '自动续期',
      dataIndex: 'autoRenew',
      width: 90,
      render: (v: boolean, r) =>
        v ? (
          <Tooltip title={`临期 ${r.renewBeforeDays} 天时巡检自动重签`}>
            <Tag color="blue">开（{r.renewBeforeDays}天前）</Tag>
          </Tooltip>
        ) : (
          <Tag>关</Tag>
        ),
    },
    {
      title: '最后签发',
      dataIndex: 'lastRenewAt',
      width: 170,
      render: (v: number) => <span style={{ fontSize: 12 }}>{formatUnix(v)}</span>,
    },
    {
      title: '操作',
      key: 'actions',
      width: 200,
      render: (_, r) => (
        <Space size={4}>
          <PermGuard perm="acme:admin">
            <Tooltip title={r.status === 'issued' ? '重新签发' : '立即签发'}>
              <Button
                size="small"
                type="text"
                icon={<CloudUploadOutlined />}
                loading={issuingId === r.id}
                onClick={async () => {
                  setIssuingId(r.id)
                  try {
                    await issueMut.mutateAsync(r.id)
                  } finally {
                    setIssuingId(null)
                  }
                }}
              />
            </Tooltip>
          </PermGuard>
          {r.status === 'issued' && (
            <Space.Compact size="small">
              <Button size="small" type="text" icon={<DownloadOutlined />} onClick={() => void download(r, 'cert')}>
                证书
              </Button>
              <Button size="small" type="text" onClick={() => void download(r, 'key')}>
                私钥
              </Button>
            </Space.Compact>
          )}
          {(r.deployTargets?.length ?? 0) > 0 && r.status === 'issued' && (
            <PermGuard perm="acme:admin">
              <Tooltip title={`立即部署到 ${r.deployTargets.length} 个目标`}>
                <Button
                  size="small"
                  type="text"
                  icon={<SendOutlined />}
                  loading={deployingId === r.id}
                  onClick={async () => {
                    setDeployingId(r.id)
                    try {
                      await deployMut.mutateAsync(r.id)
                    } finally {
                      setDeployingId(null)
                    }
                  }}
                />
              </Tooltip>
            </PermGuard>
          )}
          <PermGuard perm="acme:write">
            <Button size="small" type="text" icon={<EditOutlined />} onClick={() => openEdit(r)} />
            <Popconfirm title="删除该签发配置？（仅删本地记录，不吊销 CA 侧证书）" onConfirm={() => deleteMut.mutate(r.id)}>
              <Button size="small" type="text" danger icon={<DeleteOutlined />} />
            </Popconfirm>
          </PermGuard>
        </Space>
      ),
    },
  ]

  // DNS provider credentials unconfigured: guide per the ACME-view provider (D13; reads the
  // dns field of /acme/config, diverging from the DNS page's Cloudflare-only check)
  if (scanCfg?.dns && !scanCfg.dns.configured) {
    return (
      <Card>
        <Typography.Paragraph>
          ACME DNS-01 验证使用 {ACME_DNS_PROVIDER_LABEL[scanCfg.dns.provider]} 作为 DNS provider。
          {ACME_DNS_GUIDE[scanCfg.dns.provider]}
        </Typography.Paragraph>
      </Card>
    )
  }

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Space wrap align="center">
        <Typography.Text strong>自动续期巡检</Typography.Text>
        <Tooltip title="开启后 server 定时检查证书有效期，临期自动重新签发；失败产生告警（同一证书未处理期间只提醒一次）">
          <Switch checked={scanOn} onChange={(on) => setScanEdit((e) => ({ ...e, on }))} loading={!scanCfg} />
        </Tooltip>
        {scanOn && (
          <InputNumber
            min={5}
            max={1440}
            value={scanMinutes}
            onChange={(v) => setScanEdit((e) => ({ ...e, minutes: v ?? 5 }))}
            addonAfter="分钟"
            style={{ width: 130 }}
          />
        )}
        <PermGuard perm="acme:write">
          <Button size="small" onClick={() => void saveScanConfig()} loading={savingScan}>
            保存
          </Button>
          <Button
            size="small"
            onClick={() => {
              emailForm.setFieldsValue({ email: account?.email ?? '' })
              setAccountOpen(true)
            }}
          >
            账户邮箱{account?.email ? `：${account.email}` : '未设置'}
          </Button>
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
            新建签发
          </Button>
        </PermGuard>
      </Space>
      <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block' }}>
        通过 DNS-01 验证签发 Let&apos;s Encrypt 证书：无需公网可达端口，支持泛域名；签发全程在 server 侧完成，已签发证书会同步出现在「资源 → 证书」。
      </Typography.Text>

      <Card size="small">
        <Table<AcmeCertView>
          rowKey="id"
          loading={isLoading}
          columns={columns}
          dataSource={certs}
          pagination={false}
          size="small"
          locale={{ emptyText: '暂无签发配置——新建一条，为你的域名自动获取 HTTPS 证书' }}
        />
      </Card>

      {certs.some((c) => c.status === 'failed') && (
        <Typography.Text type="warning" style={{ fontSize: 12 }}>
          有配置最近一次签发失败：悬停状态徽标查看原因。签发失败后自动续期每小时最多重试一次，避免触发 CA 限频；也可以手动「重新签发」。
        </Typography.Text>
      )}

      <Modal
        title={editing ? '编辑签发配置' : '新建签发配置'}
        open={modalOpen}
        onOk={() => void submit()}
        onCancel={() => setModalOpen(false)}
        okText="保存"
        destroyOnClose
        width={520}
      >
        <Form form={form} layout="vertical">
          <Form.Item
            name="domains"
            label="域名（首个为主域名）"
            rules={[{ required: true, message: '请填写至少一个域名' }]}
            extra="回车添加多个；泛域名填 *.example.com（仅 DNS-01 支持）"
          >
            <Select mode="tags" open={false} tokenSeparators={[',', ' ']} placeholder="home.example.com" />
          </Form.Item>
          <Form.Item name="caDirectory" label="CA 目录" rules={[{ required: true }]}>
            <Select
              options={[
                { value: 'staging', label: 'staging（测试：假证书，不触生产限频）' },
                { value: 'production', label: 'production（正式：受浏览器信任）' },
              ]}
            />
          </Form.Item>
          <Form.Item name="autoRenew" label="自动续期" valuePropName="checked" extra="开启后由巡检在临期时自动重签">
            <Switch />
          </Form.Item>
          <Form.Item name="renewBeforeDays" label="提前续期（天）" rules={[{ required: true }]}>
            <InputNumber min={7} max={90} style={{ width: 200 }} />
          </Form.Item>
          <Form.Item
            label="自动部署目标（可选，可多台网关）"
            extra="签发/续期成功后自动把证书推送到各目标 agent，供反向代理站点以绝对路径引用；同一 agent 至多一条，最多 8 个"
          >
            <Form.List name="deployTargets">
              {(fields, { add, remove }) => (
                <>
                  {fields.map((field) => (
                    <Space key={field.key} align="baseline" style={{ display: 'flex', marginBottom: 4 }} wrap>
                      <Form.Item
                        name={[field.name, 'agentId']}
                        style={{ minWidth: 180, marginBottom: 0 }}
                        rules={[{ required: true, message: '选 agent' }]}
                      >
                        <Select options={deployAgentOptions} placeholder="选 agent" style={{ minWidth: 180 }} />
                      </Form.Item>
                      <Form.Item
                        name={[field.name, 'certPath']}
                        style={{ minWidth: 220, marginBottom: 0 }}
                        rules={[{ required: true, message: '证书绝对路径' }]}
                      >
                        <Input placeholder="/etc/cockpit/certs/example.com.crt.pem" />
                      </Form.Item>
                      <Form.Item
                        name={[field.name, 'keyPath']}
                        style={{ minWidth: 220, marginBottom: 0 }}
                        rules={[{ required: true, message: '私钥绝对路径（落盘 0600）' }]}
                      >
                        <Input placeholder="/etc/cockpit/certs/example.com.key.pem" />
                      </Form.Item>
                      <Button size="small" type="text" danger icon={<DeleteOutlined />} onClick={() => remove(field.name)} />
                    </Space>
                  ))}
                  <Space>
                    <Button size="small" onClick={() => add()}>
                      添加目标
                    </Button>
                    {fields.length > 0 && (
                      <Button
                        size="small"
                        onClick={() => {
                          const primary = (form.getFieldValue('domains') ?? [])[0] ?? 'example.com'
                          const name = String(primary).replace('*.', '')
                          form.setFieldsValue({
                            deployTargets: fields.map((f) => ({
                              ...form.getFieldValue(['deployTargets', f.name]),
                              certPath: `/etc/cockpit/certs/${name}.crt.pem`,
                              keyPath: `/etc/cockpit/certs/${name}.key.pem`,
                            })),
                          })
                        }}
                      >
                        按主域名填默认路径
                      </Button>
                    )}
                  </Space>
                </>
              )}
            </Form.List>
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title="ACME 账户邮箱"
        open={accountOpen}
        onOk={() => void saveEmail()}
        onCancel={() => setAccountOpen(false)}
        okText="保存"
        destroyOnClose
      >
        <Form form={emailForm} layout="vertical">
          <Form.Item
            name="email"
            label="邮箱"
            extra="用于 CA 账户注册与到期提醒邮件；留空表示不设置"
            rules={[{ type: 'email', message: '邮箱格式不正确' }]}
          >
            <Input placeholder="you@example.com" autoComplete="off" />
          </Form.Item>
        </Form>
      </Modal>
    </Space>
  )
}

export default Acme

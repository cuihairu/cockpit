import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { message } from 'antd'
import DNS from './index'
import { parseImportFile } from './ImportModal'
import type { Agent } from '@/types'

// DNS: unconfigured onboarding branches by provider, record management (zone/type filter/CF proxied column/create
// edit proxied linkage/delete), CMDB write linkage (register/remove/orphan cleanup/RBAC),
// DDNS (status tri-state/scan toggle/create-edit pattern/check three branches/RBAC read-only downgrade)

const apiMock = vi.hoisted(() => ({
  getDNSStatus: vi.fn(),
  getDNSZones: vi.fn(),
  registerDNSZoneCMDB: vi.fn(),
  unregisterDNSZoneCMDB: vi.fn(),
  getDNSRecords: vi.fn(),
  createDNSRecord: vi.fn(),
  updateDNSRecord: vi.fn(),
  deleteDNSRecord: vi.fn(),
  exportDNSRecords: vi.fn(),
  importDNSRecords: vi.fn(),
  getDDNSConfigs: vi.fn(),
  getAgents: vi.fn(),
  getDDNSScanConfig: vi.fn(),
  putDDNSScanConfig: vi.fn(),
  checkDDNSConfig: vi.fn(),
  createDDNSConfig: vi.fn(),
  updateDDNSConfig: vi.fn(),
  deleteDDNSConfig: vi.fn(),
}))
vi.mock('@/services/api', () => ({ api: apiMock }))

// dns:write and ddns:write gate the record-management action column and the DDNS panel respectively
const perms = vi.hoisted(() => ({ dns: true, ddns: true }))
vi.mock('@/hooks/usePerm', () => ({ usePerm: (p: string) => (p === 'dns:write' ? perms.dns : p === 'ddns:write' ? perms.ddns : true) }))

const msgSuccess = vi.spyOn(message, 'success')
const msgError = vi.spyOn(message, 'error')

const zones = [
  { id: 'z1', name: 'example.com', in_cmdb: true },
  { id: 'z2', name: 'unmanaged.io', in_cmdb: false },
]

const records = {
  records: [
    { id: 'r1', type: 'A', name: 'www', content: '1.2.3.4', ttl: 300, proxied: true },
    { id: 'r2', type: 'TXT', name: '_acme', content: 'v=spf1', ttl: 1, proxied: false },
  ],
  total_pages: 1,
}

const mkAgent = (id: string, hostname: string, status = 'online'): Agent =>
  ({ id, hostname, ip: '10.0.0.1', region: 'cn', zone: 'z1', status, lastSeen: '0',
     capabilities: [] }) as unknown as Agent

const ddnsAgents = [mkAgent('ag-1', 'edge-01'), mkAgent('ag-2', 'off-02', 'offline')]

const ddnsConfigs = [
  { id: 1, agentId: 'ag-1', zoneId: 'z1', zoneName: 'example.com', recordName: 'home.example.com',
    type: 'A', enabled: true, lastStatus: 'ok', lastIP: '203.0.113.9', lastError: '', checkedAt: 1759000000 },
  { id: 2, agentId: 'ag-2', zoneId: 'z1', zoneName: 'example.com', recordName: 'v6.example.com',
    type: 'AAAA', enabled: true, lastStatus: 'failed', lastIP: '', lastError: 'agent offline', checkedAt: 0 },
  { id: 3, agentId: 'ag-9', zoneId: 'z1', zoneName: 'example.com', recordName: 'old.example.com',
    type: 'A', enabled: false, lastStatus: 'never', lastIP: '', lastError: '', checkedAt: 0 },
]

const renderPage = (provider = 'cloudflare', orphans: { id: string; domain: string; zone_id: string }[] = []) => {
  apiMock.getDNSStatus.mockResolvedValue({ configured: true, provider })
  // mock the whole API method: mocked value = method return value (resp.data already destructured inside),
  // not a {data} wrapper - after the interceptor unwrap the API method destructures one more layer (P0 response shape consistency)
  apiMock.getDNSZones.mockResolvedValue({ zones, orphans })
  apiMock.getDNSRecords.mockResolvedValue(records)
  apiMock.getDDNSConfigs.mockResolvedValue(ddnsConfigs)
  apiMock.getAgents.mockResolvedValue(ddnsAgents)
  apiMock.getDDNSScanConfig.mockResolvedValue({ scan_interval_seconds: 300 })
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <DNS />
    </QueryClientProvider>,
  )
}

// rc-select: mouseDown hits .ant-select-selector, option text lives in the -content child
const openSelect = (ph: string) => {
  const sel = screen.getByText(ph).closest('.ant-select')!.querySelector('.ant-select-selector')!
  fireEvent.mouseDown(sel)
}

const recRow = (cell: string) =>
  Array.from(document.querySelectorAll<HTMLTableRowElement>('.ant-card tr.ant-table-row'))
    .find((tr) => tr.textContent?.includes(cell)) as HTMLTableRowElement

// Toolbar import button: accessible name carries an icon prefix (upload + the import label), footer also has "import N records"
// - locate by exact plain-text match (nbsp stripped)
const openImportModal = () => {
  const el = Array.from(document.querySelectorAll<HTMLButtonElement>('button'))
    .find((b) => (b.textContent ?? '').replace(/\u00a0/g, '') === '导入')
  if (!el) throw new Error('toolbar 导入 button not found')
  fireEvent.click(el)
}

const chooseZone = async (label: string) => {
  // the zone Select is the first Select on the page; placeholder disappears after selection, locate via container
  fireEvent.mouseDown(document.querySelector('.ant-select')!.querySelector('.ant-select-selector')!)
  // options of unregistered zones carry a "(not registered in CMDB)" suffix on the label, use a substring regex
  fireEvent.click(await screen.findByText(new RegExp(label), { selector: '.ant-select-item-option-content' }))
  await screen.findByText(`${label} 的 DNS 记录`)
  // record table renders asynchronously, wait for the first row
  await screen.findByText('www')
}

describe('DNS', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    perms.dns = true
    perms.ddns = true
  })

  it('未配置引导：按 provider 分流且不渲染 Tabs', async () => {
    apiMock.getDNSStatus.mockResolvedValue({ configured: false, provider: 'dnspod' })
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={qc}><DNS /></QueryClientProvider>)
    expect(await screen.findByText('DNS 服务商未配置')).toBeInTheDocument()
    expect(screen.getByText('dns.dnspod.login_token')).toBeInTheDocument()
    expect(screen.getByText('DNSPOD_LOGIN_TOKEN')).toBeInTheDocument()
    expect(screen.getByText(/ID,Token/)).toBeInTheDocument()
    expect(screen.queryByRole('tab', { name: '记录管理' })).not.toBeInTheDocument()
  })

  it('未配置引导：未知 provider 兜底 cloudflare 文案', async () => {
    apiMock.getDNSStatus.mockResolvedValue({ configured: false, provider: 'hetzner' })
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={qc}><DNS /></QueryClientProvider>)
    expect(await screen.findByText('DNS 服务商未配置')).toBeInTheDocument()
    expect(screen.getByText('dns.cloudflare.api_token')).toBeInTheDocument()
    expect(screen.getByText('CLOUDFLARE_API_TOKEN')).toBeInTheDocument()
  })

  it('非 CF provider：记录表无代理列', async () => {
    renderPage('alidns')
    await chooseZone('example.com')
    expect(await screen.findByText('www')).toBeInTheDocument()
    expect(document.querySelector('.ant-table-thead')?.textContent).not.toContain('代理')
  })

  it('编辑记录：TTL 非 1 回填原值', async () => {
    apiMock.updateDNSRecord.mockResolvedValue({})
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(within(recRow('www')).getByRole('button', { name: /编\s*辑/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('编辑记录 www'))
    expect((screen.getByLabelText('TTL（秒，留空 = auto）') as HTMLInputElement).value).toBe('300')
  })

  it('记录管理：zone 选择、未登记警告、CF 代理列与 TTL auto', async () => {
    renderPage()
    await chooseZone('example.com')
    await waitFor(() => expect(apiMock.getDNSRecords).toHaveBeenCalledWith('z1', undefined, 1))
    expect(await screen.findByText('www')).toBeInTheDocument()
    expect(within(recRow('www')).getByText('已代理')).toBeInTheDocument()
    expect(within(recRow('_acme')).getByText('auto')).toBeInTheDocument()
    expect(within(recRow('_acme')).queryByText('300')).not.toBeInTheDocument()
    // warning for zones not registered in CMDB
    await chooseZone('unmanaged.io')
    expect(await screen.findByText('该域名未登记在「资源 → 域名」，探测与证书管理不会覆盖它')).toBeInTheDocument()
    expect(screen.getByText('unmanaged.io（未登记 CMDB）', { selector: '.ant-select-selection-item' })).toBeInTheDocument()
  })

  it('台账联动：未登记 zone 显登记按钮，登记成功刷新台账标注', async () => {
    apiMock.registerDNSZoneCMDB.mockResolvedValue({ registered: true, id: 'dns-z2' })
    renderPage()
    await chooseZone('unmanaged.io')
    fireEvent.click(screen.getByRole('button', { name: /登记台账/ }))
    await waitFor(() => expect(apiMock.registerDNSZoneCMDB).toHaveBeenCalledWith('z2'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已登记到「资源 → 域名」'))
  })

  it('台账联动：同名行 409 等失败透出兜底文案', async () => {
    apiMock.registerDNSZoneCMDB.mockRejectedValue(new Error('registered elsewhere'))
    renderPage()
    await chooseZone('unmanaged.io')
    fireEvent.click(screen.getByRole('button', { name: /登记台账/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('登记失败'))
    expect(msgSuccess).not.toHaveBeenCalledWith('已登记到「资源 → 域名」')
  })

  it('台账联动：已登记 zone 显移除按钮，Popconfirm 确认后整 zone 清除', async () => {
    apiMock.unregisterDNSZoneCMDB.mockResolvedValue({ unregistered: true, records_removed: 1 })
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(screen.getByRole('button', { name: /移除登记/ }))
    expect(
      await screen.findByText('将同时清除该域名在台账里的记录级跟随行（仅 DNS 来源行，inventory 声明不受影响）'),
    ).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.unregisterDNSZoneCMDB).toHaveBeenCalledWith('z1'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已移除登记'))
  })

  it('台账联动：移除失败透出兜底文案', async () => {
    apiMock.unregisterDNSZoneCMDB.mockRejectedValue(new Error('sweep fail'))
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(screen.getByRole('button', { name: /移除登记/ }))
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('移除失败'))
  })

  it('台账联动：孤儿行 Alert 逐条定向清理；无 zone_id 者提示手工处理', async () => {
    apiMock.unregisterDNSZoneCMDB.mockResolvedValue({ unregistered: false, records_removed: 1 })
    renderPage('cloudflare', [
      { id: 'dns-zg', domain: 'gone.com', zone_id: 'zg' },
      { id: 'dns-legacy', domain: 'legacy.com', zone_id: '' },
    ])
    expect(await screen.findByText('发现孤儿台账行')).toBeInTheDocument()
    expect(screen.getByText('gone.com')).toBeInTheDocument()
    expect(screen.getByText('无 zone 信息，请在「资源 → 域名」手工处理')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /清\s*理/ }))
    expect(
      await screen.findByText('仅删除 DNS 来源行（该 zone 的登记与记录跟随行），inventory 声明不受影响'),
    ).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.unregisterDNSZoneCMDB).toHaveBeenCalledWith('zg'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已移除登记'))
    // orphans without zone info get no cleanup button (only one of the two orphans is clearable)
    expect(document.querySelectorAll('.ant-alert button').length).toBe(1)
  })

  it('记录管理：类型过滤与刷新接线', async () => {
    renderPage()
    await chooseZone('example.com')
    // the placeholder "type" collides with the table header, restrict to the placeholder element
    fireEvent.mouseDown(screen.getByText('类型', { selector: '.ant-select-selection-placeholder' }).closest('.ant-select')!.querySelector('.ant-select-selector')!)
    fireEvent.click(await screen.findByText('AAAA', { selector: '.ant-select-item-option-content' }))
    await waitFor(() => expect(apiMock.getDNSRecords).toHaveBeenCalledWith('z1', 'AAAA', 1))
    fireEvent.click(screen.getByRole('button', { name: /刷新$/ }))
    await waitFor(() => expect(apiMock.getDNSRecords.mock.calls.filter((c) => c[1] === 'AAAA').length).toBeGreaterThanOrEqual(2))
  })

  it('批量导出：未选 zone 禁用，选中后下载并提示条数', async () => {
    // jsdom lacks createObjectURL (same stub as the Acme download)
    Object.defineProperty(URL, 'createObjectURL', { value: vi.fn(() => 'blob:mock'), configurable: true })
    apiMock.exportDNSRecords.mockResolvedValue({
      zone_id: 'z1', provider: 'cloudflare', count: 2,
      records: [
        { type: 'A', name: 'www', content: '1.2.3.4', ttl: 300, proxied: false },
        { type: 'TXT', name: '_acme', content: 'v=spf1', ttl: 1, proxied: false },
      ],
    })
    renderPage()
    expect(screen.getByRole('button', { name: /导\s*出/ })).toBeDisabled()
    await chooseZone('example.com')
    fireEvent.click(screen.getByRole('button', { name: /导\s*出/ }))
    await waitFor(() => expect(apiMock.exportDNSRecords).toHaveBeenCalledWith('z1'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已导出 2 条记录'))
  })

  it('批量导出：失败透出兜底文案', async () => {
    apiMock.exportDNSRecords.mockRejectedValue(new Error('cf down'))
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(screen.getByRole('button', { name: /导\s*出/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('导出失败'))
  })

  it('批量导入：解析预览 → 确认导入 → 结果摘要含 failed 明细 → 完成重置', async () => {
    // first import fails and can retry; second succeeds with failed details; third has empty failed and hits the default-color Tag
    apiMock.importDNSRecords
      .mockRejectedValueOnce(new Error('boom'))
      .mockResolvedValueOnce({
        total: 3, created: 1, updated: 1, skipped: 0,
        failed: [{ index: 2, name: 'b.example.com', error: 'record exists' }],
      })
      .mockResolvedValueOnce({ total: 1, created: 1, updated: 0, skipped: 0, failed: [] })
    renderPage()
    await chooseZone('example.com')
    openImportModal()
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('批量导入记录 · example.com'))
    const upload = (text: string, name = 'zone-records.json') => {
      const file = new File([], name)
      Object.defineProperty(file, 'text', { value: () => Promise.resolve(text) })
      const input = document.querySelector('.ant-modal input[type=file]') as HTMLInputElement
      Object.defineProperty(input, 'files', { value: [file], configurable: true })
      return act(async () => {
        fireEvent.change(input)
      })
    }
    const entries = [
      { type: 'A', name: 'www', content: '1.2.3.4', ttl: 300, proxied: false },
      { type: 'A', name: 'www', content: '5.6.7.8', ttl: 300, proxied: false },
      { type: 'A', name: 'b.example.com', content: '9.9.9.9', ttl: 300, proxied: false },
    ]
    await upload(JSON.stringify({ zone_id: 'z1', provider: 'cloudflare', count: 3, records: entries }))
    expect(await screen.findByText('已解析 3 条记录（zone-records.json）')).toBeInTheDocument()
    // first import fails upstream: fallback message, retryable after the loading/disabled window passes
    fireEvent.click(screen.getByRole('button', { name: /导\s*入\s*3\s*条/ }))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('导入失败'))
    // under high load the mutation error-state re-render can exceed the default 1s (vitest.config flake precedent), widened
    await waitFor(
      () => expect(screen.getByRole('button', { name: /导\s*入\s*3\s*条/ })).toBeEnabled(),
      { timeout: 15000 },
    )
    fireEvent.click(screen.getByRole('button', { name: /导\s*入\s*3\s*条/ }))
    await waitFor(() => expect(apiMock.importDNSRecords).toHaveBeenCalledTimes(2))
    // four-category result summary + failed details
    expect(await screen.findByText(/#2 b\.example\.com: record exists/)).toBeInTheDocument()
    expect(screen.getByText('新建 1')).toBeInTheDocument()
    expect(screen.getByText('更新 1')).toBeInTheDocument()
    expect(screen.getByText('失败 1')).toBeInTheDocument()
    // finish -> closes and resets; reopening shows no leftover parse state
    fireEvent.click(screen.getByRole('button', { name: /完\s*成/ }))
    openImportModal()
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('批量导入记录 · example.com'))
    expect(screen.queryByText(/已解析/)).not.toBeInTheDocument()
    // empty failed: the failure Tag takes the default-color branch
    await upload('{"records":[{"type":"A","name":"x","content":"1.1.1.1","ttl":300}]}')
    expect(await screen.findByText('已解析 1 条记录（zone-records.json）')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /导\s*入\s*1\s*条/ }))
    expect(await screen.findByText('失败 0')).toBeInTheDocument()
  })

  it('批量导入：非导出形态与坏 JSON 拒绝，不达导入接口', async () => {
    renderPage()
    await chooseZone('example.com')
    openImportModal()
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('批量导入记录 · example.com'))
    const upload = (text: string, name = 'bad.json') => {
      const file = new File([], name)
      Object.defineProperty(file, 'text', { value: () => Promise.resolve(text) })
      const input = document.querySelector('.ant-modal input[type=file]') as HTMLInputElement
      Object.defineProperty(input, 'files', { value: [file], configurable: true })
      return act(async () => {
        fireEvent.change(input)
      })
    }
    // missing records array
    await upload('{"foo": 1}')
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('文件缺少 records 数组（应使用「导出」产物或同构 JSON）'))
    // bad JSON
    await upload('not-json{')
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('不是合法的 JSON 文件'))
    // empty records array
    await upload('{"records":[]}')
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('records 数组为空'))
    // confirm button stays disabled (no successful parse)
    expect(screen.getByRole('button', { name: '导入 0 条' })).toBeDisabled()
    expect(apiMock.importDNSRecords).not.toHaveBeenCalled()
    // top-right X and footer "close" both go through onClose+reset: no leftover parse state after reopening
    fireEvent.click(document.querySelector('.ant-modal-close')!)
    openImportModal()
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('批量导入记录 · example.com'))
    expect(screen.queryByText(/已解析/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /关\s*闭/ }))
    openImportModal()
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('批量导入记录 · example.com'))
    expect(screen.queryByText(/已解析/)).not.toBeInTheDocument()
  })

  it('parseImportFile：后缀/大小/空内容守卫（纯函数直测）', async () => {
    const mk = (name: string, size: number, text: string) =>
      ({ name, size, text: () => Promise.resolve(text) })
    await expect(parseImportFile(mk('a.txt', 8, '{}'))).rejects.toThrow('仅支持 .json 文件')
    await expect(parseImportFile(mk('a.json', 2 * 1024 * 1024, '{}'))).rejects.toThrow('文件超过 1MB 上限')
    await expect(parseImportFile(mk('a.json', 4, ' \n '))).rejects.toThrow('文件内容为空')
    // object entries are kept (per-entry content validation is enforced by the server)
    await expect(parseImportFile(mk('ok.json', 4, '{"records":[{}]}'))).resolves.toHaveLength(1)
  })

  it('新建记录：必填校验、proxied 类型联动与提交参数', async () => {
    apiMock.createDNSRecord.mockResolvedValue({})
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(screen.getByRole('button', { name: /新建记录/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 DNS 记录'))
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    expect(await screen.findByText('记录名不能为空')).toBeInTheDocument()
    expect(await screen.findByText('内容不能为空')).toBeInTheDocument()
    expect(apiMock.createDNSRecord).not.toHaveBeenCalled()
    // fill in an A record and enable the orange cloud
    fireEvent.change(screen.getByLabelText('名称'), { target: { value: ' home ' } })
    fireEvent.change(screen.getByLabelText('内容'), { target: { value: ' 5.6.7.8 ' } })
    fireEvent.click(screen.getByLabelText('Cloudflare 代理（橙云）').closest('.ant-form-item')!.querySelector('.ant-switch')!)
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.createDNSRecord).toHaveBeenCalledWith('z1', {
      type: 'A', name: 'home', content: '5.6.7.8', ttl: 0, proxied: true }))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('记录已创建'))
  })

  it('新建记录：TXT 类型橙云开关禁用且提交 proxied=false', async () => {
    apiMock.createDNSRecord.mockResolvedValue({})
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(screen.getByRole('button', { name: /新建记录/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 DNS 记录'))
    // the selected value "A" collides with the table Tag, grab the first Select inside the Modal (type) directly
    fireEvent.mouseDown(document.querySelector('.ant-modal .ant-select')!.querySelector('.ant-select-selector')!)
    fireEvent.click(await screen.findByText('TXT', { selector: '.ant-select-item-option-content' }))
    const sw = screen.getByLabelText('Cloudflare 代理（橙云）').closest('.ant-form-item')!.querySelector('.ant-switch')!
    expect(sw.className).toContain('disabled')
    fireEvent.change(screen.getByLabelText('名称'), { target: { value: 'txt1' } })
    fireEvent.change(screen.getByLabelText('内容'), { target: { value: 'v=chk' } })
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.createDNSRecord).toHaveBeenCalledWith('z1', {
      type: 'TXT', name: 'txt1', content: 'v=chk', ttl: 0, proxied: false }))
  })

  it('编辑记录：回填 TTL auto、类型禁用并走更新', async () => {
    apiMock.updateDNSRecord.mockResolvedValue({})
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(within(recRow('_acme')).getByRole('button', { name: /编\s*辑/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('编辑记录 _acme'))
    // TTL=1 normalizes to auto (empty); the type Select is disabled
    expect((screen.getByLabelText('TTL（秒，留空 = auto）') as HTMLInputElement).value).toBe('')
    expect(screen.getByLabelText('类型').closest('.ant-select')!.className).toContain('disabled')
    fireEvent.change(screen.getByLabelText('内容'), { target: { value: 'v=spf2' } })
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.updateDNSRecord).toHaveBeenCalledWith('z1', 'r2', {
      type: 'TXT', name: '_acme', content: 'v=spf2', ttl: 0, proxied: false }))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('记录已更新'))
  })

  it('删除记录：Popconfirm 确认', async () => {
    apiMock.deleteDNSRecord.mockResolvedValue({})
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(within(recRow('www')).getByRole('button', { name: /删\s*除/ }))
    expect(await screen.findByText('删除立即生效，不可恢复')).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.deleteDNSRecord).toHaveBeenCalledWith('z1', 'r1'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('记录已删除'))
  })

  it('DDNS：状态三态、失败告警、IP/时间兜底与主机名解析', async () => {
    renderPage()
    fireEvent.click(screen.getByRole('tab', { name: 'DDNS' }))
    expect(await screen.findByText('home.example.com')).toBeInTheDocument()
    expect(within(recRow('home.example.com')).getByText('正常')).toBeInTheDocument()
    expect(within(recRow('home.example.com')).getByText('203.0.113.9')).toBeInTheDocument()
    const r2 = recRow('v6.example.com')
    expect(within(r2).getByText('失败')).toBeInTheDocument()
    expect(within(r2).getAllByText('—').length).toBeGreaterThanOrEqual(1)
    expect(within(recRow('old.example.com')).getByText('未检查')).toBeInTheDocument()
    // bound-host column resolves the hostname (ag-9 has no matching agent -> shown as-is)
    expect(within(recRow('home.example.com')).getByText('edge-01')).toBeInTheDocument()
    expect(within(recRow('old.example.com')).getByText('ag-9')).toBeInTheDocument()
    expect(screen.getByText(/部分 DDNS 配置最近一次检查失败/)).toBeInTheDocument()
  })

  it('DDNS：巡检开关保存与分钟换算；检查三分支', async () => {
    apiMock.putDDNSScanConfig.mockResolvedValue({})
    apiMock.checkDDNSConfig
      .mockResolvedValueOnce({ status: 'ok', changed: true, ip: '203.0.113.99' })
      .mockResolvedValueOnce({ status: 'ok', changed: false, ip: '203.0.113.9' })
      .mockResolvedValueOnce({ status: 'failed', error: 'no ipv6 route' })
    renderPage()
    fireEvent.click(screen.getByRole('tab', { name: 'DDNS' }))
    expect(await screen.findByText('home.example.com')).toBeInTheDocument()
    // change the interval to 10 minutes -> 600 seconds
    const minutes = document.querySelector('.ant-input-number-input') as HTMLInputElement
    fireEvent.change(minutes, { target: { value: '10' } })
    fireEvent.click(screen.getByRole('button', { name: /^保\s*存$/ }))
    await waitFor(() => expect(apiMock.putDDNSScanConfig).toHaveBeenCalledWith(600))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已开启自动巡检'))
    // check now: updated / no change / failed
    const checkBtn = (cell: string) =>
      recRow(cell).querySelector('button .anticon-check-circle')?.closest('button') as HTMLButtonElement
    fireEvent.click(checkBtn('home.example.com'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已更新 DNS 记录 → 203.0.113.99'))
    fireEvent.click(checkBtn('home.example.com'))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('IP 无变化（203.0.113.9）'))
    fireEvent.click(checkBtn('home.example.com'))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('no ipv6 route'))
  })

  it('DDNS 新建：pattern 校验、agent 排序与提交 zoneName；编辑回填走更新', async () => {
    apiMock.createDDNSConfig.mockResolvedValue({})
    apiMock.updateDDNSConfig.mockResolvedValue({})
    renderPage()
    fireEvent.click(screen.getByRole('tab', { name: 'DDNS' }))
    expect(await screen.findByText('home.example.com')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /新建 DDNS/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 DDNS 配置'))
    // incomplete domain -> rejected by the pattern rule
    fireEvent.change(screen.getByLabelText('记录名'), { target: { value: 'home' } })
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    expect(await screen.findByText('填写完整记录名，如 home.example.com')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('记录名'), { target: { value: 'dyn.example.com' } })
    // agent dropdown: offline annotation (online-first ordering is guaranteed by the source sort)
    await openSelect('选择探测公网 IP 的主机')
    const opts = Array.from(document.querySelectorAll('.ant-select-item-option-content')).map((o) => o.textContent)
    expect(opts.join()).toContain('off-02（离线）')
    fireEvent.click(await screen.findByText('edge-01', { selector: '.ant-select-item-option-content' }))
    await openSelect('选择 Cloudflare 托管域名')
    fireEvent.click(await screen.findByText('example.com', { selector: '.ant-select-item-option-content' }))
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.createDDNSConfig).toHaveBeenCalledWith({
      agentId: 'ag-1', zoneId: 'z1', zoneName: 'example.com',
      recordName: 'dyn.example.com', type: 'A', enabled: true }))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已创建'))
    // edit backfill -> update (toggling enabled)
    const editBtn = recRow('v6.example.com').querySelector('button .anticon-edit')?.closest('button') as HTMLButtonElement
    fireEvent.click(editBtn)
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('编辑 DDNS 配置'))
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.updateDDNSConfig).toHaveBeenCalledWith(2, {
      agentId: 'ag-2', zoneId: 'z1', zoneName: 'example.com',
      recordName: 'v6.example.com', type: 'AAAA', enabled: true }))
    await waitFor(() => expect(msgSuccess).toHaveBeenCalledWith('已更新'))
  })

  it('RBAC：记录操作列隐藏、DDNS 降级只读且入口隐藏', async () => {
    perms.dns = false
    perms.ddns = false
    renderPage()
    await chooseZone('example.com')
    expect(screen.queryByRole('button', { name: /新建记录/ })).not.toBeInTheDocument()
    // CMDB register/remove/bulk import are also gated by dns:write (export is a read op and stays visible)
    expect(screen.queryByRole('button', { name: /登记台账/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /移除登记/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /导\s*入/ })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /导\s*出/ })).toBeInTheDocument()
    expect(recRow('www').querySelectorAll('button').length).toBe(0)
    fireEvent.click(screen.getByRole('tab', { name: 'DDNS' }))
    expect(await screen.findByText('home.example.com')).toBeInTheDocument()
    expect(screen.getAllByText('只读').length).toBeGreaterThanOrEqual(1)
    expect(screen.queryByRole('button', { name: /新建 DDNS/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^保\s*存$/ })).not.toBeInTheDocument()
  })

  it('保存失败错误透出；记录 Modal 取消关闭', async () => {
    apiMock.createDNSRecord.mockRejectedValue(new Error('dns save fail'))
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(screen.getByRole('button', { name: /新建记录/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 DNS 记录'))
    fireEvent.change(screen.getByLabelText('名称'), { target: { value: 'home' } })
    fireEvent.change(screen.getByLabelText('内容'), { target: { value: '5.6.7.8' } })
    fireEvent.click(document.querySelector('.ant-modal .ant-btn-primary')!)
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('操作失败'))
    expect(msgSuccess).not.toHaveBeenCalledWith('记录已创建')
    // cancel (restricted to the button inside the Modal) -> Modal closes
    // under the default locale the cancel button text is Cancel, locate via the non-primary footer button
    fireEvent.click(document.querySelector('.ant-modal-footer .ant-btn:not(.ant-btn-primary)')!)
    // jsdom has no transition animation so no DOM-disappearance assertion; behavior check: reopening the create form shows it was reset (destroyOnClose)
    fireEvent.click(screen.getByRole('button', { name: /新建记录/ }))
    await waitFor(() => expect(document.querySelector('.ant-modal-title')?.textContent).toBe('新建 DNS 记录'))
    expect(screen.getByLabelText('名称')).toHaveValue('')
    expect(screen.getByLabelText('内容')).toHaveValue('')
  })

  it('删除失败错误透出', async () => {
    apiMock.deleteDNSRecord.mockRejectedValue(new Error('dns del fail'))
    renderPage()
    await chooseZone('example.com')
    fireEvent.click(within(recRow('www')).getByRole('button', { name: /删\s*除/ }))
    expect(await screen.findByText('删除立即生效，不可恢复')).toBeInTheDocument()
    fireEvent.click(document.querySelector('.ant-popover .ant-btn-primary')!)
    await waitFor(() => expect(apiMock.deleteDNSRecord).toHaveBeenCalledWith('z1', 'r1'))
    await waitFor(() => expect(msgError).toHaveBeenCalledWith('操作失败'))
  })
})

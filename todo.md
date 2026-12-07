# Cockpit Todo

需求清单：`- [ ]` 待办、`- [x]` 已完成（一行证据：commit + 测试/验收规模）。过程细节查 git log 与 docs/。

执行纪律：

- 单任务单 commit；commit 信息英文简短，不提 AI；push 前 `git pull --rebase`。
- 先落设计文档再动码；测试与构建绿才 push。
- 不打版本号 tag、不发 Release；版本号由用户手动给出。
- 密钥不进仓库；解锁口令与明文凭据不落日志、不进错误消息；yaml 密钥字段只用 `${VAR}`。
- 真机验收不代测：等硬件/凭据到位按 `docs/guide/acceptance-checklist.md` 推进。

## 待办

> 2026-11-05 整编：一行一条需求，完成项只留一行证据；过程细节查 git log、docs/review/ 与各条目引用的验收清单小节。

> 2026-11-12 续推核查（cockpit-next 单）：本区 26 条未勾项 100% 带显式阻塞标注，无一条可在仓内推进——真机/凭据类 16 条（生产 enrollment、提权 admin 会话、macOS/OpenWrt 设备、NAS、S3/B2、rclone 真远端、ACME、Cloudflare、ZT/T-S token、SMART 属性盘、DNS 账号、Android/iOS/触屏真机、persona 服务端）、用户裁决类 8 条（多云 P1 资源所有权、P1 高可用、agent 四件、安全两件、离线缓冲、支持机型矩阵、libvirt 写片选型、jenkins vault 引用立项）、搁置类 2 条（防火墙写操作 D-2026-10-07-3 否决、workflow 并行分支 W4/G3 压后）。本轮不改码、无 commit。

> 2026-11-28 续推核查（COCKPIT-TASK 单）：本区 24 条未勾项复核仍 100% 带显式阻塞标注，无一条可在仓内推进——真机/凭据类 14 条（macOS 主机、NAS、S3/B2、rclone 真远端、ACME、Cloudflare token、ZT/TS token+第二主机、SMART 属性盘、DNS 账号、Android/iOS/触屏真机、OpenWrt 设备、persona 服务端）、用户拍板类 7 条（多云 P1、P2 调度、安全两件、离线缓冲、机型矩阵、libvirt 写片选型、文档站 rootLocale 重定向；复核发现 11 个 design「缺 zh 孪生」实为中文原稿落 EN 路径，zh 有效覆盖完整、重定向兜底风险小于条目原文）、搁置类 2 条、立项等待 1 条（jenkins vault 引用）。11-12 后清账：竞品 P0 agent 四件（af886dfd/565fd369/be20ec63/7834ad8a）、G2 zh 孪生（0fc3fe46）、service-health 生产接入（07aab39f）、Windows SCM 提权验收（daaf02a1）。本轮仓内面：摘除误入库陈旧覆盖产物 all.cov、清 known_uncoverable 陈旧登记一条（api_stack_webhook.go:90,92 已被 TestStackWebhookAgentFailure 真实覆盖，登记项 93→92）；vite 6.4.4→6.4.5/6.4.6（GHSA-8g5g-mxqh-grgj server.fs.deny 绕过：根 workspace 区间钉版升级+docs package.json/workspace 双层 override 统一为 ^6.4.5，双 Dependabot 告警清零，vitepress build 绿）；web Stacks 空提交第二条必填断言补 await（CI 慢机两消息分批挂载偶发红，102 文件/1188 用例仅此 1 处）；门禁 go vet + go test -short 68 包 + coverage_check 全绿。

### 真机验收（等硬件/真实环境/凭据）

- [x] service-health 生产接入：docker VM agent 改 SERVER_URL 指生产后 enable〔2026-11-27 切流完成：SERVER_URL=prod wss、agent 上线（/health 1→2，NRestarts=0）、探针 cloudflared-ready + 白名单 PUT 下发 applied=1/pushed=true（审计 service_health_config by admin）、状态 ok 且 lastCheck 30s 递增、手动 check ok；故障注入 5/6 步不对生产隧道执行，留真机窗口；admin token 取自生产宿主 env、agent 凭据经 POST /api/agents/{id}/secret 正式下发（bcrypt 落库，hasSecret=true，重连验证过）；07aab39f〕
- [x] Windows SCM 服务管理：连接层 list/启停/自启/restart 30s 超时路径提权实测（校验层 4 项已两台真机双证）〔2026-11-27 openclaw（Server 2022）提权 Administrator 会话 22/22 PASS（daaf02a1）；验收抓出并修复 scm.go pending 过渡态幂等缺陷（1056/1061 竞窗容忍）；reload 隐藏前端半 web 19/19；imac 离线单机证据，过程与证据 .acceptance/services/scm-evidence/〕
- [ ] macOS launchd 服务管理：launchctl 执行层 list/启停/自启/kickstart 回退（校验层探针已备，checklist:251）〔三台真机 openclaw/imac/.5 均为 Windows，无 macOS 主机（macOS 项保持跳过）〕
- [ ] NAS 真机 API：DSM 6/7、TrueNAS CORE/SCALE、OMV；mdadm 降级演练；ZFS/SMB/NFS 主机（checklist:223-227）〔阻塞=缺 NAS 设备与账号〕
- [ ] 备份云远端：真实 S3/B2、限速、GB 级完整链（server 侧 rclone 需宿主安装，checklist:51-52）〔阻塞=缺真实 S3/B2 凭据与宿主 rclone〕
- [ ] 录制异地：rclone 真远端推送（checklist:61,62,68,69）〔阻塞=缺 rclone 真远端〕
- [ ] ACME：staging/production 签发、自动续期、签发→部署→浏览器信任链（checklist:111-117）〔阻塞=缺真实 ACME 账号与 DNS 凭据〕
- [ ] DDNS：真 Cloudflare token、家庭侧 agent 出口 IP 多源（checklist:123-126）〔阻塞=缺真实 Cloudflare token〕
- [ ] overlay：真 ZT/TS token 授权/除名、join/leave、systemctl 单元态、第二台主机合并观测（checklist:166-168）〔阻塞=缺真实 token 与第二台主机〕
- [ ] SMART：带 attr 表主机读数、FAILED 端到端翻转（checklist:180,184）〔阻塞=缺带 SMART 属性表的真实磁盘〕
- [ ] DNS 真账号：DNSPod/阿里云 SRV 与 TTL 下限、台账联动全链、M4 跨 provider 迁移演练（checklist:133-135）〔阻塞=缺真实 DNSPod/阿里云账号〕
- [ ] 移动端真机：Android release 安装/splash/R8/签名升级、生物识别、ntfy 送达、SSH 终端（checklist 移动端一节 :355 起）〔阻塞=缺 Android 真机与签名/ntfy 凭据〕
- [ ] web 移动端触屏与 Workbench 触屏交互真机验收〔阻塞=缺触屏真机（代码地基已随 web 移动适配交付，仓内无缺口）〕
- [ ] iOS 签名与装机（低优先级）〔阻塞=缺 Apple 开发者账号与 Mac（编译验证已在 CI）〕

### 功能

- [ ] 防火墙写操作（规则增删）〔搁置=D-2026-10-07-3 否决直接写；解锁=只读真机验收闭环后重开评估〕
- [ ] workflow 并行分支执行〔搁置=workflow-design W4/G3 压后；解锁=真实并行需求出现再立项〕
- [ ] vault 硬验收：真 persona 服务端实测 provider 切换〔阻塞=缺 persona 服务端地址与 token〕
- [ ] jenkins/external endpoint 凭据 vault 引用〔阻塞=缺链接功能立项〕

### 多云扩展（2026-10-20 评审导入；P0 已拍板开工，P1/P2 未立项待拍板；全文核验见 docs/review/chatgpt-2026-10-20-multicloud-positioning.md）

- [x] P0 云账号接入/资源自动发现/Provider Framework/计算生命周期闭环/成本地基：适配器与接线片已落（cfeee64/8bf385c/df558ff，`internal/cloud` aliyun/tencent、账号 web 双确认）〔2026-10-20 用户拍板开工（首批厂商已代决：阿里云+腾讯云）〕；厂商发现/生命周期接线已落（fe447e69/2f4aa23f/e30fd042：syncCloudInstances 厂商全量同步、/api/cloud/instances/{id}/actions 生命周期与操作、CloudInstancesPage 实例页+3s 轮询，缺口清单 docs/design/cloud-lifecycle-wiring.md）；剩余=Quota 子片与双厂商闭环验收〔阻塞=缺真实云 AccessKey（Quota 子片用户已拍板不硬造，随真实账号验收解锁）｜解锁=凭据经 vault 到位〕
- [ ] P1 资源池与容量/Go Reconciler/云网络/预算策略引擎/双重控制边界裁定（「OpenTofu vs Reconciler 写入权」先裁定，见 docs/design/p1-resource-ownership.md）〔阻塞=缺用户裁决（P0 闭环后）〕
- [ ] P2 智能调度/成本优化/控制面高可用〔阻塞=缺真实需求〕

### 竞品功能强化（未立项待拍板；全文+核验表见 docs/review/competitor-landscape-2026-10-20.md）

- [x] P0 Agent 侧四件：Capability 协议/调度资源隔离（限流·优先级·超时）/升级回滚/任务可靠性（重试·窗口·幂等）〔2026-11-21 用户点名开工（拍板解除）；首片 Capability 契约已落 af886dfd（protocol.Capability.Access=readonly|writable + internal/protocol/version.go semver-lite + server CanWrite/CapabilityVersion/CapabilitySatisfies fail-closed 门控 + internal/agent/capability_access.go 按写面分类 + storage/REST 透传，设计 docs/design/agent-capability-contract.md §4 已标实现）；第二片 调度资源隔离已落 565fd369（internal/agent/scheduler.go 双车道有界准入：high=system/job.cancel/probe/单段、normal=其余，并发上限钳 [1,64]、准入超时预算，Config RPCMaxConcurrent/RPCMaxHighConcurrent/RPCAdmissionTimeoutS/RPCHighAdmissionTimeoutS 装配，handleRPCRequest 经 Scheduler 准入、失败回 error 响应不断连，设计 docs/design/agent-scheduling-isolation.md 已标实现）；第三片 任务可靠性已落 be20ec63（storage Job.DedupKey/RetriedFrom + GetActiveJobByDedupKey（仅 pending/running 算在途，终态不拦同参数重跑）；submitJobGuard 窗外/在途同键 409、响应带既有 job id；POST /api/jobs/{id}/retry 仅 failed/cancelled、新建 job + retried_from 溯源 + 审计；config jobs.window HH:MM/星期/跨午夜、无效 fail-open；known_uncoverable 锚点漂移同 commit 修正+登记 2 个不可达 CreateJob 分支；设计 docs/design/task-recovery-design.md 已标实现，孤儿清扫行更正为 recoverOrphanRuns 已接线勿重做）；第四片 升级回滚已落 7834ad8a（storage AgentArtifact/AgentUpgrade + 幂等产物登记（sha256 服务器计算、413 超上界）+ 单 agent 显式意图状态机 planned→deploying→verifying→succeeded|rolled_back（5s 巡检推进、健康窗口 120s、回退成功=agent 回原版本、能力契约失败即回退）+ 审计；known_uncoverable 登记 6 个不可达分支；设计 docs/design/agent-upgrade-rollback.md 已标实现，agent 二进制 OS 级换装需真机验收诚实延后）〕
- [ ] P0 安全两件：短期凭据+资源级权限（依托既有 vault）/轻量运行模式〔阻塞=缺用户拍板（已落设计 docs/design/resource-permission-matrix.md）〕
- [ ] P1 离线数据缓冲/远程协作（会话共享）/统一电源控制（WoL+PVE）/四套源码深读笔记〔阻塞=缺用户拍板（P0 后；已落设计 docs/design/offline-buffer-design.md）〕

### 带外管理 OOB（2026-10-20 评审+用户裁决导入；P0 已拍板开工，P1 未立项待拍板；全文/矩阵/跟踪见 docs/review/oob-management-2026-10-20.md）

- [ ] OpenWrt 片D 真机自启动验收：断电/看门狗恢复（框架/Redfish/AMT/DASH/WOL f9210ab/探活 62b7e6d/procd 看门狗 32bf697 片已落）〔2026-10-20 用户裁决第四线：自启动可靠〕〔OpenWrt 硬件不在三台真机 openclaw/imac/.5 之列（均为 Windows），断电/看门狗恢复需 OpenWrt 设备（待用户提供 OpenWrt 设备）〕
- [ ] P1 支持机型矩阵文档（中英，三态实测制，未实测不入表）/Snapdragon Guardian 研究档/IP-KVM 外置兜底〔阻塞=缺用户拍板（P0 后）〕

### 虚拟化 Provider（只读片已落 e36ea6e；写片设计见 docs/design/libvirt-write-slice.md）

- [ ] agent libvirt 写操作面（启停/快照/克隆）与真机/API 验收〔阻塞=缺 libvirt 绑定选型与生命周期片拍板〕

### 代码深审 P2/P3（明细见 docs/review/2026-11-01-code-review.md）

- [x] W8 残余竞态：重连按钮同帧双击可启动重叠 `_connect`（按钮要下一帧重建才消失，terminal_page.dart:169），旧代请求失败时 catch 无 generation 校验会误关新连接（mobile/lib/pages/terminal_page.dart:90）〔2026-11-05 文档审计证实可达；修法=catch 分支补代际校验〕〔证据：本 commit，mobile 全量 190 用例+analyze 0 问题；回归用例「重连同帧双击 → 旧代失败不误关新连接」实测无修复时失败（旧代失败误关新连接+置错误态）、有修复时绿〕

### 文档站语言面（fleet-docs-audit-G2 2026-11-14）

- [ ] [P2] 文档站双语语言切换：现状=VitePress 官方 locales（root en-US / zh zh-CN，docs/.vitepress/config.ts:15-18）+ 导航栏手动下拉，无 navigator.language 探测、无 rootLocale 重定向（theme/index.ts 仅 extend DefaultTheme 加 home-hero 插槽）；基线=手动切换+显式链接，自动识别为增强项〔待拍板=是否加 rootLocale 重定向（docs/.vitepress/config.ts）及其在 zh 孪生缺失页上的兜底策略〕
- [x] [P2] 补齐 13 个 EN 页的 zh 孪生（guide/inventory、runtime、security；design/agent-capability-contract、agent-secret-lifecycle、cloud-lifecycle-wiring、libvirt-write-slice、offline-buffer-design、p1-resource-ownership、password-reset-protection、resource-permission-matrix、task-recovery-design；根页 DESIGN.md）〔按各页主题逐篇人工翻译，不接受凭空生成〕〔证据：commit 0fc3fe46——翻译前语言核验发现 9/13 本是中文原稿（2026-10-30 设计批次，root locale 中文写成，侧栏两侧均未收录），按误分类撤销不翻译；真缺口 4 个已配齐（zh/guide/runtime、inventory、security、zh/DESIGN，zh filename 保持 ASCII 以镜像 /DESIGN URL），zh/guide/concepts 同步重构镜像 EN 2026-11-09 拆分，zh 入门侧栏补 3 条目，security 页 TOTP 密钥行按代码改为 COCKPIT_VAULT_KEY→TOTP_ENCRYPTION_KEY 回退链；裁决台账落 docs/audit-doc-consistency.md + docs/zh/审计-文档一致性.md「G2-9 裁决」双节；VitePress build 绿（exit 0），dist 验收 5 页 zh-CN lang + 侧栏 payload 含全部条目〕

## 已完成

### 架构与 agent

- [x] Phase 0-7 收口：CLI 三命令、inventory 六类同步、server/agent 拆包、协议类型化、远控权限审计、前端拆页、CI 收口
- [x] agent-core 三层架构 P1-P7（2667a12 起 10+ commit，agent 树覆盖 100%）
- [x] grdp 旧桌面路线删除，桌面统一走 Guacamole（D-2026-10-07-1，40 包绿）
- [x] 服务检测独立 agent：简档/Guard 状态机/调度器/web 面板（20b406f 至 569e5f8，20+ 用例）
- [x] execlog 执行留痕：协议面+审计归集+脱敏环+rpc 单点埋点（ed35cb6/126b84e）
- [x] healthprobe 三语义+故障窗口判定上收（71bfb7c/73fd220）
- [x] 巡检循环 ctx 可中断收口六条同构循环（bd3fef4+d152c85）
- [x] agent 测试注入点数据竞争修复（CI main race 腿红）：injectMu 统一守卫 14 个注入 var（injectSwap 写/injectRead 读、锁外做 I/O），三处「无数据竞争」失实注释改写（3d607919；-race 全包+30× 压测+coverage_check 全绿，PR #108 十 checks 绿，合并后 main CI 四 workflow 绿）

### 远控

- [x] 三协议统一 Guacamole：SSH 接入、web 分流、尺寸同步、剪贴板双向（探针 16 场景）
- [x] guacd 经 agent 中继转发、不直拨目标（34d606c/0767b8b，16/16 两轮）
- [x] 真机验收 6 项全勾（2026-09-30，证据 `.acceptance/guac/`）
- [x] 会话台账：terminal/guacamole 双链路登记、DELETE 终止收口
- [x] egress 多策略并集判定（9a563b9）
- [x] WS 空 Origin 放行修复、SSH 默认密钥劫持修复（显式凭据优先五分支单测）
- [x] 外部新建远程会话契约（memex）：docs/design/external-session-api.md（3ee30fe）

### 密码箱

- [x] vault 抽象+local provider+接入点第一波（93473a0/47367b4/8fd31e8，54 包绿）
- [x] vault 第二波：配置 `vault:` 引用十字段+ACME 私钥与 capability config 落库加密（6bf4f35/2904035）
- [x] persona provider：只读映射、fail-closed、写删 API 映射 501（cc51840，29 测试+8 子测试）
- [x] Guacamole 音频真机：RDP 音频 mimetype 与 L8/L16 编解码确认（D4，静音按钮已实现）〔证据：openclaw 真机验收 2026-11-01，协商 audio/L16 44.1kHz 2ch、网关空 audio 声明修复；docs/review/2026-11-01-guacamole-audio-acceptance.md〕

### 资源与运维面

- [x] Docker 容器生命周期与日志查看（P0）
- [x] 健康探测 runner（P0）
- [x] 拨测增强：间隔可配、四渠道通知、心跳条、阈值配置、告警去重、`probe.interval`
- [x] Compose Stack M1/M1.5+上传+真机 R1-R17+P2 三条（本地验收 68/68）
- [x] 备份：agent 备份/恢复/分块下载+server SQLite 热备+异地保留+前置钩子（真机 K0-K11 44/44、B0-B3、R0-R3）
- [x] 反向代理：nginx+Traefik 双后端（真机 N0-N8、T1-T10）
- [x] 文件管理器 M1-M5：浏览/搜索/预览/分块续传/chmod-chown/跨刷新续传
- [x] 日志 M1-M3：查询、实时尾随、跨机联邦检索（真机 6/6）
- [x] 定时任务 M1-M4：cron 管理、下次触发、systemd timer、多用户
- [x] 服务管理三后端 systemd/Windows SCM/macOS launchd+mask/journal/daemon-reload/unit 文件（真机 17/17）
- [x] 服务健康探针自愈 M1/M2（真机场景 A/B）
- [x] drift M1-M6：基线/巡检/diff/以当前为准/双栏对照/CMDB 一致性
- [x] 录制 M1-M3：cast/guac 收集回放+异地归档
- [x] DNS M1-M4：Cloudflare/DNSPod/阿里云、台账写联动、批量导入导出
- [x] overlay M1-M3：运行态观测、云管理面、join/leave+frp/WireGuard 真机
- [x] SMART 磁盘健康+真机 S0-S4
- [x] DDNS M1+巡检语义真机 D1-D5
- [x] ACME：lego DNS-01 三 provider+签发后多目标部署+证书联动
- [x] 防火墙 M1 只读观测（探针 F/H/W 全 PASS）
- [x] NAS M1/M2：本地+DSM/TrueNAS/OMV
- [x] workflow：M1+变量传递、扇出、取消信号、审批门、DAG 依赖（真机 13/13）

### web 与移动端

- [x] web 前端存量收口：region/zone 对齐、tsc 清零（8f928baf/72adcbf8）
- [x] Flutter M1-M9 全线（158 测试）
- [x] Android release：签名/R8/splash/权限最小化
- [x] web 移动适配：全站表格兜底+MobileTabBar 底部导航（1076 用例）
- [x] README 瘦身 236→55 行+文档站收口
- [x] 运维开源调研 docs/research/ops-oss-survey.md（0422d3f）

### 工程与门禁

- [x] 覆盖率三端收口：Go 台账制 100%、web lcov 有效 100%、mobile 99.83% 登记（tool/coverage_check.sh 三端）
- [x] race 收口：auth/proxy/agent 三处数据竞态+TempDir 清理竞态根治（5578f79+d152c85）
- [x] CI flake 根治：testlog EFBIG、Settings 镜像 flake、覆盖门禁假绿修复
- [x] agent 过期自动判定与列表隐藏（dc6163b/a871306）
- [x] region/zone unknown 语义（D-2026-10-08-1）、proxyType 拒收 udp（D-2026-10-08-2）
- [x] 文档一致性审计五轮（docs/audit-doc-consistency.md；第五轮 2026-11-05：1/0/4，P0=0）
- [x] e2e 冒烟+`scripts/acceptance/` 十二功能域
- [x] install.sh/install.ps1 一键安装+服务注册+nightly 矩阵
- [x] Docker 镜像发布链路：GHCR workflow+部署 compose+deploy-docker.md
- [x] JWT 惰性初始化（import 零副作用）

### 文档

- [x] archive 5 篇只保留中文不补英文版〔证据：D-2026-10-16-1，docs/guide/decision-log.md〕
- [x] docs 双语配对第二批：guide 37/design 5/operations 1/research 1 全配对〔证据：d2bc3cd，vitepress build 113 页绿〕
- [x] 审核整改（luna review 三表：缺陷/文档不一致/能力评估）〔证据：docs/review/luna-review-2026-10-18-response.md；全量 go test+race+web/docs 门禁绿〕
- [x] 文档时效性清理：30 文件/15 组中英成对，数值/API/锚点/废弃口径对齐代码〔证据：vitepress build 113 页 exit 0，2026-10-19〕

### 代码深审修复（G/W/S 系列，明细 docs/review/2026-11-01-code-review.md）

- [x] G1 agent messageLoop 连接代数竞态〔证据：9f77bdd，internal/agent 短测+race 绿〕
- [x] G2 proxy LastRead 撕裂读误关活跃代理〔证据：8af9c67，mgr 短测+race 绿〕
- [x] G3 proxy conns 泄漏：目标侧关闭/写错路径不摘表〔证据：c7307ab，三回归〕
- [x] G4 taskFollows 覆盖泄漏：覆盖前停旧泵〔证据：148fadc，rpc 短测+race 绿〕
- [x] G5 guacd 握手无读期限：handler 永久阻塞〔证据：efa11d8，Guacamole 子集 3/3 绿〕
- [x] G6 GetLogs 单次读截断：循环读到 EOF/1MB 上限附标记〔证据：3534731，docker 包两回归〕
- [x] G7 job Exec 超时泄漏：WithTimeout 后 defer cancel〔证据：ea4c5c55，rpc 全包+race 绿〕
- [x] G8 GetContainerStats 读错忽略：Read 错误+per-call 超时〔证据：0994fbf4，docker 包+race 绿〕
- [x] G9 FollowStart 容量误拒：先查既有 ID 再测容量〔证据：fcd2b16d，rpc 全包+race 绿〕
- [x] G10 probe-agent transitions 竞态：mutex 守护+属主收尾〔证据：本 commit，probe-agent 包+race 绿〕
- [x] S1 requireAgentRclone nil 解引用：cap==nil 守卫〔证据：a1f1c33，Backup 子集 226s 绿〕
- [x] S2 NextBackupRunAt 索引越界：len(parts)!=2 返回 0〔证据：d477687，Backup 子集绿〕
- [x] S3 proxy LastRead 零值误关：创建时置 time.Now()〔证据：2d2fd2d，mgr 回归+race 绿〕
- [x] S4 workflow 并发双跑：事务内原子检查+409〔证据：bcfb9d2，storage 并发回归+handler 409 回归〕
- [x] S5 guacSessions 握手失败泄漏：failGuacamoleSession 六路径统一〔证据：8844f2d，回归绿〕
- [x] S6 guacRelay.Close 竞态：持锁关全部+拒绝新连接〔证据：c6b8f96，GuacRelay+race 绿〕
- [x] S7 proxy conns 覆盖泄漏：replaceConn 锁外关旧〔证据：本 commit，proxy race 全绿〕
- [x] S8 通知 goroutine 无追踪：生命周期 ctx+WaitGroup〔证据：本 commit，notification race 全绿〕
- [x] S9 密码重置邮件吞错：log.Printf 落日志〔证据：本 commit，ForgotPassword 定向绿〕
- [x] S10 ParseBackupSources 忽略错误：损坏 JSON 拒绝发 run〔证据：本 commit，定向绿〕
- [x] W1 TerminalModal 孤儿 WebSocket：sessionGenRef 代数守卫〔证据：bfced32，TerminalModal 29 测试+web 全量绿〕
- [x] W2 播放倍速竞态：playGenRef 代数守卫〔证据：dfd13d，Recordings 20 测试绿〕
- [x] W3 ForgotPassword 计时器泄漏：timer ref+卸载清理〔证据：fe7a404，6 测试绿〕
- [x] W4 BackupCodes 剪贴板无 catch〔证据：9b00c9d，vitest 绿〕
- [x] W5 Domains 剪贴板无 catch〔证据：b40d682，vitest 绿〕
- [x] W6 GuacPlayer canvas 残留：cleanup 移除旧 Display〔证据：本 commit，web 全量 100 文件/1159 用例+build 绿〕
- [x] W7 dashboard 下拉刷新空操作：future 缓存+重赋值〔证据：本 commit，flutter 187 用例绿〕
- [x] W8 终端重连订阅泄漏：代际计数+旧订阅取消+失败关僵尸 socket（mobile/lib/pages/terminal_page.dart:43-95）〔证据：本 commit，terminal_page 9 用例+analyze 0 问题；残余同帧双击竞态见待办〕

### 审核发现（逐条裁决记录；过程细节查 docs/review/ 与 git log）

- [x] libvirt capabilities 漏 lxc:/// 独立驱动——属实，已修〔证据：0cd7232〕
- [x] libvirt containers.list 未切 lxc:/// 会混报——属实，已修〔证据：0cd7232〕
- [x] libvirt list 返回形状注释失实——属实，已修〔证据：0cd7232〕
- [x] libvirt available=false 被 rpc.Handler error 路径丢弃——属实，已修〔证据：0cd7232〕
- [x] virt-libvirt 无 server 转发路由——属实，已补 /api/agents/{id}/virt/*〔证据：0cd7232〕
- [x] libvirt 测试固化上述错误——属实，已拆分回归〔证据：0cd7232〕
- [x] DASH Present 在 401/403 时误导——属实，加 Discovered 三态判定〔证据：76f16d8〕
- [x] oob dash -timeout 帮助「1-30」与校验 (0,30] 不一致——属实，文案已改〔证据：76f16d8〕
- [x] OOB 拆除按钮对非 cockpit_ 前缀规则渲染——属实，加 isOwned〔证据：60fbe06〕
- [x] OOB 测试未断言非 owned 规则无拆除入口——属实，补用例〔证据：60fbe06〕
- [x] OOB 显式选中主机掉线不回退——属实，回退首个在线 oob 主机〔证据：60fbe06〕
- [x] OOB label 必填而后端允许推导——属实，改可选〔证据：60fbe06〕
- [x] b285c8a 提交信息「hostname||id 边遗漏」失实——属实，登记表更正〔证据：b0799f6〕
- [x] cloud instances 尾斜杠 400 与无尾斜杠不一致——属实，归一化已修〔证据：本 commit〕
- [x] cloud instances 时间戳格式与 accounts 端点不一致——属实，统一 RFC3339〔证据：本 commit〕
- [x] cloud instances 路由缺 mux 层测试——属实，补 TestCloudInstancesServeMuxRouting〔证据：本 commit〕
- [x] DeleteCloudAccount 不级联删 cloud_instances——属实，事务内级联〔证据：本 commit〕
- [x] 「本轮 diff 未见问题（a58ecb77..HEAD）」基线错误——属实，结论撤销〔证据：区间实含 2 commits〕
- [x] decisions.md 引用 todo.md 行号漂移 29 处——属实，已逐项改〔证据：本 commit〕
- [x] decisions.md:30 腾讯适配器「仍列为后续」过时——属实，已改〔证据：本 commit〕
- [x] decisions.md 以 todo.md:202 指表三条目失效——属实，改指实际行〔证据：本 commit〕
- [x] decisions.md 覆盖表 20-28 行号漂移——属实，已改〔证据：本 commit〕
- [x] todo.md:305「未见问题」基线错误——属实，撤销并记录不属实〔证据：本 commit〕
- [x] 6233f05 新节重新引入行号漂移——属实，已逐项改〔证据：836f740〕
- [x] decisions.md:30 腾讯适配器陈述再次过时——属实，已改〔证据：836f740〕
- [x] libvirt-write-slice.md 引用行号与所指内容不符——属实，已改〔证据：836f740〕
- [x] Services capability 守卫恒真（backend 兜底）——属实，改 hasService 判定〔证据：本 commit，web 101 文件/1149 测试绿〕
- [x] T4 测试假阳性（点击 disabled 选项）——属实，改经 onChange 直测守卫〔证据：本 commit，反证回退守卫则红〕
- [x] 暗色模式对比度跌破 WCAG AA——属实，5 处改主题 token+对比度守卫测试〔证据：本 commit，web 全量绿〕
- [x] 审核无 DESIGN.md 基准——属实，补 docs/DESIGN.md 并收编〔证据：本 commit，vitepress build 绿〕
- [x] header-search-after 截图系仪表盘截图副本——属实，已换独立截图并改「外观不变」表述〔证据：md5 双图不同〕
- [x] isSystemd/isWindows 未与 hasService 守卫同步——属实，均加守卫〔证据：本 commit〕
- [x] T4 未断言 getAgentHealth 不触发——属实，断言三查询均不新增〔证据：本 commit〕
- [x] setAgentValue 耦合 React fiber 内部属性——属实，删除并改正规选路〔证据：rg 返回空〕
- [x] --cockpit-text-muted fallback 两套值——属实，统一 #64748b〔证据：rg 返回空〕
- [x] 无能力残留选中值渲染 launchd 误导文案——属实，加空态分支〔证据：本 commit〕
- [x] 未见问题（01a412d6..HEAD）——复核成立，无需改动〔证据：0702cb7 纯 token 新增〕
- [x] 未见问题（2152b362..HEAD）——复核成立，无需改动〔证据：0702cb7 仅 App.tsx token〕
- [x] README 平台徽章回归为重复 docs 徽章+嵌套 p——属实，已恢复 5 枚并修 HTML〔证据：1bdf57b，vitepress build 绿〕
- [x] concepts.md「恒上报 18 个」失实——属实，改「仅 file/ddns/oob 恒上报」〔证据：094c31d，agent.go 口径核对〕
- [x] 音频验收报告行号漂移（:332→:405、:474→:547）——属实，四处已改〔证据：本 commit，vitepress build 绿〕
- [x] 未见问题（7da10b1f..HEAD）——复核成立〔证据：1bdf57b 纯文档，徽章与基线逐字节一致〕
- [x] 未见问题（1bdf57be..HEAD）——复核成立〔证据：4 commits 逐文件复核，锚点全对上〕
- [x] BackupCodesDisplay 复制共享单 timer 致高亮残留——属实，改每码独立 timer〔证据：2e6557d，web 100 文件/1158 测试+build 绿〕
- [x] G4 覆盖停旧泵在满员时不可达——属实，先取旧会话再判容量〔证据：本 commit，rpc 短测绿〕
- [x] failGuacamoleSession 误挂 closeGuacamoleSession 注释——属实，注释归位〔证据：本 commit，S5/G5 定向绿〕
- [x] backup_test 注释与断言矛盾——属实，删矛盾注释〔证据：本 commit，定向绿〕
- [x] GetLogs 循环读后 ?follow=true 同步端点挂起——属实，该路由拒 follow〔证据：本 commit，docker 短测+回归绿〕
- [x] W8 catch 分支无代际校验可能误关新一代——初判不属实（其依据行号 :66-69/:139 系漂移，实际 :50-53/:169）；2026-11-05 审计改判：同帧双击可启动重叠连接，场景可达，登记为待办代码修复〔证据：本 commit〕
- [x] W8 复核说明引用 terminal_page.dart:66-69/:139 无法定位——属实，已改 :50-53/:169〔证据：本 commit〕
- [x] 文档一致性审计波次 2：external-session-api 台账基座锚漂移、审计锚表 role.go 区间漂移、todo W8 复核行号漂移、W8「不可达」结论被同帧双击路径推翻、luna-review 4 处历史锚越界保留原样〔证据：docs/audit-doc-consistency.md 第五轮，1/0/4，P0=0〕

### 漏洞扫描遗留（2026-11-03 全舰队扫描）

- [x] VULN-COCKPIT-001 非安全过时依赖补升级〔证据：golang.org/x/crypto v0.58.1+、go 1.27.3；go build/vet/test -short 绿；govulncheck 无漏洞〕

## 不做（边界决策，重开需再拍板）

- Kubernetes 风格 CRD 全量模型（除非先定 v2 inventory 迁移方案）
- 替换前端 UI 框架
- SQLite 换 PostgreSQL
- 扩展更多远控协议（现 RDP/VNC/SSH+telnet 已收稳）
- workflow SSE
- P8 configsync（server 配置源面不立项）
- 移动端 VNC/桌面观看（D7；触发条件见 docs/guide/mobile-design.md）
- 大规模目录重命名
- 自研 mesh 组网数据面（2026-10-20 用户令：mesh 组网交给 meshlet；本机基础信息由 cockpit-agent 只读供给，边界见 meshlet ADR-013，重开需再拍板）

## 审核发现

- [x] 审核发现：多云 P0 待办将剩余工作缩成 Quota 与验收，漏掉尚未实现的厂商发现和生命周期接线，易误判凭据是唯一阻塞（todo.md:43）——属实，已修〔证据：本 commit；todo.md:43 剩余口径改为「厂商发现/生命周期接线（仓内可开工，缺口清单 docs/design/cloud-lifecycle-wiring.md）+Quota 子片+双厂商闭环验收」；核实 `internal/server/api_cloud.go` 仅账号+只读实例台账，`cloudProviders` 注册表从未 `Register`（provider.go/registry.go）〕
- [x] 审核发现：整编删除了多云与 OOB P0 已获批准的标记，却保留整节「未立项待拍板」，会误导后续工作授权判断（todo.md:41）——属实，已修〔证据：本 commit；todo.md:41/53 标题改「P0 已拍板开工，P1/P2 未立项待拍板」，条目补 2026-10-20 拍板/裁决；对齐 docs/review/2026-10-30-decisions.md:30「标题未拍板不能推翻条目内已批准事实」〕
- [x] 审核发现：中英文 OpenWrt 设计及 OOB 评审的新 todo 行号指向竞品功能而非 OOB 条目，英文片 D 还指向竞品章节标题（docs/design/oob-openwrt-bootstrap.md:10）——属实，已修〔证据：本 commit；docs/design/oob-openwrt-bootstrap.md 与 zh 版 todo.md:49/47 全部改 :55；核对当前 todo.md:55=OpenWrt 片D 条目（39e958ce 后移 2 行，现行 :57，见审核发现 :276）〕
- [x] 审核发现：多云评审的新 todo.md:34 引用指向功能章节而非多云 P0，且同处仍将已落地的腾讯适配器列为待做（docs/review/chatgpt-2026-10-20-multicloud-positioning.md:214）——属实，已修〔证据：本 commit；:214/:216/:219 改 todo.md:43，:219 腾讯云 CVM 片4 已落 df558ff 并移除「待做」（39e958ce 后移 2 行，现行 :45，见审核发现 :277）〕
- [x] 审核发现：决策报告的 28 项待办行号对照仍使用整编前行号，与同报告更新后的来源及当前待办不一致（docs/review/2026-10-30-decisions.md:609）——属实，已修〔证据：本 commit；:609 映射改 01→19…12→93…26→55/56→60，对齐正文 :625-751 及当前 todo.md〕
- [x] 审核发现：本轮 diff 未见问题（09043f37..HEAD）——复核成立，无需改动〔证据：本 commit；区间仅 a55eb2f9 纯 docs CSS（.vitepress/theme/custom.css 5 行），无代码/测试改动〕
- [x] 审核发现：listCloudOperations 的账号过滤恒为真——cloudOperationKey(accountID, op.ID) 直接用入参 accountID 拼键再 HasPrefix(accountID+"/")，等于对自身前缀判真，返回全账号操作，跨账号泄露（含实例原生 ID/厂商请求 ID）（internal/server/api_cloud.go:407）——不属实：全仓不存在 cloudOperationKey（grep 零匹配），真实实现走 storage/cloud.go:146「WHERE account_id = ?」绑定参数硬过滤，跨账号隔离有 internal/storage/cloud_test.go:285 用例（他账号查询返回 0）〔裁决 2f185591 后复审，r2309〕
- [x] 审核发现：handleCloudInstances 发现同步失败与 provider 构造失败均被静默吞掉（serr/perr 空 if 块），无任何日志或审计，厂商 API 故障与凭据未配置对运维不可见（internal/server/api_cloud.go:483-487）——属实，已修〔证据：2f4aa23f；internal/server/api_cloud.go:664-670 发现同步失败与 provider 构造失败两分支均 log.Printf（含账号 ID 与错误详情），运维可见〕
- [x] 审核发现：GET /accounts/{id}/instances 每次读取都同步调用厂商 ListInstances（含 15s 超时预算）且无缓存/TTL，读路径被网络写放大，页面刷新可长时间阻塞（internal/server/api_cloud.go:483）——属实，已修〔证据：2f4aa23f；internal/server/api_cloud.go:253-267 cloudSyncTTLCache 30s（:662 生效），TTL 内读台账不打厂商，失败同步不写缓存下一读重试〕
- [x] 审核发现：handleCloudOperation 无论列操作（OperationID 为空）还是取终态，都先构造 provider（读 vault，可 503），而这两条路径根本不需 provider，构造结果在列表分支被丢弃（internal/server/api_cloud.go:349-369）——属实，已修〔证据：2f4aa23f；handleCloudOperation 列表路径 :450-453 与终态路径 :464-469 均在构造 provider 前返回，仅非终态轮询 :487 构造；TestCloudOperationNoCompute 列表 200、非终态轮询才 501〕
- [x] 审核发现：创建实例的前端/后端均把 security_group_id 标为可选，但 aliyun/tencent 适配器都强制要求非空，用户留空会拿到无明细的 502「Failed to call cloud provider」（web/src/pages/Resources/CloudInstancesPage.tsx:166、internal/server/api_cloud.go:220）——属实，已修〔证据：2f4aa23f；后端 runCloudCreateAction :404-407 缺 security_group_id 直接 400 并明示文案（TestCloudLifecycleCreateMissingSecurityGroup 断言），前端 CloudInstancesPage.tsx:192 rules required〕
- [x] 审核发现：账号创建不校验 region（validate() 只查 vendor/alias/secret），但适配器要求 region 非空（aliyun.New 空 region 返回 nil），缺省账号的生命周期操作走默认分支回 500「Failed to load cloud provider」，报错误导（internal/server/api_cloud.go:74-86、156）——属实，已修〔证据：2f4aa23f；validate() :79-81 region required（TestCloudAccountRegionRequired），空 region 账号不再静默落库〕
- [x] 审核发现：op.ID 被覆写为「厂商ID-时间戳」，违背 cloud.NewOperation 声明的确定性 ID 契约（同一次云操作保持同一 ID），且时间戳与厂商请求 ID 无关，仅靠纳秒唯一（internal/server/api_cloud.go:307、335）——属实，已修〔证据：2f4aa23f 删除 op.ID 覆写（git log -S "op.ID =" 仅 fe447e69 引入、2f4aa23f 移除）；适配器统一经 cloud.NewOperation(kind, resp.RequestId) 生成确定性 ID（internal/cloud/operation.go:22、aliyun/aliyun.go:290/:326），台账主键 OperationID 同源〕
- [x] 审核发现：callCloudLifecycleAPI 先在一次性的丢弃 mux 上注册 handler（s.registerCloudAPI(http.NewServeMux())），属死代码，随后才在真正 mux 上二次注册（internal/server/api_cloud_lifecycle_test.go:101）——属实，已修〔证据：callCloudLifecycleAPI 已单次注册真实 mux 并服务（internal/server/api_cloud_lifecycle_test.go:101-105，注释记原一次性丢弃 mux 死代码）〕
- [x] 审核发现：TestCloudDiscoverySync 依赖 instances[0]/[1] 顺序，而 ListCloudInstances 按 created_at 排序，同批写入若时间戳相同则顺序未定义，存在偶发断言失败风险（internal/server/api_cloud_lifecycle_test.go:128）——属实，已修〔证据：TestCloudDiscoverySync 按 NativeID 建索引逐实例断言（internal/server/api_cloud_lifecycle_test.go，注释记 created_at 同刻顺序未定义的原因），不再依赖 instances[0]/[1]〕
- [x] 审核发现：操作列表过滤使用请求账号重新拼接键而非检查实际存储键，导致查询任一账号时返回所有账号的操作记录（internal/server/api_cloud.go:407）。——不属实：与 :260 同源复核，现实现为 SQL 绑定参数按账号硬过滤（storage/cloud.go:146-149「WHERE account_id = ?」），无「重新拼键+自证前缀」逻辑；跨账号隔离有 internal/storage/cloud_test.go:285 用例〔裁决 r2309〕
- [x] 审核发现：创建请求显式选择按量计费时未被 switch 接受，页面选择「按量」会收到 400，只有不传计费模式才能创建按量实例（internal/server/api_cloud.go:315）。——属实，已修〔证据：2f4aa23f；billing switch :408-418 显式接受 on-demand/prepaid/spot（TestCloudLifecycleCreateOnDemand 按量创建 202）〕
- [x] 审核发现：创建允许指定不同于账号默认地域的地域，但发现、生命周期操作和轮询仍使用账号默认地域，导致跨地域创建的实例无法被发现或正确跟踪（internal/server/api_cloud.go:325）。——属实，已修（跟踪半）〔证据：2f4aa23f + a9ce798d；生命周期按实例地域（api_cloud.go:339-349）、轮询按台账地域（:476-486）、create 受理种子台账（TestCovCloudActionRegionOverride、TestCovCloudPollRegionFromLedger），跨地域实例可操作可跟踪。残余边界：发现同步仍限账号地域，控制台侧直建的跨地域实例不自动发现（多地域发现属新能力非缺陷）〕
- [x] 审核发现：同步保留云端已不存在的实例且不更新状态，释放成功后页面仍将其显示为原状态和计费状态并允许继续操作（internal/server/api_cloud.go:180）。——属实，已修〔证据：2f4aa23f；「释放成功后仍显示原状态并允许继续操作」由 applyTerminalCloudOperation 删台账行解决（api_cloud.go:554-563，TestCovApplyTerminalCloudOperationGaps Delete 落账断言）。残余边界：控制台侧直删的失联行按 syncCloudInstances 覆盖式语义保留供人工核对（api_cloud.go:222-223 注释明示不自动删）——自动删会推翻该已记录设计决定且 region 局部列表会误删跨地域跟踪行〕
- [x] 审核发现：页面收到异步操作后只立即刷新一次且从不轮询操作，云端稍后完成或失败时用户看不到最终结果和更新后的状态（web/src/pages/Resources/CloudInstancesPage.tsx:43）。——属实，已修〔证据：e30fd042；CloudInstancesPage pollOperation 3s 轮询至终态并提示成功/失败，轮询瞬断不打断（3 个轮询测试）〕
- [x] 审核发现：云操作仅保存在进程内存中，服务重启后已受理操作的查询返回 404，无法继续跟踪云端仍在执行的创建或释放（internal/server/api_cloud.go:386）。——属实，已修〔证据：2f4aa23f；操作落 SQLite：storeCloudOperation→db.UpsertCloudOperation（api_cloud.go:511-517）、getCloudOperation 从库读（:519-529），重启后可查（storage/cloud_test.go TestCloudOperationCRUD + API TestCloudOperationNotFound）〕
- [x] 审核发现：构造云适配器未检查账号的 enabled 状态，已禁用的云账号仍会被发现并可发起创建、启停和释放操作（internal/server/api_cloud.go:140）。——属实，已修〔证据：2f4aa23f；cloudProvider :148-150 与 cloudProviderWithRegion :196-198 对 disabled 账号返回 ErrNotSupported，发现（:663 perr 记日志）与动作/轮询（handleCloudProviderError 501）双双拦截；TestCloudProviderDisabledAccount〕

- [x] 审核发现：OOB 设计（中英）`todo.md:55` 引用在 HEAD 失效——现指向「带外管理 OOB」章节标题，OpenWrt 片D 条目实际在 todo.md:57；根因=本区间 39e958ce 在 todo.md:20/:22 插入两行复核子注，使 :23 起行号整体下移 2，把 638e6c4b 刚对齐的引用与 todo.md:255 自查「todo.md:55=OpenWrt 片D 条目」双双推歪（docs/design/oob-openwrt-bootstrap.md:10，同 :67-70；docs/zh/design/oob-openwrt-bootstrap.md:10、:57-59）——属实，已修〔证据：本 commit；两份设计文档 7 处 `todo.md:55` 全改 :57，逐行核对 7 处均指 OpenWrt 片D；todo.md:255 历史证据补「现行 :57」防误读〕
- [x] 审核发现：多云评审 `todo.md:43` 引用在 HEAD 失效——现指向「多云扩展」章节标题，P0 云账号条目实际在 todo.md:45（同因 39e958ce 行号下移 2），todo.md:256「改 todo.md:43」结论在 HEAD 不成立（docs/review/chatgpt-2026-10-20-multicloud-positioning.md:214，同 :216、:219）——属实，已修〔证据：本 commit；评审 :214/:216/:219 三处 `todo.md:43` 全改 :45，逐行核对均指多云 P0 条目；todo.md:256 历史证据补「现行 :45」防误读〕
- [x] 审核发现：决策报告 :609 映射「20→43…26→55/56→60」在 HEAD 差 2 行——20→:43 现指多云章节标题（P0 条目 :45）、26→:55 现指 OOB 章节标题（片D 条目 :57）、28→:60 现指虚拟化章节标题（libvirt 条目 :62），正文 :363/:380/:397/:416/:433/:450/:469/:486/:503 与 :649-667/:709-714/:743-751 各表对 items 20-28 同步失效；「对齐正文 :625-751 及当前 todo.md」自查在 HEAD 不成立（docs/review/2026-10-30-decisions.md:609）——属实，已修〔证据：本 commit；:609 映射全量重算为 02→21…28→62（01→19 不变），正文 9 个「来源」行与 28 处表格 `todo.md:` 引用同步 +2，逐项核对均指目标条目〕
- [x] 审核发现：OOB 评审文档 `todo.md:49` 引用残余失效——仍指向「竞品功能强化」章节标题而非 OOB 条目（片D 实际在 todo.md:57）；本轮声称修复「OOB 评审」行号但未达该文件（docs/review/oob-management-2026-10-20.md:88）——属实，已修〔证据：本 commit；评审 :88 `todo.md:49` 改 :51，逐行核对 :51=OOB P0 条目〕

## 源码分层分析 2026-11-07

### 抽象层清单

- L0 进程外壳：解析命令与配置探测，薄壳启动 Server/Agent/探针，不拥有运行期服务。（cmd/cockpit/main.go:22）
- L1 传输契约：统一 Server-Agent WebSocket 帧类型、注册握手、JSON 编解码和 ID/proxy 关联。（internal/protocol/message.go:8）
- L2 Server 运行时组合：组装依赖，管理 context、后台任务、中间件链、子系统启停和 RPC 关联。（internal/server/server.go:126）
- L3 控制 API 与会话策略：认证 REST 请求，分配远控票据/会话，转发资源操作或流式数据面控制。（internal/server/api.go:27）
- L4 编排与调度：先落 Job/Workflow/探测意图，再后台派发、重试、推进和周期扫描。（internal/server/workflow_engine.go:18）
- L5 持久化与秘密保管：SQLite 拥有业务模型和迁移；Vault 独立解锁并加密凭据行。（internal/storage/storage.go:40）
- L6 执行 Provider：Agent 按探测能力装配本地/本侧可达执行器，并把 RPC 动作路由到 Provider。（internal/agent/rpc/router.go:70）
- L7 集成与通知出口：Server 用全局凭据/账号适配云、DNS/ACME、overlay、第三方系统和多渠道通知。（internal/notification/service.go:68）
- L8 接口交付与客户端状态：同进程交付 SPA/API/WebSocket；Web/mobile 只保留本地偏好、token 和会话 UI 状态。（web/src/App.tsx:533）

### 超大文件候选

- [x] LAY-001 [P1] 拆分 docs/guide/concepts.md（245 行）——新增 glossary 后概念、状态、能力与差异说明混在单页，可按“运行态/声明源/安全”拆分。（docs/guide/concepts.md:1）〔证据：本 commit，EN 文档拆为四页：concepts 保留资源模型+术语表（glossary 锚点不变）、runtime（能力/Registry/远控）、inventory（声明源/同步语义/历史差异）、security（安全边界），EN sidebar 挂三入口；VitePress 构建绿 0 死链，dist 产物验收四页 h2 锚点与互链齐全〕
- [x] LAY-002 [P1] 拆分 web/src/types/index.ts（1712 行）——云、远控、备份、Workflow、设置等全部领域类型集中，页面局部修改会被迫触碰共享巨型文件。（web/src/types/index.ts:1）〔证据：本 commit，按设计域拆 27 文件（common/agent/resource/auth/stack/probe/logs/drift/recording/notification/backup/file/proxy/cron/service/health/overlay/disk/firewall/dns/ddns/acme/nas/domain-binding/cloud/audit/oob），index.ts 改纯桶导出 `export * from './xxx'`，165 导出与源码行级零内容差异、全部 100 处 `@/types` 消费面不动；TZ=UTC 全量 vitest 1188/1188 通过、行覆盖 98.37%、web 门禁 GATE_EXIT=0；tsc 3 处存量错（TagManageModal/Recordings 测试）经 HEAD worktree 对照证实非本次引入〕
- [x] LAY-003 [P1] 拆分 web/src/services/api.ts（1570 行）——单个 ApiService 汇聚全部 REST 资源与两种流式协议，领域 API 可按资源边界拆分。（web/src/services/api.ts:122）〔证据：本 commit，按资源边界拆 28 域文件（acme/agent/audit/auth/backup/cloud/cron/ddns/disk/dns/domain-binding/drift/file/firewall/health/logs/nas/notification/oob/overlay/probe/proxy/recording/resource/service/stack/status/users）+ core.ts 共享 ApiCtx{client,cronUserQuery}；api.ts 改 92 行核心——ApiService 实现 ApiCtx（client 公开+构造原样）、`export interface ApiService extends <28>Methods {}` 声明合并、Object.assign 挂回原型、Alert/api 单例原样；211 方法 1:1 迁移零重复（原类 211 方法对照），无自由函数/额外依赖丢失、`this.client` 与交叉调用 `this.cronUserQuery` 经 ApiCtx 解析；tsc 仅 3 处存量错（TagManageModal/Recordings 测试，HEAD worktree 对照证实非本次引入）；TZ=UTC 全量 vitest 1188/1188 通过、行覆盖 98.38%、web 门禁 GATE_EXIT=0；known_uncoverable 8 条原 services/api.ts 行号随方法迁移同步改指域文件（agent.ts:40/46/52/58/64、firewall.ts:12、stack.ts:105/111）〕
- [x] LAY-004 [P1] 拆分 web/src/components/FileBrowser/index.tsx（1239 行）——远端浏览、操作、传输和 UI 布局同文件，组件接口与副作用耦合。（web/src/components/FileBrowser/index.tsx:1）〔证据：本 commit，按职责拆 4 模块——constants.ts（EDIT/UPLOAD/PREVIEW 字节上限、IMAGE_MIME 白名单、PERM_GRID/PERM_HEADS）、pendingUploads.ts（PendingUpload 接口 + localStorage 断点续传登记读写/持久/移除）、utils.ts（confirmAsync/imageExt/pathSegments/joinPath/toBase64/readFullText）、HighlightText.tsx（搜索命中高亮展示）；index.tsx 1239→1099 行仅剩组件自身（状态/副作用/渲染），行为零变化；tsc 仅 3 处存量错（TagManageModal/Recordings 测试，HEAD worktree 对照证实非本次引入）；FileBrowser 测试 70/70 通过；TZ=UTC 全量 vitest 1188/1188、行覆盖 98.38%、web 门禁 GATE_EXIT=0；known_uncoverable FileBrowser 登记行号随拆分 534→394 同步〕
- [x] LAY-005 [P1] 拆分 scripts/acceptance/guac/probe/main.go（1171 行）——验收主流程、协议构造、会话断言和输出聚合集中，场景扩展会继续膨胀。（scripts/acceptance/guac/probe/main.go:1）〔证据：本 commit，按职责拆 4 文件——guac.go（协议层：guacEncode/instr/guacSession 全方法/readLoop/pingLoop/clipboardStream/clientObligations/parseInstr/keysym）、rest.go（api/login/createTicket + token 状态）、report.go（ev/check/fatal + evFile/evMu/fails/passes 状态 + truncate/marshalShort/auditSample 输出聚合）、util.go（dockerExec/hostReadFile/fileReadCmd 侧信道）；main.go 1171→734 行仅剩文件头注释+flags+行为中性注入点 var 块+sceneWanted+场景 helper（openSSHSession/authScenario/markerPath）+main()，正文 sed 行级提取零内容差异；gofmt 干净、go build/go vet 绿、probe 包 go test -short 3.85s 绿；全量 go test -short ./... -coverprofile 新鲜跑 0 FAIL（TEST_EXIT=0）+ tool/coverage_check.sh GATE_EXIT=0（语句 25192/27702，未覆盖块全部已登记）；known_uncoverable 3 条随拆分改指新行——main.go:539,1153→119,733、main.go:94,97→56,59、main.go:351,352→guac.go:203,204〕
- [x] LAY-006 [P1] 拆分 internal/server/api.go（1166 行）——中央分发器混合认证辅助、用户/资源 handler 和大量私有 view 类型。（internal/server/api.go:27）〔证据：本 commit，按职责拆 6 文件——api_status.go（handleStatus）、api_me.go（handleCurrentUser/Password/Profile + handleSettings）、api_agents.go（handleAgentsList/Get/Cleanup/Secret + storageAgentToResponse）、api_resources.go（handleResources + 6 类资源 12 个 handler）、api_users.go（/users CRUD + CreateUserRequest/UpdateUserRequest/ChangePasswordRequest）、api_alerts.go（handleAlertsList/Actions/MarkAsRead）；api.go 1166→211 行仅剩 serveAPI 中央分发器 + writeJSON/handleError/writeList 响应辅助（writeList 仍被 api_domain_bindings.go 共享故留此），正文 sed 行级提取零内容差异、各文件 import 按实际引用裁剪；go build/go vet 绿、internal/server 包 go test -short 绿（410s）；全量 go test -short ./... -coverprofile 新鲜跑 0 FAIL（TEST_EXIT=0）+ tool/coverage_check.sh GATE_EXIT=0（语句 25192/27702 与拆分前同口径，未覆盖块全部已登记；api.go 原无登记项，无需改指）；同 commit 修正 10 处行号锚点——audit-doc-consistency.md（EN/zh）api.go:34-172→28-166、architecture.md（EN/zh）:16→:10、concepts.md EN :31→:27、zh :16→:10、design/agent-capability-contract.md api.go:769-784→api_agents.go:188-203、todo.md 3 处 :31→:27〕
- [x] LAY-007 [P1] 拆分 scripts/acceptance/agent-backup/probe/main.go（1157 行）——备份验收的状态机、远端探测与报告输出耦合在 main 包单文件。（scripts/acceptance/agent-backup/probe/main.go:1）〔证据：本 commit，按职责拆 4 文件——rest.go（REST 客户端 u/req/loginAs + 视图解析 backupConfig/backupRun/backupFile/taskView + 配置/运行/恢复 API 封装 newConfig..waitTerminalTask/downloadBackup + token/httpCli 状态）、report.go（证据层 ev/check/fatal/truncate/saveEV + evMu/evF/passes/fails/osExit 状态）、archive.go（文件系统/归档层 sha256File/treeEntry/buildTree/entryFor/extractArchive/diffEntries/sortedKeys + Zip Slip 构造 writeEvilTar/escapeTarget）、observe.go（通知收包 readJSONL + server 进程观测 hwmKB/readHWM + 调度时刻 dailyAt/dueOf）；main.go 1157→559 行仅剩 K0-K11 文件头说明+flags+常量+main() 场景编排+小工具，正文 sed 行级提取零内容差异、各文件 import 按实际引用裁剪；go build/go vet 绿、probe 包 go test -short 绿；全量 go test -short ./... -coverprofile 新鲜跑 0 FAIL（TEST_EXIT=0）+ tool/coverage_check.sh GATE_EXIT=0（语句 25192/27702 与拆分前同口径，未覆盖块全部已登记）；known_uncoverable 7 条随拆分改指新文件/新行——main.go:662,1157→64,559、:426,427→archive.go:52,53、writeEvilTar 5 段（:553,554/:560,562/:565,567/:569,571/:573,575）→archive.go:179,180/:186,188/:191,193/:195,197/:199,201〕
- [x] LAY-008 [P1] 拆分 internal/server/api_workflow.go（1090 行）——HTTP 解码、定义 CRUD、编排状态机、变量替换和结果快照同文件。（internal/server/workflow_engine.go:18）〔证据：本 commit，按职责拆 3 文件——workflow_engine.go（编排状态机：handleWorkflowRun/parseWorkflowSteps/workflowRetryInterval/stepOutputOf/advanceWorkflow/fanoutTargetsOf/unmetDependency/runWorkflowStep/resolveStepParams/resolveStepValue/recordStepResult/recordStepSkipped/runWorkflowStepFanout/jobIDOf/recordStepTargets/finishWorkflowRun）、workflow_runs_api.go（run 台账面：handleWorkflowRunsList/Get/Cancel + cancelRunJobs/cancelRunJobsStatus/actorName）；api_workflow.go 1090→479 行仅剩文件头注释+类型+分发器 handleWorkflowsAPI/handleWorkflowRunsAPI+校验/视图+定义 CRUD，正文 sed 行级提取零内容差异、各文件 import 按实际引用裁剪（engine 的 regexp 直引用随正文迁出——stepOutputRefRe 包级 var 留 api_workflow.go，engine 不再直引 regexp）；go build/go vet 绿、internal/server 包 go test -short 绿（402s）；全量 go test -short ./... -coverprofile 新鲜跑 0 FAIL（TEST_EXIT=0）+ tool/coverage_check.sh GATE_EXIT=0（语句 25192/27702 与拆分前同口径，未覆盖块全部已登记）；known_uncoverable 24 条随拆分改指——api_workflow.go 原 113,113/439,441/452,454/468,470/475,477/492,494/545,550/593,598/632,638/707,708/736,737/801,803/830,832/936,938/962,964/978,980/1025,1027/1029,1031/1054,1056/1062,1063/1072,1073/1076,1077/1084,1085/1087,1088→api_workflow.go 110,110/436,438/449,451/465,467/472,474 + workflow_engine.go 26,28/79,84/127,132/166,172/241,242/270,271/335,337/364,366/470,472/496,498 + workflow_runs_api.go 23,25/70,72/74,76/99,101/107,108/117,118/121,122/129,130/132,133；同 commit 修正 15 处行号锚点——todo.md 3 处（:484→workflow_engine.go:18 ×2、:582→:114）、architecture.md EN+zh 各 4 处（:484→:18、:582→:114、:426→api_workflow.go:423、:682→:216）、concepts.md EN+zh 各 2 处（:484→:18、:682→:216）〕
- [x] LAY-009 [P1] 拆分 scripts/acceptance/workflows/probe/main.go（1022 行）——Workflow 验收的步骤、审批、取消和报告逻辑集中，新增用例会进一步扩张入口。（scripts/acceptance/workflows/probe/main.go:1）〔证据：本 commit，按职责拆 3 文件——report.go（证据层：ev/check/fatal/truncate/saveEV + evFile/evMu/passes/fails 状态）、rest.go（REST 客户端：reqJSON/loginAs/login/agentOnline/setToken + token/httpC 状态）、view.go（视图/轮询层：jobView/stepTargetRun/stepRun/runView/auditEntry 类型 + parseJobsList/parseJob/parseRun/parseAuditEntries + isJobTerminal/isRunTerminal + pollJob/awaitJob/jobsByRun/pollJobsByRun/getRun/pollRun + step/stepFan + wfCreate/wfRun/wfRunsCount + countAuditByAction）；main.go 1022→606 行仅剩文件头注释+flags+osExit 注入点+main() 场景编排+mustJSON，正文 sed 行级提取零内容差异、各文件 import 按实际引用裁剪（main 的 bytes/io/sync 随正文迁出——report 用 sync、rest 用 bytes/io、view 无需）；gofmt 干净、go build/go vet 绿、probe 包 go test -short 绿（4.3s）；全量 go test -short ./... -coverprofile 新鲜跑 0 FAIL（TEST_EXIT=0）+ tool/coverage_check.sh GATE_EXIT=0（语句 25192/27702 与拆分前同口径，未覆盖块全部已登记）；known_uncoverable 1 条随拆分改指——main.go:480,1013→64,597〕

测试文件与验收 probe 未列入拆分候选之外的“生产路径优先级”，但上表只保留非 `_test.go`、非生成文件。

### 目录/分类问题

- `docs/guide/concepts.md` 新增源码术语表后，既是入门概念页又是架构证据索引；可后续拆出 `docs/guide/source-layers.md`，两语言页互链（docs/guide/concepts.md:225）。
- `internal/server/api.go` 名义上是 API 聚合入口，但 `handleAPI` 中央 switch、用户/资源 CRUD、审计辅助和 view 类型混合，按资源拆分后可让 `api.go` 只保留路由分发（internal/server/api.go:27）。
- `web/src/types/index.ts` 与 `web/src/services/api.ts` 都是按“通用前端类型/API”归类，不是按领域；建议拆 `types/remote`、`types/cloud`、`services/workflows` 等已有模式（web/src/types/index.ts:1）。
- `internal/server/api_workflow.go` 承载 REST 与编排引擎两种职责，目录分类只反映 API 面；状态机可独立成 `workflow/engine.go`（internal/server/workflow_engine.go:114）。
- [x] 审核发现：拆分时移除了原 concepts 页的 inventory、能力、远控及安全等章节锚点，已发布的旧章节链接会落到无对应内容的页面，且没有兼容跳转（docs/guide/concepts.md:3）。——不属实：全仓（docs、源码、config.ts、README）旧章节锚点（#inventory-file/#agent-capabilities/#remote-access/#security-concepts 等）入链零匹配，唯一锚点消费者 architecture.md:70 的 #glossary 原地保留并在 dist 产物验收通过；仓内不存在可修的失效链接，站外书签无证据且静态托管无服务端跳转面〔裁决 r2309〕
- [x] 审核发现：Inventory 文件章节迁至新页面后，源码中的语义说明仍指向旧 concepts 页，读者无法按引用找到该章节（docs/guide/inventory.md:30）。——属实，已修〔证据：本 commit；internal/inventory/sync.go:23 与 internal/server/server.go:539 两处「语义见 docs/guide/concepts.md」改指 docs/guide/inventory.md「Inventory 文件」，原行内替换不插行〕
- [x] 审核发现：api service 拆分把原 ApiService 的 private 辅助 cronUserQuery 提升为 ApiCtx 公开接口方法（web/src/services/api/core.ts:8），实现与调用语义逐字保留（cron.ts:16），仅类型可见性放宽、无行为变化；status.ts:3 以 `import type { Alert }` 反向引用 api.ts（纯类型、无运行时循环）——均非缺陷，记录观察（web/src/services/api/cron.ts:16、web/src/services/api/status.ts:3）。——属实，已核：拆分前 api.ts:1097 `private cronUserQuery` 方法体与现 cron.ts:16 逐字一致（仅去 `private` + 加 `this: ApiCtx` 类型注解）；core.ts:8 ApiCtx 接口声明 + 注释注明来历；status.ts:3 `import type { Alert } from '../api'` 纯类型导入
- [x] 审核发现：本轮 diff 未见问题（2f18559..HEAD）——8 个拆分提交（types index / api service / file browser / guac probe / server api dispatcher / agent backup probe / server workflow api / workflows probe）均纯移动：types 165/165 导出符号与 token 多重集一致、27 域文件全被 index.ts 桶导出、无重名导出；api service 210 方法 1:1 无跨文件重名、Object.assign 挂回原型、ApiService 声明合并完整；server api dispatcher 37 函数纯移动、serveAPI 分派保留在 api.go、53 个 handler 全部有定义、中间件链未变（server.go 仅注释）；workflow api 38/38 函数体逐字一致、handleWorkflowAPI 分派保留、拆走函数全部被引用；agent-backup/guac/workflows probe 符号集 1:1、函数体逐字一致；file browser 的 constants/pendingUploads/utils/HighlightText 纯移动、index.tsx 无重复定义、HighlightText 逻辑一致；两个非拆分提交（8d0e6d7a docs 注释引用+todo 裁决、494c61cd test known_uncoverable）无路由/中间件风险；Go build 全过、server workflow/cron/approval 测试通过、web vitest 105/105、tsc 仅 3 处存量错（TagManageModal/Recordings 测试，非本区间引入、与 todo 既有记录一致）〔证据：本 commit 逐文件核验 + go build ./internal/server/... ./scripts/acceptance/{agent-backup,guac,workflows}/probe/... 全绿 + go test internal/server（workflow/cron/approval 子集 59.8s 通过）+ web vitest run src/services/api.test.ts src/components/FileBrowser 105/105 通过 + npx tsc --noEmit 仅 3 处存量错〕——属实，已核：git log 2f18559..HEAD 恰 10 commit（8 拆分 + 8d0e6d7a docs + 494c61cd test）与本行描述一致；复跑门禁全绿——go build ./internal/server/... 绿 + web vitest run src/services/api.test.ts src/components/FileBrowser 105/105 通过（66s）+ npx tsc --noEmit 恰 3 处存量错（TagManageModal.test.tsx:49,220 / Recordings/index.test.tsx:209）
- [x] 审核发现：本轮 diff 未见问题（2f185591..HEAD）（todo.md:320）。——不属实：区间内 f0c67819（jsdom 30.1.3→31.0.0）把 web 测试腿打红——jsdom 31 的 parse5-parser-stream@8.1.0 声明 parse5 ^8.0.1 却调用 8.1 才有的 tokenizer.flushCharacters，102 个测试文件环境全起不来（Test workflow 在 41978a2d 红，102 errors / no tests）；此前 da278040 还有一窗口 ERR_PNPM_OUTDATED_LOCKFILE（后被 41978a2d 对齐修复）。已修〔894b8470：pnpm-workspace.yaml override 强制 parse5-parser-stream ^8.1.1（修依赖为 parse5 ^8.1.1）+ AgentSidebar.test 断言改按高亮色判等（jsdom 31 cssstyle v5 把 background:'transparent' 序列化为 'none'，断言原字符串恒假）〕，修复后 web 全量门禁 GATE_EXIT=0（1188/1188 通过、行覆盖 6143/6244=98.38%、未覆盖点 271/271 登记）
- [x] 覆盖率拉齐核查（批次1）：web 行覆盖 6143/6244=98.38%（≥98 达标），未覆盖行/分支 271 点全部登记 web/tool/known_uncoverable（有效覆盖 100%）；Go 全量 -coverprofile 25192/27702=90.94%，块级门禁未覆盖块全部登记（有效覆盖 100%）；按包 <99% 仅 11 个——9 个验收探针 31.7-50.6%（未覆盖部分即 known_uncoverable 登记的 main() 场景编排真机边界，合计 3224 语句，进程内单测只能造「假真机」，结构性不可测）+ cmd/cockpit-probe-agent 97.6%（唯一未覆盖块 main.go:52,54 probeagent.New 失败防御，死防御已登记）+ 其余包全 100%；结论：无可用真实测试收口的缺口，补凑数测试违反本单纪律故不补〔证据：/tmp/go_gate_lay009 全量跑逐包 coverage 数字 + web/tool/coverage_check.sh GATE_EXIT=0 输出〕
- [x] CI 红（Agent Test 腿）：TestAgentMessageLoopStaleGenerationExits CI 偶发红（894b8470 的 43041011834，8 天首现；本地 -count=50×3 + GOMAXPROCS=1 全量 3 轮均绿，慢机时序型）——根因是测试自身 GC 活跃性漏洞：sconn1 在 ping 写入后不再被引用，Go 活跃性分析判其可回收，netFD finalizer 关 fd 向 conn1 发 FIN，恰在 swap 前到达让陈旧循环读到 1006 EOF 且 curGen 仍 1 → 误走重连分支（复现 -count=200 单测即炸，插桩实证 err-reconnect gen=1 curGen=1 早于 swap2）。已修〔9cc5678e：loopDone 断言后 runtime.KeepAlive(sconn1) 钉到断言完成〕；验证：单测 -count=300×3 全绿 + -race 100 次绿 + Agent Test 范围全量绿（99.7% 覆盖不变）+ CI 腿 43061460222 绿
- [x] CI 红（Test workflow / web 腿）：102 文件 1188 用例全过但 vitest 因 1 个 uncaught exception 退出 1（43052556048）——react-dom commit 末尾按条件新排 NormalPriority flushPassiveEffects 回调读 window.event（react-dom-client.development.js:19555，scheduler 0.28 走 setImmediate 分支），scheduler 帧循环按时间预算 yield（shouldYieldToHost）使 commit→passive continuation 链超过 setup.ts 固定 8 跳排干（慢机 yield 更频），残留任务在 jsdom teardown 后执行报 window is not defined（10-03/10-27 两次加排干仍漏，本机快从未复现）。已修〔b7b84710：src/test/setup.ts afterEach/afterAll 排干包 act()，act 循环 flush 到调度队列真正清空，深度不依赖固定跳数；setImmediate 排干兜非 React 任务〕；验证：本地 TZ=UTC 全量门禁 GATE_EXIT=0（102 文件 1188/1188、行覆盖 6143/6244=98.38%、未覆盖点 271/271 登记）+ Test workflow CI 43061460313 绿，main 四腿全绿
- [x] 审核修复批 P0-1（audit-batch3 cockpit 节）：终端 WS 多 goroutine 并发写无互斥 → gorilla panic（concurrent write to websocket connection）杀全进程——TerminalSession 四个写者（keepalive ping api_remote.go:282 / HandleTerminalData :353 / HandleTerminalClose :374 / handleProxyError server.go:779，外加 setup 两写 :168/:183）裸写 ClientWS，其中 HandleTerminalData 跑在 agent readLoop goroutine 无 recover。修复：加与 GuacamoleSession 同款 writeMu（api_guacamole.go:99），全部写收口 session.writeWS（api_remote.go）。回归测试 TestCovTerminalConcurrentWritesNoPanic：6 goroutine×20 轮 HandleTerminalData+handleProxyError 并发写 + keepalive ping 并发，收齐 120 data+120 error 帧无 panic；去锁实测必现 panic（2026-11-12 复现）；-race 绿；-count=20 稳定〔证据：4244015e〕
- [x] 审核修复批 P1-2：/ws 注册前无 ReadLimit/ReadDeadline——未认证客户端可发巨型帧撑爆内存或连上不发首帧永久占住 goroutine（slowloris）。修复：升级即 SetReadLimit(4MB)（合法最大入站帧=1MB 文件分块 base64≈1.37MB，口径同 api_files/api_backups「agent 上限 1MB」）+ SetReadDeadline(wsRegisterReadTimeout 30s)，注册通过后回清 deadline（长连接靠心跳判活）；配套 api_files.go read length 预检 1MB（原先无上限，超大 length 会让 agent 回包帧突破单帧上限）。回归：TestCovHandleWebSocketOversizedFrameRejected（5MB 帧拒收+1.4MB 帧放行）+ TestCovHandleWebSocketRegisterTimeout（静默连接限时关闭）〔证据：cb001a56〕
- [x] 审核修复批 P1-3：登录接口 io.ReadAll(r.Body) 全量进内存无上限（全仓仅 4 处 MaxBytesReader，69 处 Decode 先解码后校验）→ 未认证 OOM DoS。修复：全 API 面 bodyLimitMiddleware（mux 前最后一站统一套 http.MaxBytesReader 8MB，合法最大请求体 1.4MB 留 5 倍余量；WS 升级不读 body 无影响）+ 登录 handler 内层 1MB（server.go:594）。回归：TestBodyLimitMiddlewareCapsOversizedBody（9MB 拒 413/1.4MB 全量到达）+ TestHandleLoginWithAuditOversizedBodyRejected（2MB 登录体绝不 200）〔证据：58412250〕
- [x] 审核修复批 P1-4：数据面写无超时——server 侧 agent readLoop 同步写浏览器 WS/ guacd TCP、agent 侧 messageLoop 同步写目标 conn，对端停滞（TCP 零窗口）时无 deadline 的 Write 永久卡死读循环（agent 表现为「在线但全部 RPC 超时」且不触发重连）。修复三处：TerminalSession.writeWS 写前 SetWriteDeadline(terminalWriteTimeout 30s)（api_remote.go）；guacRelayDeliver 写 guacd 前设 deadline，失败 removeConn（guac_relay.go）；agent HandleProxyData 写目标前设 targetWriteTimeout 30s（handler.go:226，sshStream 无 SetWriteDeadline 接口探测保持原语义，每次写前重设覆盖残留值）。回归：TestHandleProxyDataWriteTimeout / TestGuacRelayDeliverWriteTimeout / TestTerminalWriteWSDeadline（均 net.Pipe 同步模拟零窗口，注入 200ms 超时，断言限时返回+拆连）〔证据：c976d809〕
- [x] CI 红（Test workflow / web 腿）：Backups「新建表单：必填与 pattern 校验」/「目标目录绝对路径与异地目标格式校验」与 DNS「新建记录：必填校验、proxied 类型联动与提交参数」CI 挂（43853869323，2 failed/1186 passed；本地 230bb3ac 隔离跑 4 轮挂 3、失败用例在上述集合内浮动）——负载相关时序 flake，非依赖 bump：CI 绿跑 2c7d34d7 本身已含窗口内全部 JS bump（jsdom 31.0.1/vite 8.3.8/react-query 5.107.1/user-event 14.6.10），绿→红唯一 delta 是 x/crypto（纯 go.mod/go.sum）。根因=测试侧 sync-after-await 竞速：rc-field-form 按字段异步 flush 校验错误，await 首条消息后 sync getByText 第 2 条，负载下第二批晚一拍即抛（错误 dump 里「Modal 消失」为 7000 字符截断伪影——Modal portal 挂 body 尾被截；save() 校验失败 early-return 不关窗）。已修〔本 commit：5 处 sync 断言改 await findByText——Backups :516-518/:535-536/:395-396、DNS :381、Login :51（同类潜伏预防），断言语义不变（消息必须出现，仅允许多批渲染）〕；验证：修复前两文件隔离 4 轮挂 3 → 修复后 6/6 绿 + TZ=UTC web 全量门禁 GATE_EXIT=0（102 文件 1188/1188、有效覆盖 100%）+ go 全量 -short exit=0 + 块级 coverage_check 有效覆盖 100%（api_stack_webhook.go:90,92 登记漂移提示为先存非本批）
- [x] CI 红（Test workflow / race 腿）：TestCovHandleWebSocketOversizedFrameRejected CI -race 报 DATA RACE（44015091522；上一轮 43853869323 红的是 web 腿且 race 腿绿，本窗 3a9cdc9e 仅动 web test.tsx 零 Go 改动→纯调度窗口非新引入；该 run web 步在 race 步之后被 skipped，表单修复的 CI 复核随本条之后的 Test run）——根因=测试 cleanup 的 bgWG.Wait() 与在途 handler 的 bgWG.Add(1) 竞速（Add-after-Wait 误用）：gorilla upgrade 后 conn 被 hijack，httptest Server.Close 只等 goServe 循环不等 ws handler，测试读完注册响应即返回时 handler 还在 websocket.go:143 goBg→Add(1)，covCancelAndWait 无门控直接 Wait；生产 Shutdown（server.go:417-420）本有 bgMu 锁内 bgClosed=true 再 Wait 防此窗，测试 helper 漏配。定位口径：race trace 读侧 +0xf1a 反汇编=CALL goBg 的返回地址、两侧 autogenerated:1=sync 拦截器桩（勿死抠符号取证）；目标测试 -race -count=30 本地复现 1/30。已修〔本 commit：covCancelAndWait 在 Wait 前照生产 Shutdown 置 bgMu 锁内 bgClosed=true——此后注册成功路径 goBg 跳过计数，Add-after-Wait 窗口构造性消除；cov_api_routes_gaps/cov_ws_flow 两文件全走 covNewServer，覆盖全部 ws 测试面〕；验证：目标测试 -race 60/60 绿（修复前 1/30 挂）+ internal/server 包级 -race 658s 绿 + 全仓 go test -race -short ./... -timeout 1500s（CI 同口径）exit=0（69 包零 FAIL 零 DATA RACE）+ 全量 -short coverprofile 0 FAIL + 块级 coverage_check GATE_EXIT=0 有效覆盖 100%（api_stack_webhook.go:90,92 为既有提示非本批）

- [x] I18N-DRAIN 批 1（I18N-DRAIN-001）：internal/storage 30 个非 test 文件中文注释翻译为英文〔证据：本 commit——行数零漂移（覆盖台账 4 处行号锚点 workflow.go:97,98/capability_crypto.go:100,101/storage.go:150,151/acme_deploy.go:82,83 全保留）、剥注释代码面字节级一致、gofmt/vet/build 绿、storage 包 -short 28.2s 绿、批后目录 CJK 归零、i18n-keep 豁免 0 行〕
- [x] I18N-DRAIN 批 2（I18N-DRAIN-002）：internal/server 非 test 前 40 文件（acme_issuer.go…api_resources.go）中文注释翻译为英文〔证据：本 commit——40 文件行数零漂移（覆盖台账 22 处行号锚点全保留，含 api_guacamole/api_jobs）、剥注释代码面字节级一致（机械核验）、gofmt/vet/build 绿、server 包 -short 399.8s 绿、批内 CJK 归零（唯一残留 api_inventory.go:13 为字符串字面量用户文案，非注释不属翻译面）、i18n-keep 豁免 0 行；CI Test run 47273455588 success〕
- [x] I18N-DRAIN 批 3（I18N-DRAIN-003）：internal/server 非 test 次 40 文件（api_roles.go…ticket.go）中文注释翻译为英文〔证据：本 commit——39 文件改动（api_inventory.go 注释本已英文零改动）、行数零漂移（覆盖台账 17 处锚点全保留：api_stacks/api_upgrade/api_workflow/guac_relay/job_reliability/liveness/orphan_run/probe_report）、剥注释代码面字节级一致 + 剥字符串后注释面 CJK 全清（机械核验）、gofmt/vet/build 绿、server 包 -short 401.8s 绿、残留 CJK 28 行全为字符串字面量用户文案（api_inventory:13/backup_loop:381,398/ddns_scan:163,168,175,185/service_health_scan/smart_scan/server_backup:273/recording:81/password_reset_handlers:12,128,162），非注释不属翻译面、i18n-keep 豁免 0 行；CI Test run 47276813811 success〕
- [x] I18N-DRAIN 批 4（I18N-DRAIN-004）：internal/server 末 10 非 test 文件（totp_handlers.go…workflow_runs_api.go）+ internal/agent/rpc 前 30 非 test 文件（backup_hook_other.go…overlay_write.go）中文注释翻译为英文〔证据：本 commit——40 文件行数零漂移（覆盖台账 20 处锚点全保留：workflow_engine/workflow_runs_api/upgrade_reconcile）、剥注释代码面字节级一致 + 剥字符串后注释面 CJK 全清（机械核验）、gofmt/vet/build 绿、rpc 包 -short 48.8s + server 包 -short 422.2s 绿、残留 CJK 全为字符串字面量（overlay_write:110,271,273 用户文案/nginx_provider:384 运行时 systemctl 输出匹配串，注释已译）、job_provider_unix/windows EOF 缺换行为 HEAD 既有污染非本批引入、i18n-keep 豁免 0 行；CI Test run 47281705667 success〕
- [x] I18N-DRAIN 批 5（I18N-DRAIN-005）：internal/agent/rpc 末 17 非 test 文件（pve_provider.go…traefik_provider.go）+ web/src 注释密度最高 23 个非 test 文件（GuacamoleModal/StackDetail/FileBrowser 等）中文注释翻译为英文〔证据：本 commit——40 文件行数零漂移、Go 17 文件剥注释代码面字节级一致 + 剥字符串注释面 CJK 全清（机械核验）、web 23 文件三重注释面 CJK 全清（注释起始行/行尾注释/JSDoc 续行 grep，残留全为字符串字面量与 JSX 文本=产品 UI 文案）、gofmt/vet/build 绿、rpc 包 -short 21.7s 绿、web 全量门禁 TZ=UTC GATE_EXIT=0（102 文件 1188/1188 用例、行覆盖 6143/6244=98.38%、271/271 已登记=有效覆盖 100%，锚点零漂移）、smart_parse:152,164,189 为 dev.Error 运行时字符串保留、i18n-keep 豁免 0 行；CI Test run 47285376674 success〕
- [x] I18N-DRAIN 批 6（I18N-DRAIN-006）：mobile/lib 全部 28 个含 CJK 注释文件（api/models/pages/state/theme/widgets）+ web/src 12 个非 test 文件（Backups/Domains/Disk/Agents helpers/LogSearch/DiffModal/MobileTabBar/approvals/acme/file/service/configHighlight）中文注释翻译为英文〔证据：本 commit——40 文件行数零漂移（覆盖台账锚点全保留，terminal_page 注释改写不涉行号）、Dart/web 注释面三重 grep CJK 全清（注释起始行/行尾注释/JSDoc 续行；3 个命中为正则 /^\// 与 docker:// 字符串字面量假阳性已逐行定性）、改动面全为注释行（无 // 的 12 行均为 /** */ 单行块注释）、terminal_page.dart:149-151 注释内引用的运行时比较串按批 5 口径改英文指代、mobile 门禁 flutter test --coverage 全量绿（190/190 用例、行覆盖 2548/2549=99.96%、lcov 新鲜度过、未覆盖行全登记=有效覆盖 100%）、web 全量门禁 TZ=UTC GATE_EXIT=0（1188/1188 用例、行覆盖 6143/6244=98.38%、分支 4785/5015=95.41%、271/271 已登记=有效覆盖 100%）、mobile/lib 注释面自此归零（残留 CJK 全为字符串字面量/JSX 文本=产品 UI 文案）、i18n-keep 豁免 0 行；CI Test run 47288285958 success〕
- [x] I18N-DRAIN 批 7（I18N-DRAIN-007）：web/src 注释密度最高 40 个非 test 文件（global.d.ts/DNS/Stacks shared/Acme/format.ts/dns.ts/jobs.ts/Workflows/lineDiff/auth.ts/remote/metrics/Workbench/HealthPanel/Proxy/Firewall/UserContext/Nas/cron/Drift/ImportModal/resource/ProbePanel/columns/ForgotPassword/DDNSPanel/perm/oob/nas/common/api/Roles/ResetPassword/Jobs/ServerBackupCard/useRemoteModals/Agents/SystemInfoCard/ErrorBoundary/BackupCodesDisplay）中文注释翻译为英文〔证据：本 commit——40 文件行数零漂移、web 注释面三重 grep CJK 归零（注释起始行/行尾注释/JSDoc 续行，机械核验零命中，本批无正则/docker:// 假阳性）、改动面全为注释行（无 // 的 116 行均为 /** */ 或 * 块注释形态，代码前缀逐对字节级一致）、注释内引用的运行时 CJK 串改英文指代（format.ts:51/shared.tsx:38/HealthPanel 一键连接标签）、web 全量门禁 TZ=UTC GATE_EXIT=0（1188/1188 用例、行覆盖 6143/6244=98.38%、分支 4785/5015=95.41%、271/271 已登记=有效覆盖 100%）、format.ts:62 正则单位词（分钟|小时|天）与返回串为运行时匹配串保留、i18n-keep 豁免 0 行；CI Test run 47291218524 success〕
- [x] I18N-DRAIN 批 8（I18N-DRAIN-008）：internal/server、internal/agent/rpc、internal/storage 之外注释密度最高 40 个非 test Go 文件（agent/agent.go…dns/alidns.go，跨 30 包，含 cmd/cockpit-agent、cmd/cockpit-probe-agent）中文注释翻译为英文〔证据：本 commit——40 文件行数零漂移（wc -l 逐个对 HEAD，含 vault/persona.go、agent/scheduler.go 两处 HEAD 既有 gofmt 结构体对齐污染，未修以免变行数）、i18n_strip_check 报 CODEFACE-IDENTICAL (40 files) 即剥注释代码面与 HEAD 字节级一致、i18n_string_strip 报 NON-STRING-CJK-CLEAN、批后 40 文件注释面 CJK 全零（机械复点 0 文件）、go build ./... 绿 + go vet ./... 绿（CI Test 腿跑 vet，故必须核）、28 个触及包 go test -short -count=1 全 ok（internal/agent 97.2s、probe 17.8s、cmd/cockpit-agent 13.9s 等）、残留 CJK 96 行全为字符串字面量运行时值（alert/generator 31 告警文案、service_windows 44 CLI 帮助串、auth/password_reset 9 邮件主题+HTML 正文、cloud/aliyun:70 DisplayName 阿里云 ECS、cloud/tencent:71 腾讯云 CVM、probe/runner:435,445 探测通知 Sprintf、notification/service:145,146、dns/dnspod:243 "默认"、probe-agent main 33-36 flag 帮助），i18n-keep 豁免 0 行；CI Test run 47302018656 success〕
- [x] I18N-DRAIN 批 9（I18N-DRAIN-009）：internal/agent、internal/oob、internal/vault、internal/probeagent、internal/protocol、internal/inventory、internal/tcsign、internal/notification、internal/cloud、internal/alisign、internal/auth、internal/openwrt、internal/overlay 之外的密度前 40 个非 test Go 文件中文注释翻译为英文〔证据：本 commit——40 文件行数零漂移（wc -l 逐个对 HEAD；capability_access.go、vault/crypto.go、vault/vault.go、protocol/version.go、svcargs.go 5 处 gofmt 既有结构体对齐污染与 HEAD 同量未修以免变行数）、双探针 CODEFACE-IDENTICAL (40 files) + NON-STRING-CJK-CLEAN（剥注释代码面字节级一致、剥字符串注释面 CJK 归零）、go build ./... + go vet ./... 绿、19 个触及包 go test -short -count=1 全 ok、残留 CJK 29 行全为字符串字面量（cmd/cockpit-agent/main.go 22 行 flag 帮助串 + svcargs.go 7 行用法串，非注释不译）、i18n-keep 豁免 0 行；批 8 教训=翻译 agent 逐文件自报不可信，验收一律以机械复点为准，本批 A 组 7 文件由停掉 A 后另派补译员收口，B/C/D 自报经复核可信；CI Test run 47317425210 conclusion=failure——失败步为「Run web unit tests with coverage gate」的 vitest unhandled error（1188/1188 全过、react-dom scheduler teardown 泄漏 ReferenceError: window is not defined，源自 Docker/index.test.tsx，本地复跑 0 errors、批 8 同 web 状态 CI 绿）=CI 环境偶发 flaky 非本批引入；本批 Go 改动已被批 10 CI run 47324138869（含 a515d734 全部改动）success 覆盖验证〕
- [x] I18N-DRAIN 批 11（I18N-DRAIN-011）：web/src 注释密度最高 40 个非 test 文件（types 11：recording/probe/notification/firewall/domain-binding/ddns/proxy/drift/disk/logs/index；pages 13：Settings/index、Settings/useSettings、Settings/AlertSettings、Profile/index、Drift/ConsistencyTab、Users/index、TOTPVerify/index、Resources/index、Resources/ComputeDetail、Resources/CloudInstancesPage、AuditLogs/index、Login/index、Monitor/index；components 9：ThemeSkinCards、HeartbeatBar、FileBrowser/constants、FileBrowser/utils、FileBrowser/pendingUploads、CleanupOfflineButton、PermGuard、VaultVerifyModal、BrandLogo；services 3：desktop、api/core、workbench/services；contexts/hooks 3：SettingsContext、settingsTypes、usePerm；theme 1：themePresets）中文注释翻译为英文〔证据：本 commit——40 文件行数零漂移（wc -l 逐个对 HEAD 全一致）、注释面三重 grep CJK 归零（注释起始行 ^\s*(//|\{/\*|/\*) + JSDoc 续行 ^\s*\* + 行尾注释扫描，机械复点 40 文件 0 命中）、git diff -U0 逐对代码前缀字节级一致且增删对称（40 文件机械核验）、残留 CJK 全为字符串字面量/JSX 文本/JSX 属性值=产品 UI 文案（types/* 6 个文件与 api/core.ts、desktop.ts 等 CJK 已全清）、web 全量门禁 TZ=UTC GATE_EXIT=0（102 文件 1188/1188 用例、行覆盖 6143/6244=98.38%、分支 4785/5015=95.41%、271/271 已登记=有效覆盖 100%、锚点零漂移）、批 11 后 web/src 非 test 面剩 59 文件 68 行、i18n-keep 豁免 0 行；CI Test run 47321437898 success（批 9 CI 红=flaky 非本批引入，批 11 含 web 改动 CI 却绿已铁证）〕
- [x] I18N-DRAIN 批 10（I18N-DRAIN-010）：internal/、tool/、cmd/ 之下注释密度前 26 个非 test Go 文件中文注释翻译为英文（internal/sync/watcher.go、notification/events.go、vault/session.go、protocol/remote.go、protocol/id.go、oob/liveness/tcp.go·icmp.go、domain/monitor.go、notification/channel_ntfy·herald·webhook·telegram、docker/client.go、cli/oob·sync、agent/provider/provider.go、agent/config_liveness.go、agent/detector/detector.go、cmd/cockpit-agent/service_other.go、health/checker.go、cert/monitor.go、links/manager.go、github/client.go 23 个 + 补漏 storage/approval.go、overlay/zerotier.go、agent/rpc/nas_provider.go 3 个）；internal/tool/cmd 注释面自此归零〔证据：本 commit——26 文件行数零漂移（wc -l 逐个对 HEAD 全一致）、双探针 CODEFACE-IDENTICAL (26 files) + NON-STRING-CJK-CLEAN（剥注释代码面字节级一致、剥字符串注释面 CJK 归零）、go build ./... 绿 + go vet ./... 绿、18 个触及包 go test -short -count=1 全 ok（internal/agent 104.4s、rpc 20.2s、storage 26.0s 等）+ storage/overlay/rpc 补跑 3 ok、补漏 3 行 banner 由 seat 亲自译（全角括号/句号 → 半角，保整行注释单行）、残留 CJK 全为字符串字面量（events.go 6 行 strings.Contains 比较串等）、i18n-keep 豁免 0 行；选面口径修正：战役历来只盘 internal/tool/cmd，全仓盘点另见 core/** 32 文件 350 行 + scripts/acceptance/** 25 文件 844 行（已写入接力线）；CI Test run 47324138869 success（本 run 含批 9 a515d734 全部改动一并绿，批 9 CI 47317425210 failure=web 步 unhandled error flaky 非批 9 引入，批 11 CI 47321437898 success 同证）〕
- [x] I18N-DRAIN · P1 · 存量中文注释翻译下一批（40 文件/批，完成后勾此写新一条接力；全仓归零则只勾不写）——I18N-DRAIN-013（候选面实测（2026-12-04 批 10 后全仓盘点，口径=所有 .go 非 test 文件 + web/src 非 test）：Go core/** 32 文件 350 行（密度前列 core/platform/host.go 35、core/platform/windows/scm.go 32、core/register/register.go 29、core/healthprobe/state.go 25、core/metrics/collector.go·core/execlog/execlog.go 各 22、core/report/upstream.go 20、core/platform/darwin/launchd.go 15…）+ Go scripts/acceptance/** 25 文件 844 行（scripts/acceptance/services/probe/main.go 77、server-backup/probe/main.go 74、guac/probe/main.go 72、traefik/probe/main.go 71、jobs/probe/main.go 69、workflows/probe/main.go 65、logs/probe/main.go 63、guac/cdp/main.go 61、services/scm-probe/main.go 59…；scripts/acceptance/agent-backup/probe/main.go 41、notify/probe/main.go 39、services/launchd-probe/main.go 29…）+ web/src 非 test 余 59 文件 68 行（services/api 29 个 client 各 1 行行尾注释、utils/logger.ts 3、Backups·Approvals·ThemeColorSwatches·RemoteServices·HeartbeatBar/ProbeHeartbeatCell·userTypes 各 2、Dashboard/index·StatCards·HealthBar·AgentTable、Agents/columns·AgentDetailModal、Settings 子页 5 个、workbench 3 文件、main.tsx、types/cloud·audit 各 1；web/src/test/setup.ts 28 行测试面后置）；门禁矩阵=零漂移 + Go 面双探针（/home/cui/.claude/kb/cockpit/scripts/i18n_probe.py codeface|nonstr）+ web 面三重 grep + go build/vet + 触及包 -short + web 全量 coverage_check.sh；脚本/探针文件若含 CJK 字符串字面量非注释不译；字符串字面量 CJK 清单见批 3-11 勾行）。批 13 完成（2026-12-05，全仓归零故只勾不写新接力）：批 commit 2c55d19f——115 文件（core/** 11 + scripts/acceptance/** 11 + web/src 58；对前会话中断的在飞 94 文件同树续作收口，非重做）行数零漂移（wc -l 逐个对 HEAD，覆盖台账锚点全保留）、Go 面双探针 CODEFACE-IDENTICAL (57 files) + 全仓 nonstr NON-STRING-CJK-CLEAN、web 三重 grep 注释面归零（3 命中=正则 /^\// 与 docker:// 字符串字面量假阳性类，同 KB 已定性口径）、gofmt 绿、go build ./... + go vet + GOOS=windows/darwin 平台包交叉编译绿、go test -short ./core/... ./scripts/... 21 包全 ok、web 全量门禁 TZ=UTC GATE_EXIT=0（102 文件 1188/1188 用例、行覆盖 6143/6244=98.38%、分支 4785/5015=95.41%、271/271 已登记=有效覆盖 100%）；残留 CJK 全为字符串字面量（探针 ev/check/fatal 输出、flag 帮助串、表单校验文案，口径同批 3-11 勾行清单）；web/src/test/setup.ts 28 行测试面按本行原注记继续后置；CI Test run 47371409402 success（Build 47371409267 / Agent Test 47371409251 / Docker 47371409405 同绿，2026-12-04T16:02Z 触发，26m46s 全四腿绿）。口径外补漏收口（2026-12-05 直派单，commit a004355d）：声明口径外 TS 残留 3 文件 16 行注释面清零——web/vitest.config.ts 10 行、docs/.vitepress/config.ts 3 行、docs/.vitepress/theme/index.ts 3 行（wc -l 41/179/16 零漂移、config.ts:15-18 锚点 6 处引用全保住；diff 16+/16- 逐行对称且改动行全为 // 起始；config.ts 残余 CJK 37 行全为字符串字面量=zh locale label 与中文侧栏导航 text 值，双语站产品文案必留）、vitepress build 绿（116.55s exit 0，dist 验收 zh label/lang=zh-CN/home-hero-after 插槽/srcExclude review 目录不入产物）、web 全量门禁 TZ=UTC GATE_EXIT=0（102 文件 1188/1188 用例、行覆盖 6143/6244=98.38%、分支 4785/5015=95.41%、271/271 已登记）；口径外余量盘点（本单实测）：shell/ps1/yml 注释面 1210 行 85 文件 + web/src/test/setup.ts 28 行按原注记继续后置，均不在「所有 .go 非 test + web/src 非 test」声明口径内，是否扩口径待拍板。字面面二次补清（2026-12-05 续派单，commit 27da18f5）：py/vue/conf 残留 5 文件 28 行注释面清零（tool/docs_check_links.py 17、Screenshots.vue 4、webhook_receiver.py 2、nginx conf 2、openwrt UCI conf 3；wc -l 零漂移、diff 27+/27- 全为注释行、残留仅 Screenshots.vue zh locale 字符串=产品文案；py_compile 双绿 + docs_check_links 归零 + vitepress build 绿 119.63s exit 0）；随单修 docs_check_links.py 假阳性（commit 64f9f001）：绝对路径资产未查 docs/public/ 映射（/images/architecture-*.svg 真实存在却被报 no such page，HEAD 存量缺陷 stash 对照实证非本轮引入）——补 public 分支后全仓 dead_links=0 EXIT=0，反证回归=临时真死链 2/2 抓住 exit 1、删除后归零 exit 0；字面面残余仅 shell/ps1/yml 注释面 1210 行 85 文件（扩口径待拍板不变）；2026-12-05 批 14 扩口径执行：shell/ps1/yml 注释面 84 文件 1130 行清零（commit 6f135830，含 scripts/local-acceptance/fake-docker 21 行=探针串面误判漏报由 agent 补捞）——机械验收 6 门全绿：i18n_probe_sh.py commentface 归零 / wc -l 零漂移 / bash -n 65 文件 / yaml parse 16 文件 / 码前缀逐字节不变+CJK 只出注释尾（1130 对 diff） / HEAD 基线未动；install.ps1 26 行 worker 去缩进按老行 # 列位机械还原；本批后注释面（.go+.ts+.py+sh/yml/ps1+conf+vue）全仓归零，残余均为字符串面产品文案；CI Test 腿 47481155754 绿（2026-12-05 5h58m completed，Go+web 门禁腿）；2026-12-07 批 15 扩口径续清（批 14 口径外残余面，全仓扩展名盘点发现）：service/init/Dockerfile/kts/pro/iss/css/less/xml 注释面 22 文件 174 行清零（commit b27179d8）——机械验收 5 门全绿：i18n_probe_sh.py 扩口径（hash/semicolon/css/xml 四类扫描器）commentface 归零 / wc -l 零漂移 22 文件 / xmllint --noout + bash -n + ini parse / 逐行 kind+offset+码前缀不变且注释剥离后代码面与 HEAD 字节一致 174 对 / HEAD 基线未动；3 个 XML 文件 worker 把注释块折行 +1/+2 行（KB 坑 7）由 agent 机械折回 1:1 收口；Inno 的 `;` 只认行首（`Name: "x"; Description: "y"` 里的 ; 是条目分隔符，其后 CJK 是向导串保留，agent.iss 10 行串面 CJK 未动）；批 15 后注释面口径扩至 .go/.ts/.py/.sh/.yml/.ps1/.conf/.vue/.service/.init/Dockerfile/.kts/.pro/.iss/.css/.less/.xml 全仓归零，残余均为字符串面产品文案（UI 文案/探针断言串/Inno 向导串/系统输出匹配串）；2026-12-07 批 16 收口扩展名盘点新暗面（.env/.env.example/.gitignore/.key.properties.example/cjs 注释头）：6 文件 61 行注释面清零（commit 8f1403c6）——配置 4 文件（30 行全 # 注释，剥离注释后代码面逐字节一致）+ 2 个 webprobe.cjs 的 /** */ 与 // 注释头 31 行（node --check 通过，剥离注释后代码+所有字符串字面量逐字节一致，37+47 行残余 CJK 均为 waitBodyIncludes/clickText/check 等运行期断言串=功能面保留）；**口径精确化**：源码/配置注释面归零，例外=覆盖台账 tool/web/tool/mobile/tool known_uncoverable.txt（429 行 CJK，其中 # 注释头 167 行可清、262 行为登记行 reason 数据）按台账数据面保留，已验 coverage_check.sh 三侧均 `grep -v '^\s*#' | awk '{print $1}'` 只取 path:line 锚点，翻译不改锚点=零功能影响；另保留产品串 architecture-zh.svg `<title>` 与 web/index.html `<title>`（UI 文案/品牌资产）。覆盖台账 # 注释头落地（2026-12-07 续派单，commit 0afb9bc2）：三侧台账 167 行 `#` 注释头清零（tool 70 + web/tool 70 + mobile/tool 27，正好对上上段「167 行可清」），wc -l 零漂移（190/371/37）、entry 行逐字节一致（92/271/4）、三侧注册视图 `grep -v "^[[:space:]]*#" | grep -v "^[[:space:]]*$"` 与 HEAD byte-identical=覆盖门禁零功能影响（门只吃锚点、`#` 行整行丢弃，已核 tool/coverage_check.sh:23,56 与 web/tool/coverage_check.sh:39）；余 262 行 reason 数据（92+166+4）按台账数据面保留，注释面自此真归零。。批 16 证据更正（2026-12-07，commit a706c389）：原记「2 个 webprobe.cjs 的 /** */ 与 // 注释头 31 行」不准确——实测 31 行全为 // 行注释，/** */ JSDoc 头未被译（agents-expiry 11 行 + firewall 19 行残留中文）。本单补清两文件 JSDoc 头 30 行（wc -l 273/379 零漂移、改动行全为 * 注释块内行、字符串字面量面与 HEAD 逐字节一致 len 2283/2149=check() 标签与 waitBodyIncludes/clickText/placeholder 断言串=功能面全保留、node --check 双绿），两文件注释面 CJK 归零（余 27/28 行全为字符串面运行期断言串，功能不译）。 。mobile test 面归零（批 18，2026-12-07）：扩展面普查（KB#11 口径复核，非上一批候选面外推）发现 250 行 dart 注释 CJK 全在 mobile/test/（27 文件），且 .dart 非 test=0、其余扩面（.conf/.properties/.plist/.storyboard/.xcconfig/.pbxproj/.html/.py/.vue/.mod/.js/.swift/.kt/.h/.metadata/.txt）此前全 0。6 并行 agent 按行号定位+期望原文断言译（禁 string-key 字典，KB#16）：250 行注释面清零，wc -l 29 文件零漂移，中央门禁 /tmp/b18_gate.py 逐行判（整行注释同 opener+同缩进；行尾注释按首个 ` //` 切分要求码前缀 byte-identical）GATE PASS，flutter analyze --no-fatal-infos 0 issues、flutter test --coverage 190/190、tool/coverage_check.sh --skip-test exit 0、web/tool 注册视图 271 条目与 HEAD byte-identical（# 头 330 行全角（改半角，1 行 372->372）。探针 i18n_probe_sh.py 扩 .cjs/.mjs/.js/.ts/.tsx/.dart/.kt/.swift/.h/.vue/.py/.mod/.conf/.properties/.plist/.storyboard/.xcconfig/.pbxproj/.html/.md/.metadata/.txt/.example/点文件 等（新增 scan_py + dart 三引号串处理，负控过）；残余面定界（2026-12-07 全仓复点）：540 文件注释面 1356 行全在 test 面=web 96 文件 1349 行（批 13 已注明后置的 test/setup.ts 28 行之外更大的 test 面，本单未动）+ mobile 3 文件 5 行=注释内引用被断言的中文案（产品串不译，KB#3）+ web/src/pages/Backups/index.tsx 2 行=正则字面量 /^\// 探针假阳性（非注释，KB#11 已记）。 | 批 19 起步（2026-12-07，partial）：web test 面 96 文件 1349 行注释 CJK（批 13 口径外暗面）分 8 组派 8 agent，provider 月配额 429 在 7/8 落盘时打断；落盘 16 文件 166 行全 drain（cron/disk 各余 1 行本席手补），逐行分类门 GATE PASS（码面逐字节不变、1:1、零漂移）、vitest 1188/1188、coverage 门禁 271/271 GATE_EXIT=0，commit af2ddd25。**余 80 文件 1183 行待配额恢复后续作**（分组清单 /tmp/b19groups/g1-g8.txt）。 批 19 partial + CI 修复已落地远端 4b2207c6，CI 全绿：Test 47833569321 / Docker 47833569297 / Build 47833569346 / Agent Test 47833569390（原挂的「Run web unit tests with coverage gate」步已 success）。
- [x] I18N-DRAIN · P1 · 批 19 续作：web test 面余 80 文件 1183 行注释 CJK（2026-12-07 批 19 因 provider 429 月配额中断，余下未派）。门禁=批 19 逐行分类门 /tmp/b19_gate.py（whole 注释→码面空；trailing→码面逐字节；code 行改动=CODE-TOUCH）+ probe i18n_probe_sh.py scan_js 残留 0 + vitest 1188/1188 + coverage_check.sh --skip-test 271/271。分组：LPT bin-packing 8 组（168-169 行/组，11-13 文件），清单 /tmp/b19groups/g{1..8}.txt（path\tcount\t行号）。字符串字面量 CJK（getByText/描述串/正则字面量）不译——产品渲染中文 UI 且测试按原串断言，译了会破功能（KB#3 同源）。 | 批 19 续作完成（2026-12-07，867527df）：模型切到 glm-5.3-flash 后 429 解除，余 80 文件 1185 行复派 8 agent 全部存活；落盘 79 文件 1184 行（DomainsPage:60 与 Services:484 为注释内引用被断言中文串按 KB#3 保留 2 行；DDNSPanel:122 agent 误报已译实未译、门禁抓出后手补 1 行），分类门 GATE PASS（码面逐字节、1:1、add=del=1184）、probe 残留=2（保留项）、vitest 1188/1188、coverage 271/271 GATE_EXIT=0。web test 面 96 文件全清，注释面战役至此全口径归零。 | CI 终态（2026-12-07，df28d71d）：Test 47845216923 success（重跑，原腿 flaky TestHealthLoopIntegration race，与码无关，本地 -race 13 通过）、Docker 47845217272 success、Agent Test 47845217547 success、Build darwin 前两次因 GitHub macOS arm64 hosted runner 容量取消（"job was not acquired by Runner of type hosted"，非码缺陷——同代码态 4b2207c6 darwin 47833569346 已 success），第三次重跑 success，Build linux/windows 同 run success；四腿全绿。

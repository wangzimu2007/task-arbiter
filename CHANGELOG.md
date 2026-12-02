# Changelog

本文件记录 task-arbiter 的重要变更。
格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，
版本号遵循 [语义化版本](https://semver.org/lang/zh-CN/)（规则见 `docs/RELEASE.md`）。

## [Unreleased]

### Added

- 运维级可观测性（T70）：结构化日志（`-log-format json` / `ARBITER_LOG_FORMAT`，每行一个
  JSON 对象；固定 `ts`/`level`/`msg` + `requestId`/`taskId`/`leaseId` 等上下文字段；标准库
  旧日志桥接成 JSON 行，默认 `text` 行为不变；轮转/落点沿用 T61）；HTTP 请求中间件生成/沿用
  `X-Request-Id` 并回写，请求日志按「非 GET 或 status>=400」记录以免轮询刷屏；
  `GET /metrics` Prometheus 文本 exposition（请求计数/时延直方图/租约/任务/备份/通知/探针/
  DB 大小/goroutine/uptime/build info，`arbiter_*` 命名，与 `/api/metrics` JSON 并存、访问控制
  同 `/api/state`）；`GET /api/ready` 就绪探针（DB 可读 / 写者锁在握 / 必要目录可写，未就绪
  503 + 原因码，与 `/api/health` 存活探针分工）；`scripts/watchdog.ps1` 外部自监控
  （`-Once`/周期、异常写轮转日志、仅显式配置 `-NotifyCommand` 时通知、状态去重与恢复通知）；
  `docs/OBSERVABILITY.md` 扩展指标表/告警建议/日志字段/ready 语义/自监控部署。
- 发布工程（T69）：在 T71 已提供的 `internal/buildinfo`（Version/Commit/BuildTime、
  `-ldflags` 注入、`arbiter status` 使用）之上补齐发布链路——`scripts/package.ps1`
  构建前自验注入并写 `<zip>.sha256`；`scripts/release-notes.ps1` 从 git log 生成 Markdown
  变更摘要；`scripts/gen-sbom.ps1` 生成 CycloneDX 1.5 SBOM（离线读 go.mod + module cache
  许可证）；`scripts/release-checklist.ps1` 只读发布清单（工作树/CI/版本/CHANGELOG/签名/
  产物哈希/SBOM）；`docs/RELEASE.md` 发布流程文档；`arbiter version -json`（默认输出仍是
  T71 的单行 `task-arbiter <version>`，JSON 仅供脚本/排障）。
- 数据库结构版本化迁移框架（T69）：`internal/store/migrations.go` 显式迁移表
  （基线 v1 + v1→v2 查询索引、Up/Down、幂等、单步事务、变更前 `VACUUM INTO` 快照备份、
  未来版本库拒绝打开）；`arbiter migrate` 命令（`-to/-list/-dry-run/-json`，与
  `status/verify/audit/service` 命令分发共存）；升级/降级演练脚本
  `scripts/schema-migration-drill.ps1`；v1 旧库 SQL 夹具
  `internal/store/testdata/v1-fixture.sql`。`arbiter verify` 新增 `-expect-schema`（校验旧版本库）。

### Changed

- `/api/state` 的 `schemaVersion` 固定为 v1 契约版本（`core.StateVersion = 1`），
  与 SQLite 库结构版本（`store.SchemaVersion`，本版 2）解耦；API 输出与 v1 对拍不变。

## [0.0.1-dev] - 2026-12-02

v2（Go + Wails 桌面端）于 2026-12-01 15:18 正式切换；本版是切换后的 v2 里程碑汇总。

### Added

- 调度核心：时间块（跨零点、前后缓冲、周次、重叠裁决）、租约（TTL/宽限/续租/overrun）、
  准入（槽位→前台→显存+算力→内存+CPU，探针不可用 fail-closed）、优先级让路与抢占阶段 1、
  恢复令牌、v1 兼容映射（calendar/reserved → 时间块，覆盖 94.5%）。
- 持久化：SQLite（modernc.org/sqlite，纯 Go 免 cgo）+ `schemaVersion`；单事务全量保存/读取；
  v1 `state.json` 导入；备份与恢复（VACUUM INTO 一致性快照、滚动保留、恢复前自动备份 +
  ATTACH 事务回滚）、导出 zip。
- API：与 v1 逐字节兼容（A/B 对拍 49 项 0 差异）；课表/保留段/任务批准/租约获取释放续租/
  债务/登记表/签到/空闲槽位/设置/ICS 导出等端点。
- 审计：events 分页过滤；防篡改哈希链（prev_hash/event_hash、统一 AppendEvent 入口、
  旧库一次性补链闸门、`GET /api/audit/verify` + CLI 只读校验）。
- 通知：12 类事件接线；通知渠道框架（webhook/企业微信/钉钉/飞书/Slack/Discord/Server酱/
  SMTP/PushPlus/ntfy/Gotify/Bark/Telegram 预设，华为 Push Kit provider 骨架默认禁用）；
  severity 路由、免打扰、去重、限流、发送记录、失败审计；路径脱敏。
- 桌面端（Wails v2）：状态/账本/租约/待批准/今日可用时段、托盘（绿/红随 mode、关窗只隐藏）、
  远程/服务模式、历史页与实测耗时留存、首开向导、多格式时间表导入（CSV/TSV/JSON/ICS/XLSX）、
  端口自动发现、局域网访问 + 令牌 + AI 访问分级（readwrite/readonly/off）、严格模式、
  安全预设 5 档、7 套主题 + 自定义强调色 + 背景、双源更新检查（只提示不自动安装）、
  i18n（zh/en）、议程多选批量、保留段弹层、未来排期 UI。
- 设备与资源事实层（只展示/告警，不参与准入）：DXGI GPU 列表（核显/多卡/LUID）+ nvidia-smi
  细节、多 GPU 按卡分配（gpu/gpu:N/igpu）、CPU 拓扑（物理核/SMT/P-E/处理器组）与预留核、
  磁盘/电源/网络/会话锁定等 14 类告警。
- 未来排期预测：`GET /api/schedule/forecast?days=7` 两层模型（fixed 精确 / projected 推算 +
  置信度/区间/阻塞原因）。
- MCP 插件入口 `cmd/arbiter-mcp`（stdio JSON-RPC，14 个工具，服务发现 + 令牌）。
- 运维：Windows 服务子命令、免 UAC 部署（计划任务 + 空闲闸）、NSIS 按用户安装（不弹 UAC）、
  便携 zip、桌面单实例锁、日志轮转（10MiB×5）、`arbiter service status` 只读、
  `arbiter status` 一屏排障（本机构建信息 + health/metrics + 本地库可读/单写者锁；T71）。
- 运行健壮性：优雅停止（在途请求收尾、`ARBITER_STOP_TIMEOUT_SEC`，T53）、端点限流、
  探针移出业务锁（T80）、xlsx 导入防护与行数上限（T81）。
- 局域网访问强化：身份闸、可选 TLS（只作用于 LAN 监听、本机回环保持 HTTP）、读写分离、
  令牌轮换（T52）；加密备份字段预留（T50，当前明文备份恒为 `encrypted=false`）。
- 安全基线：威胁模型与运行手册、代码签名流程与验证脚本（证书未采购，签名状态为已知缺口）、
  服务账号方案。

### Changed

- 默认 AI 访问模式为只读；默认只监听 `127.0.0.1`；服务端口自动发现（不写死 8787）。
- 写死本机绝对路径清理 19 处 → 0，并加 `scripts/check-hardcodes.ps1` 门禁。
- v1 退役盘点完成（只读，未执行破坏性操作）。

### Fixed

- T82 API 契约回退修复（`GET /api/debts` 三件套、due 元素 v1+v2 字段共存、snapshot 入参落库，
  A/B 三端点逐字段比较 49 步）。
- panic 兜底：JSON 序列化失败返回 error 而非 panic、goroutine 统一 recover、HTTP recover 中间件。
- 资源参数校验：vramGB/ramGB 越界 400、Admit/NeedFor 负值 clamp，封负值绕过闸门。
- 桌面只读回退：连不上服务默认只读、写操作 403、`-allow-local-write` 须先拿库写锁。
- CPU 探针 FILETIME 溢出；ALT+TAB 后拖拽粘住；NSIS 脚本缺 BOM 导致打包失败。
- 测试实例误发生产通知（serve 无 `-workdir` 时 dataDir 回落生产数据）——环境级 kill-switch +
  对拍/影子演练强制临时目录。
- CI 覆盖率解析（`go tool cover` 输出解析、门槛 50%）。

### Security

- Host/Origin 校验与严格模式（本机也要求令牌）、LAN 令牌轮换、令牌文件 ACL 动态派生。
- 数据目录 ACL 收紧（敏感库/渠道/凭据 Users 不可读）与基线检查脚本。
- 敏感字段脱敏：state/设置响应/审计/导出 zip/影子日志字段级脱敏；局域网信息不回读令牌。
- HTTP 加固：ReadTimeout 15s / IdleTimeout 60s / MaxHeaderBytes 64KB，>1MB 请求体 400
  不再静默截断。
- `arbiter verify` 真实性：只读（immutable）、schema/表/integrity 校验、坏输入非 0 退出且不建文件。
- 审计哈希链防篡改（清空哈希后重启不会被静默重新盖章）。

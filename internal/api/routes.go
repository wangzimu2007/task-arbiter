package api

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/api/admin"
	"github.com/wangzimu2007/task-arbiter/internal/api/calendar"
	"github.com/wangzimu2007/task-arbiter/internal/api/debts"
	rulesapi "github.com/wangzimu2007/task-arbiter/internal/api/rules"
	"github.com/wangzimu2007/task-arbiter/internal/api/security"
	"github.com/wangzimu2007/task-arbiter/internal/api/tasks"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// Handler 返回完整路由表（服务端 cmd/arbiter 与桌面壳 cmd/desktop 共用）。
//
// 这里是**唯一**的路由登记处：基础 3 条在本包，其余按领域分块、由各子包的
// Register 原样注册。路由路径/方法/状态码/响应**形状**必须与 v1 一致；验收口径是
// 「关键端点逐字段比对」而不是「逐字节一致」——v1(Python) 与 v2(Go) 的 JSON 对象
// 键序、随机 id、时间戳本来就不可能逐字节相同。逐字段断言在 scripts/ab_compare.py
// （含 v1 字段缺失与 v2 字段被删两类红），语义对照见 docs/API-v1.md。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// ---------- 基础（本包）----------
	mux.HandleFunc("/api/health", s.handleHealth)
	// 新增：局域网接入信息（本机可读，**不含令牌明文**；要令牌走 reveal，T36）
	mux.HandleFunc("/api/lan-info", s.ServeLANInfo)
	// 新增：轮换局域网令牌（仅本机可调；生成新令牌并立即生效，不返回令牌值）
	mux.HandleFunc("/api/lan-token/rotate", s.ServeLANTokenRotate)
	// 新增（T36）：显式回读局域网令牌（仅本机；body {"confirm":true}）——
	// 默认不回读是止血，这条是「刻意动作」，防顺手把令牌带进日志/模型上下文。
	mux.HandleFunc("/api/lan-token/reveal", s.ServeLANTokenReveal)
	// 新增（T36 补）：服务端代发微信推送（本机 + 桌面身份 + 每分钟限流）。
	// 桌面端 App.WechatPush 转发到这条；URL 只存在服务端，不再经前端/桌面读回。
	mux.HandleFunc("/api/notify/wechat", s.ServeNotifyWechat)
	// 新增（2026-12-09）：通知 relay——其他域用独立 X-Arbiter-Notify-Token 发消息，
	// 渠道 AppToken/UID 永不离开 arbiter。不走桌面 capability，鉴权在 handler 内。
	mux.HandleFunc("/api/notify/relay", s.ServeNotifyRelay)
	// 新增（T42）：通知渠道框架。管理端点全部要求桌面身份 + capability（只增不改）。
	mux.HandleFunc("/api/notify/channels", s.ServeNotifyChannels)
	mux.HandleFunc("/api/notify/channels/", s.ServeNotifyChannelByID)
	mux.HandleFunc("/api/notify/deliveries", s.ServeNotifyDeliveries)
	mux.HandleFunc("/api/notify/send", s.ServeNotifySend)
	// 新增：实测耗时聚合（v1 没有这个端点，只增不改）
	mux.HandleFunc("/api/duration-stats", s.handleDurationStats)
	// 新增：资源趋势历史（CPU / 内存 / 显存每 60s 采样，分桶聚合；v1 没有，只增不改）
	mux.HandleFunc("/api/metrics/history", s.handleMetricsHistory)
	// 新增（T71）：一键健康/版本/构建信息/关键计数器（只读，访问控制与 /api/state 一致）。
	// 排障脚本与监控抓取用；响应只含版本/计数/大小，不含 token/路径/渠道密钥。
	mux.HandleFunc("/api/metrics", s.handleMetricsOverview)
	// 新增（T25）：只读日历订阅 ICS 与基于实测耗时的排期建议；v1 没有，只增不改。
	// /api/ics 的令牌门禁在 apibase.AccessMiddleware（允许 ?token= + 限流），
	// 这里只登记路由；/api/schedule/suggestions 只读、不写库。
	mux.HandleFunc(apibase.ICSPath, s.handleICS)
	mux.HandleFunc("/api/schedule/suggestions", s.handleScheduleSuggestions)
	// 新增（T88）：两层排期预测（fixed 精确层 + projected 推算层，只读、不自动排期）。
	// 访问控制与 /api/state 相同（同一条 AccessMiddleware），只增端点、不改既有路由。
	mux.HandleFunc("/api/schedule/forecast", s.handleScheduleForecast)
	// 新增（T46）：CPU 放置建议（只读；只给建议，不设置亲和性、不改准入）。
	mux.HandleFunc("/api/cpu/placement", s.handleCPUPlacement)
	// 新增（T48）：设备事实（只读；展示 + 告警，不参与准入）。
	mux.HandleFunc("/api/devices", s.handleDevices)
	// 新增（T70）：Prometheus 文本格式抓取端点（与 /api/metrics 的 JSON 快照并存）。
	// 只读；访问控制与 /api/state 完全一致（同一 AccessMiddleware，不做令牌豁免）。
	mux.HandleFunc("/metrics", s.handlePrometheus)
	// 新增（T70）：就绪探针（DB 可读 / 写者锁 / 必要目录可写；未就绪 503 + 原因码）。
	// 与 /api/health（存活）区分；访问控制与 /api/state 一致。
	mux.HandleFunc("/api/ready", s.handleReady)
	// 用户会话代理上报的真实前台事实（内存 TTL；桌面 capability）。
	mux.HandleFunc("/api/access", s.handleAccess)
	mux.HandleFunc("/api/status-overrides", s.handleStatusOverrides)
	mux.HandleFunc("/api/status-overrides/", s.handleStatusOverrideDelete)
	mux.HandleFunc("/api/leases/keep", s.ServeLeaseKeep)
	mux.HandleFunc("/api/executions/verify", s.ServeExecutionVerify)
	mux.HandleFunc("/api/foreground/provider-token", s.ServeForegroundProviderToken)
	mux.HandleFunc("/api/foreground/report", s.ServeForegroundReport)
	mux.HandleFunc("/api/foreground", s.ServeForeground)
	mux.HandleFunc("/api/state", s.handleState)
	// M0：手机端静态壳（不含数据权限；M1 再接配对会话/只读/审批）。
	mux.HandleFunc("/m", s.handleMobileUI)
	mux.HandleFunc("/m/", s.handleMobileUI)
	// A1：手机端配对/会话（移动 lane）。这些路径由 AccessMiddleware 的 mobile lane
	// 分支接管（Host/Origin 用 ARBITER_MOBILE_HOSTS 规则、不套桌面四层闸门），
	// 路由表只登记路径。授权边界：
	//   - /api/mobile/pairing、/api/mobile/revoke：桌面身份链（capability + 进程 pin）；
	//   - /api/mobile/pair：一次性配对码（JSON-only + 失败限流）；
	//   - 其余 /api/mobile/*：必须带有效移动会话（facade 由 A2 追加）。
	// 移动安全状态按 Server 单例（见 mobile_auth.go 的 mobileAuthFor）。
	mobile := mobileAuthFor(s)
	mux.HandleFunc(MobilePairingPath, mobile.handlePairing)
	mux.HandleFunc(MobilePairPath, mobile.handlePair)
	mux.HandleFunc(MobileRevokePath, mobile.handleRevoke)
	mux.HandleFunc(MobileSessionsPath, mobile.handleMobileSessions)
	mux.HandleFunc(MobileQRCodePath, mobile.handleQRCode)
	mux.HandleFunc(MobileQRClaimPath, mobile.handleQRClaim)
	mux.HandleFunc(MobileQRStatusPath, mobile.handleQRStatus)
	mux.HandleFunc(MobileQRPendingPath, mobile.handleQRPending)
	mux.HandleFunc(MobileQRConfirmPath, mobile.handleQRConfirm)
	// A2：移动 facade（只读 state / 只读 calendar / 审批 pending）。三条都在移动 lane
	// 之后注册：Host/Origin/会话与写接口的 X-Arbiter-Mobile 头由 lane 统一校验，
	// handler 只做 scope 闸门 + 白名单投影（见 mobile_api.go）。
	//   - state：scope=read，只回 pending/leases/calendar 摘要；
	//   - approve：scope=approve，只批准 pending，调用任务域 ApproveTaskAsTTL（actor=mobile）
	//     并另写 mobile_approve 审计；不复用 /api/approve 的 desktop capability 语义；
	//   - calendar：scope=read，只回日程/保留段只读投影。
	mux.HandleFunc(MobileStatePath, mobile.handleMobileState)
	mux.HandleFunc(MobileApprovePath, mobile.handleMobileApprove)
	mux.HandleFunc(MobileCalendarPath, mobile.handleMobileCalendar)
	mux.HandleFunc(MobileActivityPath, mobile.handleMobileActivity)
	// U1/U2：短时用户授权 grant（仅桌面 capability 签发/查看/撤销）。
	// 本地模型清单与预检（只读；启动/租约后续阶段接入 task/lease）。
	mux.HandleFunc("/api/local-models", s.ServeLocalModels)
	mux.HandleFunc("/api/local-models/preflight", s.ServeLocalModelPreflight)
	mux.HandleFunc("/api/local-models/adopt", s.ServeLocalModelAdopt)
	mux.HandleFunc("/api/local-models/release", s.ServeLocalModelRelease)
	mux.HandleFunc("/api/local-models/start", s.ServeLocalModelStart)
	mux.HandleFunc("/api/local-models/stop", s.ServeLocalModelStop)
	// 运行时模型注册/更新/删除/重载（仅桌面身份）。
	mux.HandleFunc("/api/local-models/models", s.ServeLocalModelsAdmin)
	mux.HandleFunc("/api/local-models/reload", s.ServeLocalModelsReload)
	mux.HandleFunc("/api/local-models/gpu-processes", s.ServeLocalModelGPUProcesses)
	// generic holder（manual-engine）登记/列出/释放；不启动/停止引擎。
	mux.HandleFunc("/api/holders", s.ServeHolders)
	mux.HandleFunc("/api/holders/", s.ServeHolderByID)
	// 本地模型 Web UI（只读页面 + 调本机 API；桌面壳可直接指向）。
	mux.HandleFunc("/local-models/ui", s.ServeLocalModelsUI)
	// 媒体模型只读清单（独立线；不接媒体运行时）。
	mux.HandleFunc("/api/media-models", s.ServeMediaModels)
	mux.HandleFunc("/api/approval/grants", s.handleGrants)
	mux.HandleFunc("/api/approval/grants/", s.handleGrantByID)
	// CARD-A：network 权重/速率租约明细（只读，独立于 /api/state）。
	mux.HandleFunc("/api/slots/network", s.handleNetworkSlots)

	// ---------- 领域（各子包注册，路径与 v1 一致）----------
	// 任务域（tasks/approve/acquire/release/renew/yield/resume）：8 条路由。
	tasks.Register(mux, &s.Server)
	// 课表域（calendar + reserved）：4 条路由。
	calendar.Register(mux, &s.Server)
	// 管理域（settings / protected / registry / signin）：10 条路由。
	admin.Register(mux, &s.Server)
	// 令牌（债务）域（debts / free-slots）：8 条路由。
	debts.Register(mux, &s.Server)
	// 安全域（安全档位预设）：2 条路由（GET 预设表 / POST 应用档位）。
	security.Register(mux, &s.Server)
	// 规则引擎 + 任务队列 DAG 域（T24）：rules / rules/delete / rules/toggle /
	// rules/run / dag 共 5 条路由（只增端点，不改既有路由与响应）。
	rulesapi.Register(mux, &s.Server)

	// ---------- 兜底 404（v1 行为：JSON 错误体）----------
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		apibase.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	})
	// 移动 lane 接入 AccessMiddleware 最前面：注入的是**包装器**而不是最终 handler ——
	// 只有 AccessMiddleware 手里有 next，lane 校验完 Host/Origin/会话后要把请求交回
	// 这张路由表。重复调用 Handler()（测试常见）时以最后一次注入为准，安全状态仍是
	// 同一个 Server 单例，不会丢失已配对会话。
	s.SetMobileLane(mobile.lane)
	// 访问控制包在最外层：令牌（非本机）→ AI 访问模式（非桌面端）→ 业务路由。
	// 默认设置下等价于直通，对外行为与加中间件前完全一致。
	// T76：panic 兜底再包一层（最外层），鉴权中间件自身的 panic 也兜住 —— 回 500 +
	// 写一行审计，绝不让一次 handler panic 崩掉 LocalSystem 服务进程。
	// T53：限流放在访问控制**外面**（recover 里面）：先按 IP+令牌扣桶，洪水请求在
	// 鉴权/审计之前就被 429 挡掉；非白名单端点（绝大多数）完全不受影响。
	// T70：请求观测（requestId / 计数 / 时延直方图 / 请求日志）再包最外层 —— 429/401/500
	// 这些在鉴权与限流层就返回的响应也要被计数与记录；panic 由内层 Recover 转成 500，
	// 请求中间件的 defer 仍能拿到正确状态码。
	return s.RequestMiddleware(mux, s.RecoverMiddleware(s.RateLimitMiddleware(s.AccessMiddleware(mux))))
}

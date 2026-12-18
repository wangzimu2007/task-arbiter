// Package api 实现 HTTP 层，逐字节兼容 v1 契约（见 docs/API-v1.md）。
package api

import (
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/gpucards"
	"github.com/wangzimu2007/task-arbiter/internal/notifyrelay"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
	"github.com/wangzimu2007/task-arbiter/internal/procctl"
	"github.com/wangzimu2007/task-arbiter/internal/prom"
	"github.com/wangzimu2007/task-arbiter/internal/store"
	"github.com/wangzimu2007/task-arbiter/internal/taskqueue"
)

// Server = 领域处理器 + 共享基座。
//
// 共享设施（依赖容器、WithState/Decode/CurTime、JSON 写回、账本、耗时日志）已抽到
// internal/apibase；这里内嵌它，靠字段/方法提升让 s.Store、s.Now、s.CurTime()、
// s.WithState(...) 等旧写法继续可用。领域处理器（handleXxx）留在本包。
type Server struct {
	apibase.Server

	// 定期 network 测速（生产默认 30 分钟；测试可换成 httptest client/URL）。
	SpeedTestClient *http.Client
	SpeedTestURL    string
	// v3 固定时长参数；测试可缩短，生产留零值走默认（预热1s/稳态2s/3轮）。
	SpeedTestWarmup time.Duration
	SpeedTestSteady time.Duration
	SpeedTestRounds int

	// ---- T70 可观测性 ----
	// httpMetrics 是进程内 Prometheus 指标注册表（请求计数/时延直方图），
	// 懒初始化：零值 Server（极少数测试）也能安全使用；生产走 New 后第一次请求建表。
	httpOnce    sync.Once
	httpMetrics *prom.Registry
	// inFlight 是在途 HTTP 请求数（/metrics 的 gauge）。
	inFlight atomic.Int64

	// U1：短时用户授权 grant（内存存储，重启即失效；只有桌面端能签发）。
	grantMu sync.Mutex
	grants  map[string]*approvalGrant

	// 通知 relay（2026-12-09）：独立 token 闸门 + 限流/去重，懒初始化。
	// 令牌文件与渠道配置分离，relay 调用方拿不到渠道凭据。
	relayMu sync.Mutex
	relay   *notifyrelay.Relay
	// relayAgg 是 relay 层的失败通知聚合器（按任务/标题，30 分钟窗口）。
	relayAgg *relayAggregator

	// 同一模型可能有多个请求通过预检。最后一个请求退出前，stop 不能释放启动中的租约。
	localModelStartMu  sync.Mutex
	localModelStarting map[string]int
}

// httpMetricsRegistry 返回（必要时初始化）指标注册表。
func (s *Server) httpMetricsRegistry() *prom.Registry {
	s.httpOnce.Do(func() {
		if s.httpMetrics == nil {
			s.httpMetrics = prom.NewRegistry()
		}
	})
	return s.httpMetrics
}

// New 创建 Server。
//
// Proc 默认注入平台进程控制器（Windows 才能真正终止进程；其它平台返回「不支持」，
// 强制终止端点会明确失败而不是假装成功）。单测可覆盖 s.Proc 为假实现。
func New(db *store.DB, probes core.Probes) *Server {
	s := &Server{Server: apibase.Server{
		Store:  db,
		Probes: probes,
		Policy: core.DefaultAdmitConfig(),
		Now:    time.Now,
		Proc:   procctl.Default(),
		// T71：uptime 起点（/api/metrics、/api/health 用）；测试可覆盖成固定时钟。
		StartedAt: time.Now(),
		// T22 加固：acquire 用 TCP 表反查调用方 PID 记到租约上（holderPid）；
		// 反查失败返回 0，后续进程树上报/强杀 fail-closed 拒绝。
		HolderPIDLookup:    procctl.HolderPID,
		ForegroundPatterns: adapters.DefaultForegroundPatterns(),
	}}
	s.ConsumeApprovalGrant = s.consumeGrantForTask
	s.ConsumeApprovalGrantScoped = s.consumeGrantForTaskScoped
	return s
}

// 路由表在 routes.go（Handler）；本文件只留基础端点的 handler 与 /api/state 组装。

// handleHealth 是探活端点（桌面端发现端口、脚本判活、排障三处共用）。
//
// T71 只增字段（不改既有字段语义）：version 改为构建注入的版本号（未注入时与
// core.Version 相同）、新增 commit 与 uptimeSec，方便 `arbiter status` 与监控
// 在没有 /api/metrics 时也能看到版本与运行时长。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	readable := s.Store.Healthy() == nil // 连接可应答（仅 SELECT 1），不等于业务状态可读
	started := s.StartedAt
	if started.IsZero() {
		started = processStart
	}
	uptime := s.CurTime().Sub(started)
	if uptime < 0 {
		uptime = 0
	}
	build := buildinfo.Snapshot()
	// R3-V4 C10：停写冻结时健康检查返回 503 + ok=false（状态仍可读），避免部署/守护把
	// 双失败现场当成健康实例继续写；/api/state 仍 200 可读（writesFrozen=true）。
	if frozen, _ := s.Store.WriteFreezeInfo(); frozen {
		// R3-V7 C36：冻结时区分“连接可应答（Healthy/SELECT 1）”与“业务状态可读（Load 能解码）”。
		stateDecodable := stateDecodableForHealth(s.Store, readable)
		apibase.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":                     false,
			"pid":                    os.Getpid(),
			"stateReadable":          readable,
			"stateDecodable":         stateDecodable,
			"version":                build.Version,
			"commit":                 build.Commit,
			"uptimeSec":              int64(uptime / time.Second),
			"writesFrozen":           true,
			"restartProtected":       s.Store.RestartProtected(),
			"freezePersistenceError": s.Store.FreezePersistenceError() != "",
			"detail":                 freezeHealthDetail(s.Store, readable, stateDecodable),
		})
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"pid":           os.Getpid(),
		"stateReadable": readable,
		"version":       build.Version,
		// T71（只增字段）：构建信息 + uptime，供排障脚本判「跑的是哪个版本、跑了多久」。
		"commit":       build.Commit,
		"uptimeSec":    int64(uptime / time.Second),
		"writesFrozen": false,
	})
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	body, err := s.StateSnapshot()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
		return
	}
	// R3-V4 C10：停写冻结对所有调用者可见（只给 bool；原因仅受信桌面可见，避免外部拿到
	// 恢复现场细节/路径）。
	if frozen, freezeReason := s.Store.WriteFreezeInfo(); frozen {
		body["writesFrozen"] = true
		body["restartProtected"] = s.Store.RestartProtected()
		if apibase.IsDesktopRequest(r) {
			body["writeFreezeReason"] = freezeReason
			if pe := s.Store.FreezePersistenceError(); pe != "" {
				body["writeFreezePersistError"] = pe
			}
		}
	} else {
		body["writesFrozen"] = false
	}
	// R2-31 / R3-V1 C3：非受信桌面的本机第三方消费者只拿最小披露（title/label 脱敏、
	// 硬件/设备事实不回传）；受信桌面（X-Arbiter-Client: desktop）保留完整状态。
	if !apibase.IsDesktopRequest(r) {
		redactStateForExternal(body)
	}
	apibase.WriteJSON(w, http.StatusOK, body)
}

// handleAccess 是给其他域/脚本的最小准入查询：只看 canRun/freeUntil。
func (s *Server) handleAccess(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
		return
	}
	body := apibase.AccessView(st, s.CurTime())
	body["ok"] = true
	apibase.WriteJSON(w, http.StatusOK, body)
}

// StateSnapshot 组装 /api/state 的响应（HTTP 与 Wails 外壳共用）。
//
// T80：**探针与设备快照在业务锁外采样**。两者都可能阻塞几百毫秒（CPU 采样是
// 3 个 100ms 点求平均；设备层首次采集要等 nvidia-smi），而 StateSnapshot 的
// 调用频率最高（桌面轮询/AI 脚本/UI）。以前它们在 s.Lock() 里跑，等于每次
// /api/state 都把所有写请求（acquire/release/approve）挡在锁后面 —— 100 个并发
// 状态请求能把写请求的 P95 拉到几百毫秒。探针只读系统事实、不依赖库里状态，
// 先采完再取锁拿状态即可；响应里的 now/state 仍是同一时刻读出的。
func (s *Server) StateSnapshot() (map[string]any, error) {
	p := core.ProbeResult{}
	if s.Probes != nil {
		p = s.Probes.Snapshot()
	}
	// 用户会话 provider 的真实前台事实（TTL 内存快照）并入 ledgers/state。
	s.ApplyForegroundReport(&p)
	// 设备事实层自带 stale-while-revalidate 缓存（TTL 8s，过期先返回旧值再后台刷新），
	// 移出锁同样是为了不让首次采集（最长数秒）挡住写路径。
	devSnap := s.DeviceSnapshot()

	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		return nil, err
	}
	now := s.CurTime()

	usage := core.Usage(st.Leases)
	cal, resv := core.BlocksToLegacy(st.Timetable)

	mode := st.Timetable.ModeAt(now)

	// T20 任务优先级：**读时计算**，不落库、也不重排 tasks 数组（A/B 契约只允许加字段）。
	//   - 原 tasks 数组保持库里顺序（任务域的历史顺序）；
	//   - tasksByPriority 是「按优先级排好的 id 数组」，给界面做列表排序用；
	//   - st 是 Store.Load() 现读出来的，这里原地填充不会写回（StateSnapshot 不 Save）。
	prioCtx := apibase.PriorityContext(st, now)
	scores := make(map[string]int, len(st.Tasks))
	for i := range st.Tasks {
		st.Tasks[i] = priority.Enrich(st.Tasks[i], prioCtx)
		scores[st.Tasks[i].ID] = st.Tasks[i].PriorityScore
	}
	sortedByPriority := priority.SortTasks(st.Tasks, scores)

	// T21：让路中断的任务单独列一份，界面/脚本不必自己从 tasks 里筛状态。
	// 快照在任务的 interrupt 字段里（读时原样带出），这里只做筛选、不改状态。
	preemptedTasks := []core.Task{}
	tasksByPriority := make([]string, 0, len(sortedByPriority))
	for i := range sortedByPriority {
		if sortedByPriority[i].Status == core.TaskPreempted {
			preemptedTasks = append(preemptedTasks, sortedByPriority[i])
			continue // 已让路中断的任务不应再出现在「该跑什么」列表
		}
		tasksByPriority = append(tasksByPriority, sortedByPriority[i].ID)
	}

	needDefaults := map[string]any{}
	for k, v := range s.Policy.NeedDefaults {
		needDefaults[k] = map[string]any{"vramGB": v.VramGB, "ramGB": v.RamGB}
	}
	policyOut := map[string]any{
		"vramHeadroomGB":      s.Policy.VramHeadroomGB,
		"ramHeadroomGB":       s.Policy.RamHeadroomGB,
		"gpuExclusiveLinePct": s.Policy.GPUExclusiveLinePct,
		"gpuShareCeilingPct":  s.Policy.GPUShareCeilingPct,
		"smallTaskMaxVramGB":  s.Policy.SmallTaskMaxVramGB,
		"cpuGatePct":          s.Policy.CPUGatePct,
		// T49：核显共享显存预算上限（按卡模式下核显可用显存 = min(它, RAM/4)）。
		"igpuSharedBudgetGB":  s.Policy.IGPUSharedBudgetGB,
		"needDefaultsGB":      needDefaults,
		"expiredGraceMin":     60,
		"maxOverrunMin":       180,
		"restoreFloorVramGB":  apibase.RestoreFloorVramGB,
		"restoreFloorRamGB":   apibase.RestoreFloorRamGB,
		"restoreLeaseMin":     apibase.RestoreLeaseMin,
		"foregroundProcesses": []string{"yuanshen", "genshinimpact", "zenlesszonezero", "starrail"},
		// T21 抢占阶段 1：让路宽限期 / 自动重排队基础冷却 / 连续让路上限（事实源在 internal/preempt）。
		"yieldGraceSec":     preempt.DefaultYieldGraceSeconds,
		"preemptRequeueSec": preempt.DefaultRequeueDelaySeconds,
		"maxPreempts":       preempt.MaxPreemptsBeforeManual,
		// T22 抢占阶段 2：强制终止的能力边界（UI 据此显示「强制终止」入口与风险文案）。
		"forceKillP1Only":                true,
		"forceKillConfirmRequired":       true,
		"forceKillRequiresProcessReport": true,
		// T22 加固第一轮：强杀默认关闭，必须先用密码在桌面端点开；入口只给桌面 capability，
		// 且上报必须带 per-lease reportToken、root 必须是 holderPid 的后代（四层归属证明）。
		"forceKillEnabled":           st.Settings.ForceKillEnabled,
		"forceKillRequiresPassword":  true,
		"forceKillRequiresAuthToken": true,
		"forceKillLocalDesktopOnly":  true,
		"reportTokenRequired":        true,
		"holderPidRequired":          true,
		"desktopCapabilitySensitive": []string{"settings-write", "processes", "force-kill", "preempt-guard", "p1-priority"},
		"preemptAuthTokenTTLSeconds": int(apibase.PreemptTokenTTL / time.Second),
	}

	// T24：规则列表（含运行时事实 LastFiredAt/FireCount）与任务队列 DAG 摘要。
	// dag 只给「顺序/运行数/上限/环/失败」摘要，完整节点图在 GET /api/dag。
	dagSnap := taskqueue.Snapshot(st)

	// T45（只增字段）：CPU 槽位概况。槽位是「租约名额」，不是 CPU 利用率——
	// 以前把 usage.cpu=1 说成「CPU 1/1 满」，会让人误以为一个核心占满、不能调度前台任务。
	cpuSlots := core.SlotsOf(st.Leases, core.CapacityOf(st), "cpu")
	// T46（只增字段）：CPU 拓扑事实 + 用户预留核 + 放置建议示例。
	// 只提供事实与建议，不改任何准入判定；探针不支持拓扑时退化为同质核。
	cpuTopology := s.CPUTopologyView(st, p)
	// T49 多 GPU 按卡分配：卡模型来自设备事实层。legacy 模式下 ResourceView 原样返回、
	// gpuCards 仍展示（只读事实），只有「多卡 / 只有核显」的机器才会多出卡键并按卡准入。
	cardModel := s.GPUCardModelWithProbe(p)
	gpuCards := gpucards.CardsState(cardModel, st.Leases)

	calInfo := apibase.SchoolCalendarInfo(st, now)
	var currentWeek any = core.WeekOf(st.Timetable.TermStart, now)
	if calInfo.HasTerms {
		// 有学期边界时用校历；假期/停课返回 null，而不是继续线性增长。
		currentWeek = calInfo.WeekNo
	}

	return map[string]any{
		"schemaVersion": st.SchemaVersion,
		"now":           core.TimeOf(now),
		"mode":          string(mode),
		"currentWeek":   currentWeek,
		// 只增字段：旧线性周次，给不兼容 null 的消费方做过渡；新代码用 currentWeek。
		"legacyWeek": core.WeekOf(st.Timetable.TermStart, now),
		"termStart":  st.Timetable.TermStart,
		// 只增字段：校历解析结果（含 inBreak/isTeachingDay/reason）。
		"schoolCalendar": calInfo,
		// T36：settings 走脱敏副本 —— 敏感字段（notifyWechatURL）不进任何 API 响应，
		// 只留 notifyWechatConfigured / notifyWechatHint。规则与实现见 core/redact.go。
		"settings": core.RedactSettings(st.Settings),
		// T42（只增字段）：通知渠道脱敏摘要（id/type/name/enabled/minSeverity/quiet/
		// configured/hint）。密钥只存在 data/notify-channels.json，绝不从这里出去。
		"notifyChannels": s.NotifyChannelSummaries(),
		// T59（只增字段）：自动备份策略 + 上次检查/最新快照事实；encrypted 自 T50 起为生效策略真值。
		"backupAuto": s.BackupAutoState(),
		"resources":  cardModel.ResourceView(st.Resources),
		"slots":      s.ResourceSlotsView(cardModel.ResourceView(st.Resources), st.Leases),
		"networkSpeedTest": map[string]any{
			"measuredKBps":     st.Settings.NetworkMeasuredKBps,
			"singleStreamKBps": st.Settings.NetworkMeasuredSingleKBps,
			"latencyMs":        st.Settings.NetworkSpeedTestLatencyMs,
			"jitterMs":         st.Settings.NetworkSpeedTestJitterMs,
			"source":           st.Settings.NetworkSpeedTestSource,
			"budgetKBps":       st.Settings.NetworkBudgetKBps,
			"at":               st.Settings.NetworkSpeedTestAt,
			"error":            st.Settings.NetworkSpeedTestError,
			"healthAt":         st.Settings.NetworkHealthAt,
			"healthLatencyMs":  st.Settings.NetworkHealthLatencyMs,
			"healthError":      st.Settings.NetworkHealthError,
			"healthSource":     st.Settings.NetworkHealthSource,
		},
		"usage":    usage,
		"cpuSlots": cpuSlots,
		// T46：CPU 拓扑（逻辑核/物理核/SMT 兄弟/P|E/处理器组/affinity/预留核/建议示例）。
		"cpuTopology": cpuTopology,
		// T49（只增字段）：GPU 卡事实 + 每卡槽位/显存/利用率/占用任务。
		// 单卡机器也展示（只读事实）；多卡机器额外出现在 resources/usage 的卡键里。
		"gpuCards": gpuCards,
		// T48（只增字段）：设备事实 + 告警（GPU/磁盘/电源/网络/会话/虚拟化/安全/音频）。
		// 纯展示为主；T49 起「多卡 / 只有核显」的机器会额外用同一份 GPU 列表做按卡
		// 准入（见 gpuCards 与 docs/GPU-CARDS.md），单卡/无设备事实的机器判定不变。
		"devices":         devSnap,
		"ledger":          s.Ledger(st, p),
		"tasks":           apibase.OrEmpty(st.Tasks),
		"tasksByPriority": tasksByPriority,
		// T21：让路中断（preempted）的任务列表 + 中断快照；恢复方式见 interrupt.recoveredAt。
		"preempted": preemptedTasks,
		"leases":    apibase.OrEmpty(st.Leases),
		// generic holder 只读视图（manual-engine / queue-batch / local-model）。
		"holders": s.HoldersView(st),
		// T82：v1 的 debts[] 元素 = 原始令牌对象 + 三个读时计算字段
		// （repayable/repayHint/freeRealGB）。直接 OrEmpty(st.Debts) 会丢这三个字段，
		// 老脚本据此判断「现在能不能还」，所以统一走 v1 兼容视图（apibase.DebtViews）。
		"debts":           apibase.DebtViews(st, p),
		"registry":        apibase.OrEmpty(st.Registry),
		"protected":       apibase.OrEmpty(st.Protected),
		"calendar":        apibase.OrEmpty(cal),
		"reserved":        apibase.OrEmpty(st.Reserved),
		"signinWindows":   apibase.OrEmpty(st.SigninWindows),
		"signinDone":      apibase.SigninDoneToday(st, now),
		"currentSignin":   apibase.CurrentSignin(st, now),
		"currentAway":     apibase.CurrentBlockInfo(st, now, core.PolicyFree),
		"currentReserved": apibase.CurrentBlockInfo(st, now, core.PolicyBusy),
		"access":          apibase.AccessView(st, now),
		"awayWindows":     apibase.AwayWindows(st, now),
		"pending":         apibase.OrEmpty(pendingTasks(st)),
		"expiredLeases":   apibase.OrEmpty(expiredLeases(st)),
		"timetable":       map[string]any{"defaultPolicy": st.Timetable.DefaultPolicy, "termStart": st.Timetable.TermStart, "blocks": apibase.OrEmpty(st.Timetable.Blocks)},
		"policy":          policyOut,
		"reservedLegacy":  resv,
		// T24（只增字段）：规则与 DAG 摘要；rules 里带 cooldown/lastFiredAt/fireCount。
		"rules": apibase.OrEmpty(st.Rules),
		"dag": map[string]any{
			"order":         apibase.OrEmpty(dagSnap.Order),
			"running":       dagSnap.Running,
			"maxConcurrent": dagSnap.MaxConcurrent,
			"cycles":        apibase.OrEmpty(dagSnap.Cycles),
			"failed":        apibase.OrEmpty(dagSnap.Failed),
		},
	}, nil
}

// freezeHealthDetail 生成 /api/health 冻结说明：明确重启保护是否已确认（C22）。
func freezeHealthDetail(st interface {
	RestartProtected() bool
}, readable, stateDecodable bool) string {
	state := "连接不可应答（Healthy/SELECT 1 失败；业务状态无法确认）"
	if readable {
		state = "连接可应答，但业务状态不可读（Load 解码失败）"
		if stateDecodable {
			state = "连接可应答、业务状态可读（Load 解码成功）"
		}
	}
	if !st.RestartProtected() {
		return "当前进程已停写，重启保护未确认（停写哨兵未建立/已丢失）；" + state + "；请保留现场，等待经复核的恢复方案（docs/R3-V5-RECOVERY.md）"
	}
	return "写已冻结（恢复流程中或恢复双失败后停写保全副本）；" + state + "；已接入的写入口（含审批/取租/恢复/lease_keep 等）返回 503 write_frozen，未逐一覆盖的写入口以其实际响应为准（不承诺统一状态码）；重启保护成立；人工恢复说明已暂停（默认 pre-restore 可能加密，不能直接替库/删哨兵/解冻）；请保留现场与冻结，等待经复核的恢复方案（docs/R3-V6-SCOPE.md / docs/R3-V5-RECOVERY.md）"
}

// stateDecodableForHealth 区分连接可应答与业务状态可读（R3-V7 C36）：
// Healthy 仅 SELECT 1；只有安全只读 Load 成功才说明业务 JSON 可解码。
func stateDecodableForHealth(st interface {
	Load() (*core.State, error)
}, readable bool) bool {
	if !readable {
		return false
	}
	if _, err := st.Load(); err != nil {
		return false
	}
	return true
}

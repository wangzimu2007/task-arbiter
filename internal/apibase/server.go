package apibase

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
	"github.com/wangzimu2007/task-arbiter/internal/notify"
	"github.com/wangzimu2007/task-arbiter/internal/notifylog"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// OrEmpty 保证空切片序列化成 [] 而不是 null（v1 的 Python 列表就是这个语义）。
func OrEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Server 持有依赖，便于测试注入。
//
// 字段与拆分前 internal/api.Server 完全一致（只是搬了家）；api.Server 内嵌它，
// 靠字段/方法提升继续以 s.Store、s.Probes、s.CurTime() 的形式使用。
type Server struct {
	Store  *store.DB
	Probes core.Probes
	// Devices 是设备事实探针（T48）：/api/state.devices 与 /api/devices 的展示 + 告警，
	// 以及 T49「多卡 / 只有核显」时的按卡准入（GPU 列表 → internal/gpucards）。
	// nil = 未注入（返回结构完整的「不可用」快照，准入退化为旧的聚合 gpu 路径）。
	// 生产由 cmd/arbiter（真实/禁用）与 cmd/desktop（真实）注入。
	Devices devices.Snapshotter
	Policy  core.AdmitConfig
	Now     func() time.Time
	// StartedAt 是本实例的启动时刻（GET /api/metrics / /api/health 的 uptime 起点）。
	// api.New 默认填 time.Now()；测试可改写成固定时钟以断言 uptime。零值 = 未知
	// （handler 退回包初始化时刻，仍能给出近似 uptime）。
	StartedAt time.Time
	// ConsumeApprovalGrant 是任务域消费 U3 grant 的钩子（由 api.New 注入）。
	// 返回 (错误码, HTTP 状态)；状态 0 表示成功。
	ConsumeApprovalGrant func(id, batchID string, resources map[string]int, vramGB *float64) (string, int)
	// ConsumeApprovalGrantScoped 是多模块 authorizationDetails[] 的消费钩子；
	// 提供 module/action 时使用，缺失时仍走旧 ConsumeApprovalGrant。
	ConsumeApprovalGrantScoped func(id, batchID, module, action string, resources map[string]int, vramGB *float64) (string, int)
	// DurationLog 是实测耗时的追加日志（CSV）。空则写 logs/durations.csv。
	DurationLog string
	// MetricsLog 是资源趋势 CSV 的路径（T34）。空则 <数据目录>/logs/metrics.csv，
	// 数据目录跟随 DataDir / 数据库位置（见 MetricsLogPath）。
	MetricsLog string

	// AffinitySetter 是 CPU 亲和性设置器（T46 自动绑定用）。
	// nil = 未注入：自动绑定会跳过并记日志（不会误改任何进程）。
	// 生产由 cmd/arbiter、cmd/desktop 注入 adapters.SetProcessAffinity；
	// 单测注入假实现来断言「调没调、用什么 mask 调」。
	AffinitySetter AffinitySetter

	// DataDir 是局域网令牌等运行时文件的落点目录；空则跟随数据库所在目录
	// （DB.Path() 的父目录）。单测里指到 t.TempDir()，别把令牌写进仓库。
	DataDir string

	// ---- P0 通知审计（2026-12-03）----
	// NotifyLogPath 是持久化通知日志路径；空则 <数据目录>/logs/notify-deliveries.jsonl。
	// 单测可指到 t.TempDir()，避免写生产日志。
	NotifyLogPath string
	notifyLogOnce sync.Once
	notifyLog     *notifylog.Log
	// notifySendMu 串行化 /api/notify/wechat 与 /api/notify/send 的发送+去重窗口，
	// 防止并发重复推送（量很小，串行代价可忽略）。
	notifySendMu   sync.Mutex
	notifyDedupeMu sync.Mutex
	notifyDedupe   map[string]time.Time
	// 每日摘要：失败类事件落盘，08:30 聚合成一条。
	dailyDigestMu sync.Mutex

	// ListenAddr 是服务实际监听地址（host:port），启动成功后由 cmd/arbiter 的
	// runServeWithDB 注入（ln.Addr().String()）。只用于访问控制里的 Host 校验：
	// localhost 这类主机名必须与服务端口一致才算同源。空 = 未知（嵌入式/单测）时
	// 不校验端口。
	ListenAddr string

	// Proc 是进程树枚举/终止的控制器（T22 抢占阶段 2）。生产由 cmd/arbiter、
	// cmd/desktop 注入 procctl.Default()；单测注入假实现，绝不真的杀进程。
	// nil 时强制终止端点返回「进程控制器不可用」，不会静默成功。
	Proc preempt.Controller

	// HolderPIDLookup 从请求的 RemoteAddr 反查「调用方进程 PID」（T22 加固）。
	//
	// 生产由 api.New 注入 procctl.HolderPID（Windows: GetExtendedTcpTable 按源端口
	// 反查；非 Windows / 反查失败返回 0）。acquire 用它记录租约的 holderPid，
	// /api/processes 与 PlanForceKill 都要求「root 是 holderPid 本身或其后代」。
	// 0 = 未知 → 后续上报/强杀一律 fail-closed 拒绝（错误码 holder_unknown）。
	HolderPIDLookup func(remoteAddr string) int

	// HolderPIDAlive 判断租约 holder 是否还活着。生产由 cmd/arbiter 注入
	// adapters.PIDAlive；nil 时不允许“死 holder release”，保持 fail-closed。
	HolderPIDAlive func(pid int) bool

	mu sync.Mutex // 串行化写操作（SQLite 单连接，简单可靠）

	// 局域网令牌：首次需要时生成/读取一次后缓存；tokenMu 只保护这段初始化。
	tokenMu  sync.Mutex
	lanToken string
	// T52：令牌轮换元数据（lan-token-meta.json，见 lan_token_meta.go）。
	// lanTokenMetaLoaded=false 表示还没读过磁盘元数据（首次用到时懒加载）。
	lanTokenMetaLoaded bool
	lanTokenRotatedAt  time.Time
	lanTokenExpiresAt  time.Time

	// ---- T52：局域网 TLS（可选，默认关闭）----
	//
	// 由 cmd/arbiter 在启动/测试注入：启用后只有 **LAN 通配监听**走 HTTPS，
	// 本机回环监听仍是 HTTP（桌面端/脚本/调度器零改动）。指纹只给已认证桌面端
	// 看（/api/lan-info 的 tls 块），用于手机/PWA 首次信任时人工核对。
	TLSEnabled         bool
	TLSCertFingerprint string

	// ICS 订阅端点的失败计数（按来源主机）：日历客户端没法带自定义请求头，令牌
	// 只能放 query，必须限流/防枚举。icsMu 只保护这张小表，与业务锁无关。
	icsMu    sync.Mutex
	icsFails map[string]icsFailureState

	// ---- T22 加固第一轮：桌面 capability ----
	//
	// desktopCap 是服务启动时生成的 32B 随机 capability（hex，64 字符），
	// 同时写进 %PROGRAMDATA%\arbiter\desktop-cap.txt（ACL: SYSTEM/Admins F + Users R）。
	// 桌面端读文件后放 X-Arbiter-Desktop-Cap 头；服务重启即轮换。
	desktopCapMu   sync.Mutex
	desktopCap     string
	desktopCapPath string
	desktopCapErr  error

	// ---- T22 加固第一轮：强制终止密码 + 短时令牌 ----
	//
	// guardMu 保护失败计数表与令牌表；密码哈希本身在 <数据目录>\force-kill-auth.json。
	guardMu       sync.Mutex
	guardFails    map[string]guardFailState
	preemptSecret []byte
	preemptTokens map[string]time.Time

	// ---- T22 加固第一轮：per-lease 上报令牌（服务端只存哈希） ----
	// 状态每次请求从 DB 重新 Load（Lease.ReportTokenHash 是 json:"-"，不落库），
	// 所以哈希单独放内存索引，租约存活期间有效；释放/强杀时删除，过期时间兜底。
	reportTokMu       sync.Mutex
	reportTokenHashes map[string]reportTokenRecord

	// ---- T22 加固第二轮（P1 身份层）：桌面端进程身份（cap + 镜像路径/哈希 pin） ----
	//
	// DesktopIdentity 是测试/特殊部署的注入点（nil = 真实实现：procctl 反查 PID +
	// QueryFullProcessImageNameW + 文件 SHA-256 + ProgramData/LOCALAPPDATA 的 pin）。
	DesktopIdentity *DesktopIdentity
	// AllowUnverifiedDesktop 只跳过「进程身份」这一层（cap 仍必须正确），
	// 仅供测试/AB 对拍使用：由 cmd/arbiter 从 ARBITER_ALLOW_UNVERIFIED_DESKTOP=1 读取，
	// 生产服务不设置。启动日志会明确警告。
	AllowUnverifiedDesktop bool
	// desktopID 是 pin 与镜像哈希的进程内缓存（见 desktop_identity.go）。
	desktopID desktopIdentityState
	// ForegroundPatterns 是服务端自己的游戏识别名单（不信任 provider 自报）。
	ForegroundPatterns []string

	// ---- 前台事实（用户会话代理上报，内存 TTL，不落库） ----
	foregroundMu    sync.RWMutex
	foregroundRep   ForegroundReport
	foregroundRecv  time.Time
	foregroundToken string

	// P1 execution token：内存一次性凭据，绑定 task/lease/module/action。
	executionMu     sync.Mutex
	executionTokens map[string]*executionTokenRecord

	// WechatHTTPClient 是服务端代发微信推送的 HTTP 客户端注入点（nil = 默认 8s 超时）。
	// 单测/真机验证指向本地假 HTTP 服务；生产不设置，走默认。
	WechatHTTPClient *http.Client

	// 微信推送限流（滑动窗口）：wechatMu 只保护 wechatTimes，与业务锁无关。
	wechatMu    sync.Mutex
	wechatTimes []time.Time

	// ---- T42 通知渠道框架 ----
	// NotifyHTTPClient 是渠道发送的 HTTP 客户端注入点（nil = notify.DefaultHTTPClient：
	// 8s 超时、不跟随重定向、不读系统代理）。单测指向 httptest 的客户端（TLS 假服务）。
	NotifyHTTPClient *http.Client
	// notifyMu 只保护 notifyMgr 的懒初始化，与业务锁无关。
	notifyMu  sync.Mutex
	notifyMgr *notify.Manager

	// ---- T58 业务事件通知 ----
	// NotifyEventsSync 为 true 时业务事件同步分发（仅单测/单机验证用；生产默认异步，
	// 见 notify_events.go）。异步路径的失败只写日志/rule_notify 事件，不影响业务响应。
	NotifyEventsSync bool
	// healthMu 只保护 healthSeen（服务健康状态迁移去重），与业务锁无关。
	healthMu   sync.Mutex
	healthSeen map[string]bool

	// ---- T59 自动备份调度 ----
	// backupMu 只保护 backupMgr 的懒初始化；同一实例保存「上次自动备份结果」，
	// /api/state.backupAuto 与调度循环读同一份内存状态。
	backupMu  sync.Mutex
	backupMgr *backup.Manager

	// ---- T53 关键端点限流 ----
	// rateOnce 保证限流器只按环境变量构建一次；rateLimiter 为 nil = 关闭（env=0）。
	// 桶表在 rateLimiter 内部用独立小锁，不碰业务 mu（限流与业务互不阻塞）。
	rateOnce    sync.Once
	rateLimiter *rateLimiter

	// ---- T53 优雅停止 ----
	// stopping 置位后拒绝新租约（/api/acquire → 503 service_stopping），其余端点不变。
	// 用 atomic.Bool 而不是 mu：停止标记会在处理请求的同时被设置，且不该与业务锁耦合。
	stopping atomic.Bool
}

// CurTime 返回当前时间（原来的未导出 now()）；Now 为测试注入点，未注入时用 time.Now。
func (s *Server) CurTime() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Lock / Unlock 暴露内部互斥锁。
//
// 为什么要导出：领域包要像拆分前一样用同一把锁串行化「读状态 + 组装响应」，
// 而 mu 是未导出字段、内嵌后跨包访问不到。包成方法后语义不变：仍是同一把锁。
func (s *Server) Lock() { s.mu.Lock() }

// Unlock 释放 Lock 拿到的锁。
func (s *Server) Unlock() { s.mu.Unlock() }

// WriteJSON 写出 JSON 响应（v1 契约：不转义 HTML、禁缓存）。
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// DeviceSnapshot 返回设备事实快照（T48），并按「任务数据/日志落点所在盘」生成警告。
//
// 语义：
//   - Devices 未注入时返回结构完整的不可用快照（前端显示「不可用」而不是 0）；
//   - 警告在这里用数据库路径补 targetPaths（任务日志、快照备份都写这个盘）；
//   - **只读**：不写状态、不影响准入；Admit/Allocate 完全不看本方法。
//
// ApplyAdbForegroundAdmission 按设置把 adb 前台事实并入准入探针（默认关闭）。
func (s *Server) ApplyAdbForegroundAdmission(st *core.State, probe core.ProbeResult) core.ProbeResult {
	if st == nil || !st.Settings.ADBForegroundAdmission {
		return probe
	}
	d := s.DeviceSnapshot()
	if d.ADB == nil || !d.ADB.Enabled || !d.ADB.OK || !d.ADB.WindowsForeground || strings.TrimSpace(d.ADB.Package) == "" {
		return probe
	}
	tag := "adb:" + d.ADB.Package
	for _, f := range probe.Foreground {
		if f == tag {
			return probe
		}
	}
	probe.Foreground = append(probe.Foreground, tag)
	return probe
}

func (s *Server) DeviceSnapshot() devices.Snapshot {
	snap := devices.Disabled("设备探针未启用")
	if s.Devices != nil {
		snap = s.Devices.Snapshot()
	}
	var targets []string
	if s.Store != nil {
		if p := s.Store.Path(); p != "" {
			targets = append(targets, p)
		}
	}
	snap.Warnings = devices.BuildWarnings(snap, targets)
	return snap
}

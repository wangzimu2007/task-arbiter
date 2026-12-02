package apibase

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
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
	// Devices 是设备事实探针（T48）：只用于 /api/state.devices 与 /api/devices 的
	// 展示 + 告警，**不参与任何准入判定**。nil = 未注入（返回结构完整的「不可用」快照）。
	// 生产由 cmd/arbiter（真实/禁用）与 cmd/desktop（真实）注入。
	Devices devices.Snapshotter
	Policy  core.AdmitConfig
	Now     func() time.Time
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

	// ListenAddr 是服务实际监听地址（host:port），启动成功后由 cmd/arbiter 的
	// runServeWithDB 注入（ln.Addr().String()）。只用于访问控制里的 Host 校验：
	// localhost 这类主机名必须与服务端口一致才算同源。空 = 未知（嵌入式/单测）时
	// 不校验端口。
	ListenAddr string

	mu sync.Mutex // 串行化写操作（SQLite 单连接，简单可靠）

	// 局域网令牌：首次需要时生成/读取一次后缓存；tokenMu 只保护这段初始化。
	tokenMu  sync.Mutex
	lanToken string

	// ICS 订阅端点的失败计数（按来源主机）：日历客户端没法带自定义请求头，令牌
	// 只能放 query，必须限流/防枚举。icsMu 只保护这张小表，与业务锁无关。
	icsMu    sync.Mutex
	icsFails map[string]icsFailureState

	// WechatHTTPClient 是服务端代发微信推送的 HTTP 客户端注入点（nil = 默认 8s 超时）。
	// 单测/真机验证指向本地假 HTTP 服务；生产不设置，走默认。
	WechatHTTPClient *http.Client

	// 微信推送限流（滑动窗口）：wechatMu 只保护 wechatTimes，与业务锁无关。
	wechatMu    sync.Mutex
	wechatTimes []time.Time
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

package api

// T70：GET /api/ready —— 就绪探针（readiness），与 GET /api/health（liveness）分工：
//
//	/api/health —— 进程活着、HTTP 还在服务、版本/uptime 可读。**只看自身**，
//	               通常 200；仅停写冻结（R3-V4 C10）时 503+ok=false（状态仍可读）。桌面端发现端口、脚本判活用。
//	/api/ready  —— 这个实例现在能不能「正常干活」：状态库可读、写者锁在自己手里、
//	               必要目录可写。任何一项不满足返回 503 + 机器可读的 reasons。
//	               给负载均衡/守护脚本/自监控用：**别把请求发给还在坏事中的实例**。
//
// 语义细节（docs/OBSERVABILITY.md §3 是权威）：
//   - 写者锁：写者实例（serve/service run/桌面可写模式）启动时必须持有 <db>.lock；
//     就绪检查读锁文件的诊断元数据，确认 PID 是本进程。锁文件只作诊断（裁决永远由
//     操作系统句柄完成），但「本进程该持有却读不到自己的锁」说明单写者状态可疑，
//     按未就绪处理（fail-closed，不假装健康）。
//   - 只读实例（桌面默认只读回退）不要求写锁，writerLock.required=false。
//   - 目录可写：数据目录（库文件所在目录）与日志目录各做一次「建临时文件→删」探测；
//     探测失败只报逻辑名（data/logs），**不返回绝对路径**（与 T71 脱敏约定一致）。
//   - 只读：不写库、不改状态；唯一副作用是目录探测用的临时文件（建完立即删除）。
//
// 访问控制：与 /api/state 一致（非令牌豁免）。本机监控/守护默认可用；局域网要令牌。

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// ready 检查原因码（机器可读；响应里只给这些码，不给路径/错误原文）。
const (
	readyReasonDBUnavailable   = "db_unavailable"
	readyReasonDBHealthyFailed = "db_healthy_failed"
	readyReasonStateUnreadable = "state_unreadable"
	readyReasonWriterLock      = "writer_lock_not_held"
	readyReasonDataDir         = "data_dir_not_writable"
	readyReasonLogDir          = "log_dir_not_writable"
	readyReasonWriteFrozen     = "write_frozen"
)

// readyDB 是状态库检查结果。
type readyDB struct {
	OK       bool `json:"ok"`
	Healthy  bool `json:"healthy"`
	Readable bool `json:"readable"`
}

// readyWriterLock 是写者锁检查结果（只读实例 required=false）。
type readyWriterLock struct {
	OK       bool   `json:"ok"`
	Required bool   `json:"required"`
	Role     string `json:"role"` // writer / readonly
	HeldByUs bool   `json:"heldByUs"`
	PID      int    `json:"pid,omitempty"` // 锁文件里记录的持有者 PID（诊断用；仅本进程时填）
}

// readyDir 是单个目录的可写检查结果。
type readyDir struct {
	OK bool `json:"ok"`
}

// readyDirs 是必要目录检查结果。
type readyDirs struct {
	Data readyDir `json:"data"`
	Logs readyDir `json:"logs"`
}

// readyChecks 汇总三类检查。
type readyChecks struct {
	DB         readyDB         `json:"db"`
	WriterLock readyWriterLock `json:"writerLock"`
	Dirs       readyDirs       `json:"dirs"`
}

// readyResponse 是 GET /api/ready 的响应体。
type readyResponse struct {
	OK      bool        `json:"ok"`
	Ready   bool        `json:"ready"`
	Checks  readyChecks `json:"checks"`
	Reasons []string    `json:"reasons"`
}

// handleReady 处理 GET/HEAD /api/ready。
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	resp := s.ReadyStatus()
	status := http.StatusOK
	if !resp.Ready {
		status = http.StatusServiceUnavailable
	}
	apibase.WriteJSON(w, status, resp)
}

// ReadyStatus 做一次就绪检查（HTTP handler 与单测/自监控共用同一实现）。
//
// 失败只归类成原因码，不把路径/错误原文写进响应（错误原文可能含本机绝对路径）。
func (s *Server) ReadyStatus() readyResponse {
	resp := readyResponse{Reasons: []string{}}
	addReason := func(reason string) { resp.Reasons = append(resp.Reasons, reason) }

	// 1) 状态库：连接健康 + 能完整读出一份状态（后者才是「能干活」的判据）。
	if s.Store == nil {
		addReason(readyReasonDBUnavailable)
	} else {
		healthy := s.Store.Healthy() == nil
		s.Lock()
		_, loadErr := s.Store.Load()
		s.Unlock()
		readable := loadErr == nil
		resp.Checks.DB = readyDB{OK: healthy && readable, Healthy: healthy, Readable: readable}
		if !healthy {
			addReason(readyReasonDBHealthyFailed)
		}
		if !readable {
			addReason(readyReasonStateUnreadable)
		}
		// R3-V4 C10：写已冻结（恢复双失败后停写保全副本）→ 不就绪；读已服务但不能再接写。
		if frozen, _ := s.Store.WriteFreezeInfo(); frozen {
			addReason(readyReasonWriteFrozen)
		}

		// 2) 写者锁：写者实例必须确认锁仍在自己手里；只读实例不要求。
		lock := readyWriterLock{Role: "writer", Required: true}
		if s.Store.ReadOnly() {
			lock = readyWriterLock{Role: "readonly", Required: false, OK: true}
		} else {
			info, ok := store.ReadLockInfo(s.Store.Path())
			self := os.Getpid()
			lock.HeldByUs = ok && info.PID == self
			lock.OK = lock.HeldByUs
			if lock.HeldByUs {
				lock.PID = info.PID
			} else {
				addReason(readyReasonWriterLock)
			}
		}
		resp.Checks.WriterLock = lock

		// 3) 必要目录可写（数据目录 = 库文件所在目录；日志目录 = MetricsLogPath 父目录）。
		dataDir := ""
		if p := s.Store.Path(); p != "" {
			dataDir = filepath.Dir(p)
		}
		logDir := prometheusLogDir(s.MetricsLogPath())
		resp.Checks.Dirs = readyDirs{
			Data: readyDir{OK: dirWritable(dataDir)},
			Logs: readyDir{OK: dirWritable(logDir)},
		}
		if !resp.Checks.Dirs.Data.OK {
			addReason(readyReasonDataDir)
		}
		if !resp.Checks.Dirs.Logs.OK {
			addReason(readyReasonLogDir)
		}
	}

	resp.Ready = len(resp.Reasons) == 0
	resp.OK = resp.Ready
	return resp
}

// dirWritable 用「建一个临时文件再删掉」探测目录可写；空目录路径视为不检查（返回 true）。
//
// 为什么不只用 os.Stat / 权限位：Windows ACL 下权限位不可靠，「真的能写」只有写一次
// 才知道。临时文件带 .arbiter-ready- 前缀，异常退出后残留也容易识别/清理。
func dirWritable(dir string) bool {
	if dir == "" {
		return true // 没有可检查的目录（嵌入式/单测）：不因未知信息误报未就绪
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".arbiter-ready-*")
	if err != nil {
		return false
	}
	name := f.Name()
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(name)
		return false
	}
	return os.Remove(name) == nil
}

package apibase

// 优雅停止（T53）。
//
// 背景：服务停止（SCM Stop / Ctrl+C / SIGTERM）时，v2 之前只做两件事：
//   - 停旁路循环；
//   - `http.Server.Shutdown` 等 5 秒在途请求；
//   - 关库。
//
// 这就留下两个缺口：
//  1. 停止过程中 **仍可能签发新租约**（在途 acquire 在 Shutdown 宽限里跑完，把租约
//     写进库）——服务已经要退了，任务却认为"已经拿到资源"，重启前会一直等；
//  2. 没有任何审计痕迹说明"服务是正常停的"，事后无法区分「优雅停止」与「崩溃」。
//
// 本文件补上：
//   - `BeginShutdown` 置位停止标记，`/api/acquire` 立即返回 503 `service_stopping`
//     （release/renew 照旧，运行中任务不会被硬断）；
//   - `WriteShutdownAudit` 写一条 `service_stopping` 审计，detail 带运行中任务数与
//     活跃租约数，作为"停止时状态快照"的证据；
//   - 超时由调用方（cmd/arbiter）按 `ARBITER_STOP_TIMEOUT_SEC` 决定，默认 5 秒。
//
// 不改业务语义：停止路径之外，所有写操作行为不变；租约与任务状态一个字节都不改
// （「不硬断」= 不主动释放/不杀进程，重启后由过期清理按既有规则处理）。

import (
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	// auditServiceStopping 是优雅停止时写入的审计事件 kind。
	//
	// 与 docs/AUDIT-LOG.md 同步：detail = {"reason","at","stateReadable",
	// "runningTasks","activeLeases","preemptedTasks"}，不含任何密钥/路径。
	auditServiceStopping = "service_stopping"
	// shutdownRetryAfterSec 是 503 响应建议的客户端重试间隔（秒）。
	//
	// 停止通常在 5 秒内完成（重启后服务会重新监听）；给 5 秒足够覆盖默认超时。
	shutdownRetryAfterSec = 5
)

// BeginShutdown 置位「正在停止」标记。
//
// 幂等：重复调用无副作用。置位后 `/api/acquire` 返回 503 service_stopping，
// 其它端点（含 release/renew）不受影响 —— 运行中的任务需要能正常交还租约。
func (s *Server) BeginShutdown() {
	s.stopping.Store(true)
}

// Stopping 报告服务是否已进入优雅停止流程。
func (s *Server) Stopping() bool {
	return s.stopping.Load()
}

// RejectIfStopping 在停止期间直接写 503 service_stopping 并返回 true。
//
// 调用方模式：`if s.RejectIfStopping(w) { return }`。
// 响应体只含错误码/说明/建议重试时间，不含内部状态。
func (s *Server) RejectIfStopping(w http.ResponseWriter) bool {
	if !s.Stopping() {
		return false
	}
	w.Header().Set("Retry-After", itoa(shutdownRetryAfterSec))
	WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
		"error":         "service_stopping",
		"detail":        "服务正在优雅停止：不再接受新租约；已运行任务不会被强制中断，重启后按既有过期规则处理",
		"retryAfterSec": shutdownRetryAfterSec,
	})
	return true
}

// itoa 是 strconv.Itoa 的包内小别名（避免为一行引入额外 import；值恒为正）。
func itoa(n int) string {
	if n <= 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[pos:])
}

// ShutdownAuditDetail 采集停止时的状态快照（只读，不改库）。
//
// 读库失败不拦停止：返回 stateReadable=false 并照常写审计（停止路径不能因为
// 库坏了而卡住/跳过留痕）。
func (s *Server) ShutdownAuditDetail() map[string]any {
	now := s.CurTime()
	detail := map[string]any{
		"reason": "service_stop",
		"at":     now.Format("2006-01-02T15:04:05"),
	}
	if s.Store == nil {
		detail["stateReadable"] = false
		return detail
	}
	st, err := s.Store.Load()
	if err != nil {
		detail["stateReadable"] = false
		log.Printf("优雅停止：读取状态快照失败（审计照写）：%v", err)
		return detail
	}
	running, preempted := 0, 0
	for i := range st.Tasks {
		switch st.Tasks[i].Status {
		case core.TaskRunning:
			running++
		case core.TaskPreempted:
			preempted++
		}
	}
	detail["stateReadable"] = true
	detail["runningTasks"] = running
	detail["activeLeases"] = len(st.Leases)
	detail["preemptedTasks"] = preempted
	return detail
}

// WriteShutdownAudit 写一条 service_stopping 审计事件。
//
// 失败只记日志：审计是旁路，不能因为写不进去就让停止流程失败（与其它审计一致）。
func (s *Server) WriteShutdownAudit() {
	detail := s.ShutdownAuditDetail()
	raw, err := json.Marshal(detail)
	if err != nil {
		log.Printf("优雅停止：审计 detail 序列化失败（跳过审计）：%v", err)
		return
	}
	if s.Store == nil {
		return
	}
	at := time.Now()
	if s.Now != nil {
		at = s.CurTime()
	}
	if err := s.Store.InsertEvent(auditServiceStopping, "arbiter", string(raw),
		at.Format("2006-01-02T15:04:05")); err != nil {
		log.Printf("优雅停止：写审计失败（不影响停止）：%v", err)
		return
	}
	log.Printf("优雅停止：已写审计 %s（运行中任务 %v，活跃租约 %v）",
		auditServiceStopping, detail["runningTasks"], detail["activeLeases"])
}

package tasks

// 任务域审计事件（T33）：批准 / 删除。
//
// 事件写 events 表，属于旁路记录：写失败/序列化失败只打日志，绝不影响业务结果
// （与 admin.recordBackupEvent、security 的安全档位事件同一套语义）。
//
// actor 是本机标识：桌面端（X-Arbiter-Client: desktop）→ "desktop"，其它本机
// HTTP 客户端（AI 代理 / 脚本）→ "api"。不是账号体系，只用于区分「谁点的」。

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/obslog"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// 审计事件 kind（写进 events.kind）。新增 kind 时同步更新 docs/AUDIT-LOG.md
// 与前端 audit.* 本地化映射。
const (
	KindTaskApproved = "task_approved"
	KindTaskDeleted  = "task_deleted"
	// T63：失败任务被人工重置回队列（failed → approved/pending）。
	KindTaskReset = "task_reset"
	// T24 任务队列 DAG 的状态机事件。
	KindTaskRetryScheduled = "task_retry_scheduled" // 失败后重新排队
	KindTaskFailed         = "task_failed"          // 重试用尽/放弃
	KindTaskDepFailed      = "task_dep_failed"      // 依赖失败被级联放弃
	KindTaskDepsUpdated    = "task_deps_updated"    // 依赖关系被修改
)

// ActorOfRequest 标记事件是谁触发的：桌面端 / 本机 HTTP 客户端。
//
// 与 admin 包的 actorOfRequest 同一套判定（两个领域包互不依赖，各自持有 5 行）。
func ActorOfRequest(r *http.Request) string {
	if r != nil && strings.EqualFold(r.Header.Get(apibase.HeaderClient), apibase.ClientDesktop) {
		return "desktop"
	}
	return "api"
}

// WithRequestID 在审计 detail 里补一个 requestId 字段（T70，HTTP 入口用）。
//
// 目的：把「一次 HTTP 请求」的结构化日志（含 requestId）与它产生的审计事件对上：
// 两者都带同一个 requestId，排障时按 id 一搜就能把请求、日志、审计串起来。
// 只增一个字段、不改既有字段；桌面绑定/后台循环没有 request id 时原样返回，
// 既有事件形状不变。
func WithRequestID(r *http.Request, detail map[string]any) map[string]any {
	if detail == nil || r == nil {
		return detail
	}
	if id := obslog.RequestID(r); id != "" {
		detail["requestId"] = id
	}
	return detail
}

// RecordEvent 写一条任务审计事件；失败只记日志（业务已经成功，不能因审计写不进去变 500）。
func RecordEvent(base *apibase.Server, kind, actor string, detail map[string]any) {
	if base == nil || base.Store == nil {
		return
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		log.Printf("警告：任务审计事件 %s 序列化失败：%v", kind, err)
		return
	}
	if err := base.Store.InsertEvent(kind, actor, string(raw), base.CurTime().Format("2006-01-02T15:04:05")); err != nil {
		log.Printf("警告：任务审计事件 %s 写入失败（业务已生效）：%v", kind, err)
	}
}

// recordPreemptEvents 把 internal/preempt 状态机产生的审计事件落库（T21）。
//
// 状态机是纯函数（不写库），事件由这里统一写：kind 由 preempt 包定义（见
// internal/preempt/preempt.go），detail 已经是可直接序列化的 map。
// 旁路语义与 RecordEvent 一致：写失败只记日志，不影响已经生效的业务状态。
//
// T58：同一次事件也投给通知渠道（让路请求/超时/已让路/需人工），异步分发、失败
// 只写日志，与本函数的旁路语义一致。
func (s *Server) recordPreemptEvents(events []preempt.Event, actor string) {
	for _, ev := range events {
		RecordEvent(s.Server, ev.Kind, actor, ev.Detail)
		s.NotifyPreemptEvent(ev.Kind, ev.Detail)
	}
}

// RecordTaskReset 写一条 task_reset 事件（T63）。
//
// detail 形状：{"id","title","from":"failed","to":"<新状态>","attempts":重置前失败次数,
// "failureReason":重置前失败原因}。from/to 让审计能回答「这次重置把它放回了 approved
// 还是 pending」；attempts/failureReason 是重置前的现场（重置后这两个字段会被清空）。
// requestID（可选，T70）来自发起请求，写进 detail 便于与结构化日志关联。
func RecordTaskReset(base *apibase.Server, actor string, before, after *core.Task, requestID ...string) {
	if before == nil || after == nil {
		return
	}
	detail := map[string]any{
		"id":    after.ID,
		"title": after.Title,
		"from":  string(before.Status),
		"to":    string(after.Status),
		// 重置前的现场（after 已被清零，必须从 before 取）。
		"attempts":      before.Attempts,
		"failureReason": before.FailureReason,
	}
	addRequestID(detail, requestID...)
	RecordEvent(base, KindTaskReset, actor, detail)
}

// RecordTaskDeleted 写一条 task_deleted 事件。
//
// detail 形状统一为 {"id","title","from":原状态,"to":"deleted"}，HTTP 端点与
// 桌面端 typed 方法共用，保证两种入口在审计日志里长得一样。
// requestID（可选，T70）来自发起请求，写进 detail 便于与结构化日志关联。
func RecordTaskDeleted(base *apibase.Server, actor string, t *core.Task, requestID ...string) {
	if t == nil {
		return
	}
	detail := map[string]any{
		"id":    t.ID,
		"title": t.Title,
		"from":  string(t.Status),
		"to":    "deleted",
	}
	addRequestID(detail, requestID...)
	RecordEvent(base, KindTaskDeleted, actor, detail)
}

// addRequestID 在 detail 里补可选 requestId（空串不写；保持既有事件形状不变）。
func addRequestID(detail map[string]any, requestID ...string) {
	if detail == nil || len(requestID) == 0 {
		return
	}
	if id := strings.TrimSpace(requestID[0]); id != "" {
		detail["requestId"] = id
	}
}

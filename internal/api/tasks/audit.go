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
func RecordTaskReset(base *apibase.Server, actor string, before, after *core.Task) {
	if before == nil || after == nil {
		return
	}
	RecordEvent(base, KindTaskReset, actor, map[string]any{
		"id":    after.ID,
		"title": after.Title,
		"from":  string(before.Status),
		"to":    string(after.Status),
		// 重置前的现场（after 已被清零，必须从 before 取）。
		"attempts":      before.Attempts,
		"failureReason": before.FailureReason,
	})
}

// RecordTaskDeleted 写一条 task_deleted 事件。
//
// detail 形状统一为 {"id","title","from":原状态,"to":"deleted"}，HTTP 端点与
// 桌面端 typed 方法共用，保证两种入口在审计日志里长得一样。
func RecordTaskDeleted(base *apibase.Server, actor string, t *core.Task) {
	if t == nil {
		return
	}
	RecordEvent(base, KindTaskDeleted, actor, map[string]any{
		"id":    t.ID,
		"title": t.Title,
		"from":  string(t.Status),
		"to":    "deleted",
	})
}

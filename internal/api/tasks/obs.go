package tasks

// T70：任务/租约关键路径的结构化日志。
//
// 为什么要专门一层：任务域的写操作是「谁在什么时候动了哪个任务/租约」的唯一事实来源，
// 而旧日志只有自然语言（无法按 taskId 过滤）。这里统一产出结构化行：
//
//	{"ts":"…","level":"info","msg":"task acquired","requestId":"…","taskId":"task-1","leaseId":"lease-ab12…"}
//
// 与审计事件的关系：审计里记 id（task_approved/task_deleted/task_reset 的 detail.id），
// 这里也记 id + requestId；同一请求的日志与审计按 requestId 或 id 都能对上。
// 日志是旁路：写失败/没配日志落点都不影响业务（obslog/slog 自身保证不 panic）。

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/obslog"
)

// logTaskEvent 写一条带 taskId/leaseId 的结构化日志；空 id 不写该字段。
//
// extra 是额外的结构化键值对（如 "result", "yielded"），同样不要放敏感值。
func logTaskEvent(r *http.Request, msg, taskID, leaseID string, extra ...any) {
	attrs := make([]any, 0, 4+len(extra))
	if taskID != "" {
		attrs = append(attrs, "taskId", taskID)
	}
	if leaseID != "" {
		attrs = append(attrs, "leaseId", leaseID)
	}
	attrs = append(attrs, extra...)
	obslog.Logger(r.Context()).Info(msg, attrs...)
}

// logTaskWarn 写一条 warn 级任务日志（业务已生效但值得排障的场景，如审计写失败）。
func logTaskWarn(r *http.Request, msg string, extra ...any) {
	obslog.Logger(r.Context()).Warn(msg, extra...)
}

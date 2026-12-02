package preempt

import (
	"fmt"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 阶段 2 新增的审计事件 kind（写进 events.kind）。新增 kind 时同步
// docs/AUDIT-LOG.md 与前端 audit 映射。
const (
	// KindForceKilled 是「P-1 请求方显式确认后强制终止了持有者进程树并释放租约」。
	KindForceKilled = "task_force_killed"
	// KindForceKillFailed 是强制终止部分/全部失败（任务标 needsManual，不假装成功）。
	KindForceKillFailed = "task_force_kill_failed"
)

// ForceKillReason 生成给人看的中断原因（写进任务的 preemptReason / reason）。
func ForceKillReason(rec *core.ForceKillRecord) string {
	if rec == nil {
		return "抢占强制终止（阶段 2）"
	}
	by := rec.ByTitle
	if by == "" {
		by = rec.ByTaskID
	}
	if rec.AlreadyExited && len(rec.Killed) == 0 {
		if by != "" {
			return fmt.Sprintf("抢占终止：%s 请求让路，目标进程树已自行退出（无需终止）", by)
		}
		return "抢占终止：目标进程树已自行退出（无需终止）"
	}
	if by != "" {
		return fmt.Sprintf("抢占强制终止：%s 请求让路、宽限期后强制终止了 %d 个进程（阶段 2）",
			by, len(rec.Killed))
	}
	return fmt.Sprintf("抢占强制终止：宽限期后强制终止了 %d 个进程（阶段 2）", len(rec.Killed))
}

// ApplyForceKill 在「进程树已全部终止」后把任务推进 preempted 并落中断快照。
//
// 与阶段 1 的 EnterPreempted 共用同一台状态机：任务释放租约、按冷却自动重排队；
// 区别只在快照里标 forceKilled=true 并附强杀结果与进程树，且原因文案说明是强制终止。
// 返回 (事件, 是否成功推进)。调用方负责移除租约与写库。
func ApplyForceKill(st *core.State, t *core.Task, l *core.Lease, rec *core.ForceKillRecord, now time.Time, cfg Config) ([]Event, bool) {
	if st == nil || t == nil || rec == nil {
		return nil, false
	}
	rec.At = core.TimeOf(now)
	rec.Success = true
	rec.Partial = false
	t.ForceKill = rec

	// 强杀成功意味着「阶段 1 的让路超时人工标记」已经失去意义：进程已经停了，
	// 持有者应当按冷却自动重排队，而不是继续卡在 needsManual。这里先清掉旧标记，
	// 再交给 EnterPreempted —— 若是连续让路超限，它会重新标上（防无限互让）。
	t.NeedsManual = false
	t.ManualReason = ""

	snap, events := EnterPreempted(st, t, l, now, cfg)
	if snap == nil {
		return nil, false
	}
	snap.ForceKilled = true
	snap.ForceKill = rec
	if l != nil {
		snap.ProcessReport = l.ProcessReport
	}
	reason := ForceKillReason(rec)
	t.PreemptReason = reason
	t.Reason = reason
	if t.NeedsManual && t.ManualReason != "" {
		// EnterPreempted 因连续让路超限标了 needsManual：保留它的原因，但补上强杀事实。
		t.Reason = reason + "；" + t.ManualReason
	}

	events = append(events, Event{Kind: KindForceKilled, Detail: map[string]any{
		"taskId":  t.ID,
		"title":   t.Title,
		"leaseId": snap.LeaseID,
		"by":      rec.ByTaskID,
		"byTitle": rec.ByTitle,
		"actor":   rec.Actor,
		// 成功的进程数（Failed 只用于调试：拒绝的 PID 不属于本次终止）。
		"killedCount":  len(rec.Killed),
		"failedCount":  len(rec.Failed),
		"preemptCount": t.PreemptCount,
	}})
	return events, true
}

// MarkForceKillFailed 把「部分/全部进程终止失败」落到任务上：标 needsManual、
// 记录逐 PID 失败原因，**不释放租约、不假装成功**（资源可能仍被占着）。
//
// 返回需要写库的审计事件；任务状态不变（仍是 running），由人工决定重试或收尾。
func MarkForceKillFailed(t *core.Task, rec *core.ForceKillRecord, now time.Time) []Event {
	if t == nil || rec == nil {
		return nil
	}
	rec.At = core.TimeOf(now)
	rec.Success = false
	rec.Partial = len(rec.Failed) > 0 && len(rec.Killed) > 0
	t.ForceKill = rec
	reason := fmt.Sprintf("强制终止失败：%d 个进程未终止，需人工处理", len(rec.Failed))
	if rec.Partial {
		reason = fmt.Sprintf("强制终止部分失败：%d 个已终止、%d 个未终止，需人工处理",
			len(rec.Killed), len(rec.Failed))
	}
	if len(rec.Killed) == 0 && len(rec.Failed) == 0 {
		reason = "强制终止失败：没有可终止的进程，需人工处理"
	}
	t.NeedsManual = true
	t.ManualReason = reason
	t.Reason = reason
	return []Event{{Kind: KindForceKillFailed, Detail: map[string]any{
		"taskId":      t.ID,
		"title":       t.Title,
		"by":          rec.ByTaskID,
		"byTitle":     rec.ByTitle,
		"actor":       rec.Actor,
		"killedCount": len(rec.Killed),
		"failedCount": len(rec.Failed),
		"needsManual": true,
		"detail":      reason,
	}}}
}

// ForceKillSucceeded 判断任务是否已经成功强杀过（用于重复请求的幂等响应）。
func ForceKillSucceeded(t *core.Task) bool {
	return t != nil && t.ForceKill != nil && t.ForceKill.Success
}

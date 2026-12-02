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
	// KindForceKillSuperseded 是强杀执行期间任务已完成/释放/进入下一轮：结果不能覆盖
	// 终态，只写审计（detail 含 taskId / leaseId / 当前状态 / 原因）。
	KindForceKillSuperseded = "task_force_kill_superseded"
	// KindForceKillDuplicate 是重复请求命中已落库的强杀结果（幂等；只留痕、不改状态）。
	KindForceKillDuplicate = "task_force_kill_duplicate"

	// ---- T22 加固第一轮：密码/开关/授权审计 ----
	//
	// 这四类事件只记录「谁在什么时候做了什么」，detail 里**绝不**出现密码、
	// 密码哈希、短时令牌或 capability（docs/AUDIT-LOG.md 有字段说明）。
	//   - force_kill_guard_enabled：密码验证通过、功能开关打开；
	//   - force_kill_guard_first_enabled：**首次**设置密码并启用（复审 B：首启抢注
	//     场景必须留审计 —— 用户若没做过这个操作，说明有别的本机程序调过接口）；
	//   - force_kill_guard_disabled：密码验证通过、功能开关关闭；
	//   - force_kill_password_changed：密码被修改（不记新旧密码）；
	//   - preempt_auth_failed：密码校验失败（记来源与失败次数/锁定状态，便于排障）。
	KindForceKillGuardEnabled      = "force_kill_guard_enabled"
	KindForceKillGuardFirstEnabled = "force_kill_guard_first_enabled"
	KindForceKillGuardDisabled     = "force_kill_guard_disabled"
	KindForceKillPasswordChanged   = "force_kill_password_changed"
	KindPreemptAuthFailed          = "preempt_auth_failed"
)

// ForceKillCASVerdict 是一次强杀结果「能不能落到任务上」的判定（状态迁移 CAS）。
//
// 判定的输入只有任务当前状态 + 发起强杀时的租约 id：强杀执行（枚举/终止进程）在状态锁
// 外进行，期间任务可能已经 release 成功、被删除、或进入下一轮运行。没有这个判据就会
// 把 done/新一轮 running 覆盖成 preempted/needsManual（review P1-1）。
type ForceKillCASVerdict int

const (
	// ForceKillCASApply：任务仍是发起强杀时那一轮运行（running + 同一租约），可落库。
	ForceKillCASApply ForceKillCASVerdict = iota
	// ForceKillCASAlready：同一租约的成功强杀结果已落库（幂等命中，直接返回已有结果）。
	ForceKillCASAlready
	// ForceKillCASDuplicate：同一租约已记录**相同**的失败结果（重复命中，不重复标 needsManual）。
	ForceKillCASDuplicate
	// ForceKillCASSuperseded：任务已终态/释放租约/进入下一轮，本次结果必须丢弃。
	ForceKillCASSuperseded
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
//
// **状态迁移 CAS**：只有任务仍是「发起强杀时那一轮运行」（Status=running 且
// t.LeaseID == l.ID）才会推进；否则返回 (nil, false)，调用方必须按 superseded 处理，
// 绝不能再改任务状态（review P1-1：执行期间任务可能已 release 成功）。
// 返回 (事件, 是否成功推进)。调用方负责移除租约与写库。
func ApplyForceKill(st *core.State, t *core.Task, l *core.Lease, rec *core.ForceKillRecord, now time.Time, cfg Config) ([]Event, bool) {
	if st == nil || t == nil || rec == nil || l == nil {
		return nil, false
	}
	if verdict, _ := CheckForceKillCAS(t, l.ID, rec); verdict != ForceKillCASApply {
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
// **状态迁移 CAS**：与 ApplyForceKill 同一判据 —— 只有任务仍是发起强杀时那一轮运行
// （running + 同一租约）才允许标 needsManual；任务已终态/已换租约时返回 (nil, false)，
// 调用方按 superseded 处理（review P1-1：不能把 done 改回 needsManual）。
//
// 返回 (需要写库的审计事件, 是否真的落库)。任务状态不变（仍是 running），由人工决定重试或收尾。
func MarkForceKillFailed(t *core.Task, l *core.Lease, rec *core.ForceKillRecord, now time.Time) ([]Event, bool) {
	if t == nil || rec == nil || l == nil {
		return nil, false
	}
	if verdict, _ := CheckForceKillCAS(t, l.ID, rec); verdict != ForceKillCASApply {
		return nil, false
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
	}}}, true
}

// CheckForceKillCAS 判断一次强杀结果能否落到任务上（状态迁移 CAS）。
//
// 调用方必须持有状态锁、用**锁内重新读到的任务**调用；判据：
//  1. 同一租约的成功强杀结果已经写进中断快照（preempted + interrupt.forceKilled）→
//     Already：重复请求直接返回已有结果，不重复计数/不重复审计；
//  2. 任务仍 running 且 t.LeaseID == leaseID，但已经记录过**逐 PID 相同**的失败结果 →
//     Duplicate：重复请求不重复标 needsManual（结果不同 = 修好后重试，允许落库）；
//  3. 任务仍 running 且 t.LeaseID == leaseID → Apply：允许迁移；
//  4. 其余（done/expired/failed/approved、租约已换、任务被删）→ Superseded：结果必须丢弃。
//
// rec 为 nil 时跳过失败重复判定（用于「并发重复请求在进程已被第一发杀完后」的复核）。
// 返回 (判定, 给人看的原因)；原因会写进审计与 API detail。
func CheckForceKillCAS(t *core.Task, leaseID string, rec *core.ForceKillRecord) (ForceKillCASVerdict, string) {
	if t == nil {
		return ForceKillCASSuperseded, "任务已不存在"
	}
	if leaseID == "" {
		return ForceKillCASSuperseded, "没有可校验的租约 id"
	}
	// 1) 幂等：同一租约的成功强杀结果已落库（任务此刻一定是 preempted；恢复后仍保留快照）。
	if snap := t.Interrupt; snap != nil && snap.ForceKilled && snap.LeaseID == leaseID {
		return ForceKillCASAlready, "同一租约的强杀成功结果已落库"
	}
	if t.Status == core.TaskRunning && t.LeaseID == leaseID {
		// 2) 重复：同一租约、同一批失败 PID/错误 → 不重复标。
		if rec != nil && len(rec.Failed) > 0 && sameFailureResult(t.ForceKill, rec) {
			return ForceKillCASDuplicate, "同一租约已记录相同的强杀失败结果"
		}
		return ForceKillCASApply, ""
	}
	// 3) 终态/换了一轮：给出可解释的原因。
	switch {
	case t.Status != core.TaskRunning && t.LeaseID != "":
		return ForceKillCASSuperseded, fmt.Sprintf("任务已不在运行中（status=%s），不再改写状态", t.Status)
	case t.Status != core.TaskRunning:
		return ForceKillCASSuperseded, fmt.Sprintf("任务已结束（status=%s），不再改写状态", t.Status)
	case t.LeaseID == "":
		return ForceKillCASSuperseded, "任务仍在运行但已释放租约（执行期间已自行结束/释放），不再改写状态"
	default:
		return ForceKillCASSuperseded, fmt.Sprintf("租约已变更（当前 lease=%s，本次强杀 lease=%s），不再改写状态",
			t.LeaseID, leaseID)
	}
}

// sameFailureResult 判断两次失败结果是否「逐 PID 相同」。
//
// 用于区分「并发/重试发出的重复请求」与「修好后再次重试」：前者失败集合完全一样
// （重复命中，不再写状态），后者失败集合会变化（允许把新结果落库）。
func sameFailureResult(prev, next *core.ForceKillRecord) bool {
	if prev == nil || next == nil || prev.Success || next.Success {
		return false
	}
	if len(prev.Failed) != len(next.Failed) {
		return false
	}
	prevErr := make(map[int]string, len(prev.Failed))
	for _, f := range prev.Failed {
		prevErr[f.PID] = f.Error
	}
	for _, f := range next.Failed {
		if msg, ok := prevErr[f.PID]; !ok || msg != f.Error {
			return false
		}
	}
	return true
}

// ForceKillSucceeded 判断任务是否已经成功强杀过（用于重复请求的幂等响应）。
func ForceKillSucceeded(t *core.Task) bool {
	return t != nil && t.ForceKill != nil && t.ForceKill.Success
}

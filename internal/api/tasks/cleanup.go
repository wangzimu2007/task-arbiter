package tasks

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// cleanupStatuses 是模型/自动化可清理的「未运行/已停」状态。
// running 必须有 active lease，done 是历史，二者都不在允许范围。
var cleanupStatuses = map[core.TaskStatus]bool{
	core.TaskApproved:  true,
	core.TaskFailed:    true,
	core.TaskExpired:   true,
	core.TaskPreempted: true,
}

// cleanupRecentRecoverWindow 是「近期恢复」保护窗：任务在让路/人工恢复后 7 天内
// 仍视为有执行意图，不因创建时间老而被自动清理（S1）。
const cleanupRecentRecoverWindow = 7 * 24 * time.Hour

type cleanupRequest struct {
	IDs          []string `json:"ids"`
	Status       string   `json:"status"`
	OlderThanMin int      `json:"olderThanMin"`
	// DryRun 用指针区分「未传=默认预览」与「显式 false=确认删除」。
	DryRun *bool `json:"dryRun"`
	Limit  int   `json:"limit"`
}

type cleanupSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// cleanupProtectReason 返回该任务当前不可清理的保护原因（空 = 可清理）。
//
// S1（Codex RootFixes_Review）：仅按 created 年龄 + approved + 无租约不足以证明
// “闲置可删”。以下任一情况都保留待核：
//   - 仍有效的批准（approvalFresh：ApprovedAt 在 TTL/scope 内）；
//   - 待重试（NextRetryAt 在未来）；尚未消费的重试（MaxAttempts>1 且 Attempts>0 的 approved，即使已到点）；
//   - 近期重置（ResetAt 7 天内）/近期重新排队（RequeuedAt 7 天内）/近期恢复（Interrupt.RecoveredAt 7 天内）；
//   - 被未完成任务依赖（DependsOn 引用）；
//   - 需要人工处理（NeedsManual）；
//   - 缺少可靠活动时间（CreatedAt 零值）。
func cleanupProtectReason(st *core.State, t *core.Task, now time.Time, referenced map[string]bool) string {
	if unreliableActivityTime(t.CreatedAt) {
		return "unknown_activity"
	}
	if approvalFresh(st, t, now) {
		return "approval_valid"
	}
	if t.NextRetryAt != nil && now.Before(t.NextRetryAt.Std()) {
		return "retry_pending"
	}
	// S1-B：启用重试且已失败过、仍 approved 无租约 → 尚未消费的重试（即使已到点）保守保留；
	// 只有 reset（Attempts 清零）或耗尽转 failed 后才会离开此保护。
	if t.Status == core.TaskApproved && t.MaxAttempts > 1 && t.Attempts > 0 {
		return "retry_unconsumed"
	}
	if t.ResetAt != nil && !t.ResetAt.Std().IsZero() && now.Sub(t.ResetAt.Std()) < cleanupRecentRecoverWindow {
		return "recently_reset"
	}
	if t.RequeuedAt != nil && !t.RequeuedAt.Std().IsZero() && now.Sub(t.RequeuedAt.Std()) < cleanupRecentRecoverWindow {
		return "recently_requeued"
	}
	if t.Interrupt != nil && t.Interrupt.RecoveredAt != nil &&
		!t.Interrupt.RecoveredAt.Std().IsZero() &&
		now.Sub(t.Interrupt.RecoveredAt.Std()) < cleanupRecentRecoverWindow {
		return "recently_recovered"
	}
	if t.NeedsManual {
		return "needs_manual"
	}
	if referenced[t.ID] {
		return "dependency_referenced"
	}
	return ""
}

// unreliableActivityTime 判断时间是否不可作为“闲置年龄”依据。
//
// 注意：core.Time 的零值经 JSON（"0001-01-01T00:00:00"）落库再读回会得到
// 0001-01-01 +0800，`IsZero()` 为 false；按年份 <= 1 一并视为未知/不可靠。
func unreliableActivityTime(t core.Time) bool {
	s := t.Std()
	return s.IsZero() || s.Year() <= 1
}

// buildCleanupPlan 在同一份状态快照上计算本次清理计划（不修改 st）。
//
// 语义：
//   - idsProvided=true 时只考虑 want 中的任务；调用方已保证 want 非空（空/全空白在
//     handler 里 400，不再出现“传了空 ids 反而扩大范围”）；
//   - matched 是“符合状态/年龄/保护规则、且排在 limit 内”的候选；
//   - dryRun=true 时全部保留；dryRun=false 时 eligible 的候选进入 deleted（保留其余）；
//   - 预览与执行是两次请求：执行时重新调用本函数，在同一 Store 写锁内复核
//     ID/状态/年龄/租约/保护条件，预览后才获批/重试/恢复/被依赖的任务会被跳过。
func buildCleanupPlan(st *core.State, req cleanupRequest, want map[string]bool, idsProvided bool, now time.Time, dryRun bool) (keep []core.Task, matched, deleted []string, skipped []cleanupSkip) {
	activeLease := map[string]bool{}
	for _, l := range st.Leases {
		if l.TaskID != "" {
			activeLease[l.TaskID] = true
		}
	}
	// 未被“完成/失败”收尾的任务仍引用其前驱：前驱不能删（S1）。
	referenced := map[string]bool{}
	for i := range st.Tasks {
		t := &st.Tasks[i]
		if t.Status == core.TaskDone || t.Status == core.TaskFailed {
			continue
		}
		for _, dep := range t.DependsOn {
			if dep = strings.TrimSpace(dep); dep != "" && dep != t.ID {
				referenced[dep] = true
			}
		}
	}
	keep = make([]core.Task, 0, len(st.Tasks))
	matched = []string{}
	deleted = []string{}
	skipped = []cleanupSkip{}
	status := core.TaskStatus(strings.TrimSpace(req.Status))
	for i := range st.Tasks {
		t := st.Tasks[i]
		if idsProvided && !want[t.ID] {
			keep = append(keep, t)
			continue
		}
		if status != "" && t.Status != status {
			keep = append(keep, t)
			continue
		}
		if !cleanupStatuses[t.Status] {
			keep = append(keep, t)
			if idsProvided {
				skipped = append(skipped, cleanupSkip{ID: t.ID, Reason: "status_" + string(t.Status)})
			}
			continue
		}
		if activeLease[t.ID] || strings.TrimSpace(t.LeaseID) != "" {
			keep = append(keep, t)
			skipped = append(skipped, cleanupSkip{ID: t.ID, Reason: "active_lease"})
			continue
		}
		if reason := cleanupProtectReason(st, &t, now, referenced); reason != "" {
			keep = append(keep, t)
			skipped = append(skipped, cleanupSkip{ID: t.ID, Reason: reason})
			continue
		}
		if req.OlderThanMin > 0 && now.Sub(t.CreatedAt.Std()).Minutes() < float64(req.OlderThanMin) {
			keep = append(keep, t)
			continue
		}
		if len(matched) >= req.Limit {
			keep = append(keep, t)
			continue
		}
		matched = append(matched, t.ID)
		if dryRun {
			keep = append(keep, t)
			continue
		}
		deleted = append(deleted, t.ID)
	}
	return keep, matched, deleted, skipped
}

// handleTaskCleanup 处理 POST /api/tasks/cleanup。
//
// 面向模型/自动化：清理无 active lease 的 approved/failed/expired/preempted 任务。
// 默认 dry-run（只读：直接 Store.Load，不触发状态保存/审计）；必须显式传
// dryRun=false 才删除；最多 200 条。
//
// S1：传入 ids 时必须是非空有效列表（空/全空白 → 400），只清理这些 ID；执行时在
// 同一写锁内复核状态/年龄/租约/保护条件；有效批准、待重试、近期恢复、被未完成任务
// 依赖、NeedsManual、未知创建时间都会跳过并列入 skipped。
//
// S2：删除与 task_cleanup 审计在同一 SQLite 事务里提交（UpdateWithAudit）；保存/
// 审计任一失败 → 整事务回滚并 500（任务仍在、无删除审计）；提交成功后才撤销执行
// token。
func (s *Server) handleTaskCleanup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req cleanupRequest
	if !s.Decode(w, r, &req) {
		return
	}
	dryRun := true
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	if req.Limit <= 0 {
		req.Limit = 50
	}
	if req.Limit > 200 {
		req.Limit = 200
	}
	if len(req.IDs) > 200 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "ids 最多 200 条"))
		return
	}
	// ids 字段一旦出现（非 nil；JSON 的 [] 会解成非 nil 空切片）就必须至少有一个
	// 非空白 ID；否则 400，避免“传空 ids 被当成没传而清全表”。
	idsProvided := req.IDs != nil
	want := map[string]bool{}
	for _, id := range req.IDs {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}
	if idsProvided && len(want) == 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "ids 不能为空或全空白；不限定范围请省略 ids"))
		return
	}
	status := core.TaskStatus(strings.TrimSpace(req.Status))
	if status != "" && !cleanupStatuses[status] {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "cleanable status: approved/failed/expired/preempted"))
		return
	}
	// 预览：只读，不保存、不写审计（S2）。
	if dryRun {
		now := s.CurTime()
		st, err := s.Store.Load()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errBody("internal_error", err.Error()))
			return
		}
		_, matched, _, skipped := buildCleanupPlan(st, req, want, idsProvided, now, true)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "dryRun": true, "matched": matched,
			"deleted": []string{}, "skipped": skipped,
		})
		return
	}

	// 执行：状态删除 + task_cleanup 审计同一 SQLite 事务；after（撤销 token）只在
	// 提交成功后执行（WithStatePersistAfterAudit / mutateAudit 的语义）。
	s.WithStatePersistAfterAudit(w, func(st *core.State, after apibase.AfterCommit, audit apibase.AuditFunc) (int, map[string]any) {
		// 时间在写锁内取：避免“取锁前 now 已过期”的边界（Codex 增量复核建议）。
		now := s.CurTime()
		keep, matched, deleted, skipped := buildCleanupPlan(st, req, want, idsProvided, now, false)
		st.Tasks = keep
		if len(deleted) == 0 {
			return http.StatusOK, map[string]any{
				"ok": true, "dryRun": false, "matched": matched,
				"deleted": []string{}, "skipped": skipped,
			}
		}
		sort.Strings(deleted)
		audit("task_cleanup", ActorOfRequest(r), map[string]any{
			"status": string(status), "dryRun": false, "count": len(deleted),
			"ids": deleted,
		})
		ids := append([]string(nil), deleted...)
		after(func() {
			for _, id := range ids {
				s.RevokeExecutionTokensForTask(id)
			}
		})
		return http.StatusOK, map[string]any{
			"ok": true, "dryRun": false, "matched": matched,
			"deleted": deleted, "skipped": skipped,
		}
	})
}

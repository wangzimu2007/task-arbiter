package tasks

import (
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 任务域专用辅助 ----------

// apiError 是旧设计的错误载体，当前无人使用；保留以缩小本次改动面。
type apiError struct {
	status int
	body   map[string]any
}

func requiresForeground(t *core.Task) bool {
	_, ok := t.Resources["foreground"]
	return ok
}

func isSigninTask(t *core.Task) bool {
	return strings.EqualFold(t.Kind, "signin") || strings.Contains(t.Title, "签到")
}

// FindTask 按 id 找任务。
//
// 导出的原因：api 包的业务动作（DeleteTask/ReleaseTask，桌面壳用）也要同一份实现，
// 跨包只能用导出名；别各抄一份、迟早漂移。
func FindTask(st *core.State, id string) *core.Task {
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			return &st.Tasks[i]
		}
	}
	return nil
}

// applyCreateApprovalRule 按「建任务的批准规则」给任务定状态与原因。
//
// 抽成共用函数的原因：`POST /api/tasks`（建任务）与 `POST /api/tasks/{id}/reset`
// （T63 失败任务重置）必须用**同一份**判定，否则两个入口迟早漂移；规则本身与 v1
// 逐字一致，新建任务的行为/文案不变：
//
//	manual（手动任务）→ approved；签到类 → approved；preapproved → approved；
//	非保留时段（mode=available）→ approved；其余（保留时段）→ pending 等批准。
//
// 注意：这里不碰 ApprovedAt —— 自动批准的 v1 语义就不写它，重置时也不能伪造
// 「刚刚批准过」，否则会绕过保留时段的 60 分钟新鲜度检查。
func applyCreateApprovalRule(st *core.State, t *core.Task, now time.Time) {
	switch {
	case t.Manual:
		t.Status = core.TaskApproved
		t.Reason = "手动任务：直接放行"
	case isSigninTask(t):
		t.Status = core.TaskApproved
		t.Reason = "签到类：不拦截"
	case t.Preapproved:
		t.Status = core.TaskApproved
		t.Reason = "预批准"
	case st.Timetable.ModeAt(now) == core.ModeAvailable:
		t.Status = core.TaskApproved
		t.Reason = "非保留时段，可自动使用"
	default:
		t.Status = core.TaskPending
		t.Reason = "保留时段（" + reservedTitle(st, now) + "），需要批准"
	}
}

// reservedTitle 返回当前命中的保留段标题（v1 的 pending 文案会带上它）。
func reservedTitle(st *core.State, now time.Time) string {
	for i := range st.Reserved {
		w := st.Reserved[i]
		if !w.Enabled {
			continue
		}
		b := core.Block{Days: w.Days, Start: w.Start, End: w.End}
		if b.ActiveAt(nil, now) {
			return w.Title
		}
	}
	return "白天/晚上"
}

// signinRetryAfter 返回「签到窗口还要多久结束」，给 acquire 的 retryAfterSec 用。
func signinRetryAfter(w *core.Window, now time.Time) int {
	s, err := core.ParseClock(w.End)
	if err != nil {
		return 60
	}
	end := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Add(time.Duration(s) * time.Minute)
	if end.Before(now) {
		end = end.Add(24 * time.Hour)
	}
	sec := int(end.Sub(now).Seconds())
	if sec < 1 {
		sec = 1
	}
	return sec
}

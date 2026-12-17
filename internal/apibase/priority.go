package apibase

import (
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
)

// 任务优先级打分的「上下文派生」。
//
// 为什么放在基座：这份上下文被 /api/state 快照（读）与任务域写接口（建任务、
// 钉住优先级后的响应）共用，两处必须看到同一套时间/时段/签到窗口，否则同一个
// 任务在两次请求里会得到不同档位。派生规则与 CurrentSignin 同源，放在一起改。

// SigninWindowRemainingMin 返回当前生效签到窗口的剩余整分钟数。
//
// 没有生效窗口（或窗口已结束）时返回 0 —— 优先级模型把 0 当作「无窗口」，
// 不会触发「窗口即将结束」的加分。
func SigninWindowRemainingMin(st *core.State, now time.Time) int {
	w := CurrentSignin(st, now)
	if w == nil {
		return 0
	}
	_, end, ok := core.Block{Days: w.Days, Start: w.Start, End: w.End}.SpanOn(now)
	if !ok {
		return 0
	}
	remain := end.Sub(now)
	if remain <= 0 {
		return 0
	}
	return int(remain / time.Minute)
}

// PriorityContext 组装一次打分所需的只读上下文（时间、时段、签到窗口紧迫度）。
func PriorityContext(st *core.State, now time.Time) priority.Context {
	return priority.Context{
		Now:                      now,
		Mode:                     st.Timetable.ModeAt(now),
		SigninWindowRemainingMin: SigninWindowRemainingMin(st, now),
		SigninTitleCompat:        st != nil && st.Settings.SigninTitleCompat,
	}
}

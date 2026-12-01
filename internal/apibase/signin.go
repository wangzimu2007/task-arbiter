package apibase

import (
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 签到窗口的共用逻辑。
//
// 为什么放在基座：这段逻辑被三个互不相属的地方共用——
//   - internal/api/tasks 的 acquire（签到窗口里不让非签到前台任务占坑）
//   - internal/api 的签到动作（把窗口标记成今天已完成）
//   - /api/state 快照（currentSignin 字段）
//
// 和 CurrentBlockInfo（课表当前块）同属「跨领域的状态派生」，所以放在基座，
// 而不是塞进某一个领域包、再让其它领域反向依赖它。

// CurrentSignin 返回当前生效的签到窗口。
func CurrentSignin(st *core.State, now time.Time) *core.Window {
	done := doneSet(st)
	for _, off := range []int{0, -1} {
		day := now.AddDate(0, 0, off)
		key := day.Format("2006-01-02")
		for i := range st.SigninWindows {
			w := &st.SigninWindows[i]
			if !w.Enabled {
				continue
			}
			// 按「这一天的实际区间」判断，避免昨天同一条窗口被算成现在生效
			start, end, ok := core.Block{Days: w.Days, Start: w.Start, End: w.End}.SpanOn(day)
			if !ok || now.Before(start) || !now.Before(end) {
				continue
			}
			if windowDaysMatch(w, day) {
				if done[key+"|"+w.ID] {
					continue // 这个窗口今天已经签完，不再拦人
				}
				return w
			}
		}
	}
	return nil
}

// MarkSigninDone 标记某窗口今天完成（v1 语义：之后该窗口不再拦别人）。
func MarkSigninDone(st *core.State, windowID string, ok bool, now time.Time) *core.SigninLogEntry {
	var target *core.Window
	if windowID != "" {
		for i := range st.SigninWindows {
			if st.SigninWindows[i].ID == windowID {
				target = &st.SigninWindows[i]
				break
			}
		}
		if target == nil {
			// 允许写一个不在窗口表里的 id（兼容手工调用）
			target = &core.Window{ID: windowID, Title: "签到"}
		}
	} else {
		target = CurrentSignin(st, now)
		if target == nil {
			// 窗口刚结束 30 分钟内的也算（签到常在窗口尾部完成）
			var best *core.Window
			var bestEnd time.Time
			for i := range st.SigninWindows {
				w := &st.SigninWindows[i]
				if !w.Enabled {
					continue
				}
				end, err := core.ParseClock(w.End)
				if err != nil {
					continue
				}
				endT := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).
					Add(time.Duration(end) * time.Minute)
				if endT.After(now) || now.Sub(endT) > 30*time.Minute {
					continue
				}
				if best == nil || endT.After(bestEnd) {
					best, bestEnd = w, endT
				}
			}
			target = best
		}
	}
	if target == nil {
		return nil
	}
	entry := core.SigninLogEntry{
		Date:     now.Format("2006-01-02"),
		WindowID: target.ID,
		Title:    target.Title,
		DoneAt:   core.TimeOf(now),
		OK:       ok,
	}
	kept := st.SigninLog[:0]
	for _, e := range st.SigninLog {
		if e.Date == entry.Date && e.WindowID == entry.WindowID {
			continue
		}
		kept = append(kept, e)
	}
	st.SigninLog = append(kept, entry)
	return &entry
}

// doneSet 返回"已完成"的 (date|windowId) 集合。
func doneSet(st *core.State) map[string]bool {
	set := map[string]bool{}
	for _, e := range st.SigninLog {
		if e.OK {
			set[e.Date+"|"+e.WindowID] = true
		}
	}
	return set
}

// SigninDoneToday 返回当天已记录的签到条目（给 /api/state 的 signinDone 字段）。
//
// 为什么放在基座：它和 CurrentSignin / MarkSigninDone 是同一条签到链路的
// 「读侧派生」——state 快照与签到域都按同一天、同一个日期格式解释签到日志，
// 日期格式换一处漏一处就会让 signinDone 静默变空。
func SigninDoneToday(st *core.State, now time.Time) []core.SigninLogEntry {
	today := now.Format("2006-01-02")
	out := []core.SigninLogEntry{}
	for _, e := range st.SigninLog {
		if e.Date == today {
			out = append(out, e)
		}
	}
	return out
}

// windowDaysMatch 判断窗口的星期是否包含 day。
func windowDaysMatch(w *core.Window, day time.Time) bool {
	d := int(day.Weekday()+6)%7 + 1
	for _, x := range w.Days {
		if x == d {
			return true
		}
	}
	return false
}

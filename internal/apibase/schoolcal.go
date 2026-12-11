package apibase

import (
	"log"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/schoolcal"
)

// SchoolCalendarInfo 计算当前校历信息。未配置或坏 JSON 返回 Configured=false，
// 调用方 fail-open 回旧 WeekOf 行为；有 terms 时才覆盖周次/过滤 away。
func SchoolCalendarInfo(st *core.State, now time.Time) schoolcal.Info {
	if st == nil || len(st.Settings.SchoolCalendar) == 0 {
		return schoolcal.Info{Date: now.Format("2006-01-02"), IsWeekend: weekend(now)}
	}
	c, err := schoolcal.Parse(st.Settings.SchoolCalendar)
	if err != nil {
		log.Printf("[WARN] 校历解析失败，fail-open 回旧周次：%v", err)
		return schoolcal.Info{Date: now.Format("2006-01-02"), IsWeekend: weekend(now)}
	}
	return c.At(now)
}

// SchoolCalendarAt 是 AwayWindows 逐日过滤用的版本；未配置/坏 JSON 返回空信息。
func SchoolCalendarAt(st *core.State, day time.Time) schoolcal.Info {
	if st == nil || len(st.Settings.SchoolCalendar) == 0 {
		return schoolcal.Info{Date: day.Format("2006-01-02"), IsWeekend: weekend(day)}
	}
	c, err := schoolcal.Parse(st.Settings.SchoolCalendar)
	if err != nil {
		return schoolcal.Info{Date: day.Format("2006-01-02"), IsWeekend: weekend(day)}
	}
	return c.At(day)
}

func weekend(t time.Time) bool {
	return t.Weekday() == time.Saturday || t.Weekday() == time.Sunday
}

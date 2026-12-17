package core

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseClock 把 "HH:MM" 解析成当天的分钟数。"24:00" 返回 1440。
func ParseClock(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "24:00" {
		return 24 * 60, nil
	}
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, fmt.Errorf("时间必须是 HH:MM：%q", s)
	}
	h, err := strconv.Atoi(parts[0])
	if err != nil || h < 0 || h > 23 {
		return 0, fmt.Errorf("小时非法：%q", s)
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 0 || m > 59 {
		return 0, fmt.Errorf("分钟非法：%q", s)
	}
	return h*60 + m, nil
}

// WeekOf 返回 t 落在学期的第几周（第 1 周从 termStart 所在周一开始）。
// termStart 为空或非法时返回 0（表示"不按周次限制"）。
func WeekOf(termStart string, t time.Time) int {
	termStart = strings.TrimSpace(termStart)
	if termStart == "" {
		return 0
	}
	start, err := time.ParseInLocation("2006-01-02", termStart, t.Location())
	if err != nil {
		return 0
	}
	// 对齐到当周周一
	offset := int(start.Weekday()+6) % 7 // 周一=0
	start = start.AddDate(0, 0, -offset)
	start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, t.Location())
	days := int(t.Sub(start).Hours() / 24)
	if days < 0 {
		return 0
	}
	return days/7 + 1
}

// WeekMatches 判断第 week 周是否命中 weeks 规则。
// 支持：""（每周）、"1-16"、"1-16,18"、"3"、"单周"、"双周"。
func WeekMatches(weeks string, week int) bool {
	weeks = strings.TrimSpace(weeks)
	if weeks == "" || week <= 0 {
		return weeks == "" // 没有学期基准时，只有"每周"能放行
	}
	switch weeks {
	case "单周", "odd":
		return week%2 == 1
	case "双周", "even":
		return week%2 == 0
	}
	for _, part := range strings.Split(weeks, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			se := strings.SplitN(part, "-", 2)
			lo, err1 := strconv.Atoi(strings.TrimSpace(se[0]))
			hi, err2 := strconv.Atoi(strings.TrimSpace(se[1]))
			if err1 == nil && err2 == nil && week >= lo && week <= hi {
				return true
			}
			continue
		}
		if n, err := strconv.Atoi(part); err == nil && n == week {
			return true
		}
	}
	return false
}

// containsDay 判断 1..7 的星期集合是否包含 day。
func containsDay(days []int, day int) bool {
	for _, d := range days {
		if d == day {
			return true
		}
	}
	return false
}

// blockRange 把块归一化成 [start, end) 分钟区间；跨零点时 end 会 > 1440。
// 返回 ok=false 表示时间非法。
func (b Block) blockRange() (start, end int, ok bool) {
	s, err1 := ParseClock(b.Start)
	e, err2 := ParseClock(b.End)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	if e <= s {
		e += 24 * 60 // 跨零点
	}
	if b.BufferBefore > 0 {
		s -= b.BufferBefore
		if s < 0 {
			s = 0
		}
	}
	if b.BufferAfter > 0 {
		e += b.BufferAfter
	}
	return s, e, true
}

// ActiveAt 判断块在 t 时刻是否生效（含跨零点与前后缓冲）。
func (b Block) ActiveAt(tt *Timetable, t time.Time) bool {
	s, e, ok := b.blockRange()
	if !ok {
		return false
	}
	// 一次性事件：先算完整区间，再判断 t 是否在 [start,end)（结束时刻不含）；
	// 不受“起始日+次日”限制，可跨第二个午夜/后缓冲越界（C1-A）。
	if strings.TrimSpace(b.Date) != "" {
		rs, re, valid := b.oneOffRange(t.Location())
		if !valid {
			return false
		}
		return !t.Before(rs) && t.Before(re)
	}
	if tt != nil && !b.Weeks.Matches(WeekOf(tt.TermStart, t)) {
		return false
	}
	day := int(t.Weekday()+6)%7 + 1 // 周一=1
	mins := t.Hour()*60 + t.Minute()

	if containsDay(b.Days, day) && mins >= s && mins < e {
		return true
	}
	if e > 24*60 {
		prev := day - 1
		if prev == 0 {
			prev = 7
		}
		if containsDay(b.Days, prev) && mins+24*60 >= s && mins+24*60 < e {
			return true
		}
	}
	return false
}

// spanDetail 返回块的实际覆盖时长与开始分钟（都含前后缓冲，跨零点时 end 会 > 1440）。
// 裁决里的"窄块"与"晚开始"都用这份归一化结果，保证跨零点块与普通块可比。
func (b Block) spanDetail() (spanMin, startMin int, ok bool) {
	s, e, valid := b.blockRange()
	if !valid {
		return 0, 0, false
	}
	return e - s, s, true
}

// blockWins 判断候选块 a 是否应压过当前最优块 b（两者都已确认在 t 时刻命中）。
//
// 规则顺序（显式、与块在数组里的先后无关）：
//  1. Priority 高者胜（越大越优先，0 = 未设置）；
//  2. Priority 相同 → 覆盖时长更窄者胜（更具体的块压过大范围块）；
//  3. 仍相同 → busy 胜（保守：保留 > 可用）；
//  4. 仍相同 → 开始时间更晚者胜（确定性，避免"谁先定义谁生效"）；
//  5. 全都相同（等价块）→ 保留先遍历到的那个：策略一致，只有返回的指针不同。
func blockWins(a *Block, aSpan, aStart int, b *Block, bSpan, bStart int) bool {
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	if aSpan != bSpan {
		return aSpan < bSpan
	}
	ap, bp := policyOrFree(a.Policy), policyOrFree(b.Policy)
	if ap != bp {
		return ap == PolicyBusy
	}
	aa, ba := automationRank(a.Automation), automationRank(b.Automation)
	if aa != ba {
		return aa > ba
	}
	if aStart != bStart {
		return aStart > bStart
	}
	return false
}

// policyOrFree 把空策略按 v1 语义归一成 free（未知取值原样返回，便于规则 3 比较）。
func policyOrFree(p Policy) Policy {
	if p == "" {
		return PolicyFree
	}
	return p
}

// PolicyAt 返回 t 时刻的策略与命中的块（未命中返回 DefaultPolicy, nil）。
//
// 收集所有命中块后按显式规则裁决（见 blockWins）：priority → 窄块 → busy → 晚开始。
// 不再依赖块在数组里的顺序：同一份配置换个录入顺序，结果保持不变。
func (tt *Timetable) PolicyAt(t time.Time) (Policy, *Block) {
	if tt == nil {
		return PolicyFree, nil
	}
	best := -1
	bestSpan, bestStart := 0, 0
	for i := range tt.Blocks {
		b := &tt.Blocks[i]
		if !b.ActiveAt(tt, t) {
			continue
		}
		span, start, ok := b.spanDetail()
		if !ok {
			continue // 时间非法：ActiveAt 已挡住，这里只是兜底
		}
		if best < 0 || blockWins(b, span, start, &tt.Blocks[best], bestSpan, bestStart) {
			best, bestSpan, bestStart = i, span, start
		}
	}
	if best < 0 {
		return policyOrFree(tt.DefaultPolicy), nil
	}
	return policyOrFree(tt.Blocks[best].Policy), &tt.Blocks[best]
}

// Modes 是时间判定的三态（与 v1 的 mode 对齐）。
type Mode string

const (
	ModeAvailable Mode = "available" // 可自动使用
	ModeReserved  Mode = "reserved"  // 保留：需要批准
)

// ModeAt 把策略翻译成 v1 的 mode。
func (tt *Timetable) ModeAt(t time.Time) Mode {
	p, _ := tt.PolicyAt(t)
	if p == PolicyBusy {
		return ModeReserved
	}
	return ModeAvailable
}

// oneOffRange 返回一次性块的完整绝对区间：Date（起始日）+ Start/End（含缓冲）。
//
// 注意：End<=Start 时 blockRange 已按跨午夜加 24h；若再叠加缓冲，区间可能跨过
// 第二个甚至更多午夜（如 23:55–23:50 本来 23h55m，加后缓冲 30 到次日 00:20）。所以
// 一次性块不能只按“起始日+次日”硬编码，必须先算完整 [start,end)，再与查询日求交。
func (b Block) oneOffRange(loc *time.Location) (start, end time.Time, ok bool) {
	d := strings.TrimSpace(b.Date)
	if d == "" {
		return time.Time{}, time.Time{}, false
	}
	s, e, valid := b.blockRange()
	if !valid {
		return time.Time{}, time.Time{}, false
	}
	if loc == nil {
		loc = time.Local
	}
	base, err := time.ParseInLocation("2006-01-02", d, loc)
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	return base.Add(time.Duration(s) * time.Minute), base.Add(time.Duration(e) * time.Minute), true
}

// SpanOn 返回块在 day 这天的实际起止时间（含缓冲；循环块跨零点时 end 落在次日）。
//
// 一次性块（Date 非空）：先由 oneOffRange 算完整区间，再与本日 [00:00, 次日00:00)
// 求交——跨第二个午夜/后缓冲越界也按同一套边界逐日展开（不会只认起始日+次日）。
// 循环块保持原语义（只在起始日返回 base+Start → base+End，跨零点时 end 在次日）。
func (b Block) SpanOn(day time.Time) (start, end time.Time, ok bool) {
	if strings.TrimSpace(b.Date) != "" {
		rs, re, valid := b.oneOffRange(day.Location())
		if !valid {
			return time.Time{}, time.Time{}, false
		}
		dayStart := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location())
		dayEnd := dayStart.AddDate(0, 0, 1)
		s, e := rs, re
		if s.Before(dayStart) {
			s = dayStart
		}
		if e.After(dayEnd) {
			e = dayEnd
		}
		if !e.After(s) {
			return time.Time{}, time.Time{}, false
		}
		return s, e, true
	}
	s, e, valid := b.blockRange()
	if !valid {
		return time.Time{}, time.Time{}, false
	}
	base := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location())
	return base.Add(time.Duration(s) * time.Minute), base.Add(time.Duration(e) * time.Minute), true
}

// ActiveOnDay 判断块在 day 这天是否生效（按星期 + 周次；跨零点块记在起始日）。
//
// 一次性块（Date 非空）：只看具体日期，不参与星期/周次匹配——与 ActiveAt/PolicyAt 同口径。
// 这也是 ICS / forecast / awayWindows / free-slots 的共同入口：此前这里不读 Date，导致
// 一次性 free/busy 块在这些“按天展开”的消费方全部漏掉（R1-calendar-once-consumers）。
func (b Block) ActiveOnDay(tt *Timetable, day time.Time) bool {
	if strings.TrimSpace(b.Date) != "" {
		rs, re, ok := b.oneOffRange(day.Location())
		if !ok {
			return false
		}
		dayStart := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location())
		dayEnd := dayStart.AddDate(0, 0, 1)
		// 与本日有非空交集才生效（区间已含完整跨日/缓冲；可覆盖多个后续日）。
		return rs.Before(dayEnd) && re.After(dayStart)
	}
	d := int(day.Weekday()+6)%7 + 1
	if !containsDay(b.Days, d) {
		return false
	}
	if tt != nil && !b.Weeks.Matches(WeekOf(tt.TermStart, day)) {
		return false
	}
	return true
}

// AdmissionAt 返回 t 时刻的 presence(policy) 与 automation 覆盖层。
// 自动化为空时 inherit：free 全放行，busy 只放 light。
func (tt *Timetable) AdmissionAt(t time.Time) (Policy, Automation) {
	p, b := tt.PolicyAt(t)
	if b == nil {
		return p, AutomationInherit
	}
	return p, NormalizeAutomation(b.Automation)
}

package timetable

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// icsDay 是 RFC 5545 的 BYDAY 两字母码。
var icsDay = map[string]int{
	"MO": 1, "TU": 2, "WE": 3, "TH": 4, "FR": 5, "SA": 6, "SU": 7,
}

// parseICS 解析 iCalendar（.ics）。
//
// 只做「课表常见形态」：
//   - VEVENT 的 SUMMARY 当课名；DTSTART / DTEND 当起止（TZID= 与浮动本地时间都按本地墙上时间）；
//   - RRULE:FREQ=WEEKLY;BYDAY=MO,WE 取星期；没有 BYDAY 时用 DTSTART 的星期；
//   - 没有 DTEND 时用 DURATION 兜底；RDATE 忽略（不展开多次课）。
//
// 全日制（VALUE=DATE）与跨午夜事件各记一条错误行跳过：它们不是「一周固定上课」，
// 硬塞进周课表只会让时间判错。
func parseICS(data []byte) ([]core.Block, []RowError, error) {
	text := string(data)
	if !strings.Contains(strings.ToUpper(text), "BEGIN:VCALENDAR") {
		return nil, nil, errors.New("不是 iCalendar 文件（缺少 BEGIN:VCALENDAR）")
	}

	events := icsEvents(text)
	if len(events) == 0 {
		return nil, nil, errors.New("iCalendar 里没有找到 VEVENT 日程")
	}

	var c collector
	for i, ev := range events {
		rowNo := i + 1 // 第几个 VEVENT
		b, err := icsEventToBlock(ev)
		if err != nil {
			c.fail(rowNo, err.Error())
			continue
		}
		c.add(rowNo, b)
	}
	blocks, errs := c.result()
	return blocks, errs, nil
}

// icsEvents 按 VEVENT 切分并展平折行，返回每个事件的 键→值 表。
func icsEvents(text string) []map[string]string {
	var events []map[string]string
	var cur map[string]string
	for _, line := range unfoldICS(text) {
		switch {
		case strings.EqualFold(line, "BEGIN:VEVENT"):
			cur = map[string]string{}
		case strings.EqualFold(line, "END:VEVENT"):
			if cur != nil {
				events = append(events, cur)
				cur = nil
			}
		default:
			if cur == nil {
				continue
			}
			key, val := splitICSLine(line)
			if key == "" {
				continue
			}
			cur[key] = val
		}
	}
	return events
}

// unfoldICS 按 RFC 5545 展开折行：以空格/Tab 开头的续行并回上一行。
func unfoldICS(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	raw := strings.Split(text, "\n")
	out := make([]string, 0, len(raw))
	for _, ln := range raw {
		if len(ln) > 0 && (ln[0] == ' ' || ln[0] == '\t') && len(out) > 0 {
			out[len(out)-1] += ln[1:]
			continue
		}
		out = append(out, ln)
	}
	return out
}

// splitICSLine 把 "DTSTART;TZID=Asia/Shanghai:20260901T080000" 拆成 (DTSTART, 2026...)。
// 只在第一个冒号处切，值里允许再出现冒号（例如 URL）。
func splitICSLine(line string) (string, string) {
	i := strings.IndexByte(line, ':')
	if i < 0 {
		return "", ""
	}
	head, val := line[:i], line[i+1:]
	if j := strings.IndexByte(head, ';'); j >= 0 {
		head = head[:j] // 参数（TZID=/VALUE=）不参与解析
	}
	return strings.ToUpper(strings.TrimSpace(head)), strings.TrimSpace(val)
}

// icsEventToBlock 把一个 VEVENT 转成块。
func icsEventToBlock(ev map[string]string) (core.Block, error) {
	label := cleanCell(unescapeICS(ev["SUMMARY"]))
	if label == "" {
		return core.Block{}, errors.New("SUMMARY（课程名称）为空")
	}

	start, err := parseICSDateTime(ev["DTSTART"])
	if err != nil {
		return core.Block{}, fmt.Errorf("DTSTART 不对：%w", err)
	}

	endRaw := ev["DTEND"]
	end, err := parseICSDateTime(endRaw)
	if endRaw == "" || err != nil {
		// 没有 DTEND 时用 DURATION 兜底（部分课表导出工具会用 DURATION）。
		dur, derr := parseICSDuration(ev["DURATION"])
		if derr != nil {
			if endRaw == "" {
				return core.Block{}, errors.New("缺少 DTEND，也没有可用的 DURATION")
			}
			return core.Block{}, fmt.Errorf("DTEND 不对：%w", err)
		}
		end = start.Add(dur)
	}

	if !sameISCDate(start, end) {
		return core.Block{}, errors.New("不支持跨午夜日程（DTSTART 与 DTEND 不在同一天）")
	}
	startMins := start.Hour()*60 + start.Minute()
	endMins := end.Hour()*60 + end.Minute()
	if endMins <= startMins {
		return core.Block{}, fmt.Errorf("结束时间必须晚于开始时间（%s → %s）",
			formatMinutes(startMins), formatMinutes(endMins))
	}

	return core.Block{
		Days:   icsDays(ev["RRULE"], start),
		Start:  formatMinutes(startMins),
		End:    formatMinutes(endMins),
		Policy: core.PolicyFree,
		Label:  label,
		Source: "import",
	}, nil
}

// icsDays 从 RRULE 取星期；不是「每周重复」或没有 BYDAY 时退回 DTSTART 的星期几。
func icsDays(rrule string, start time.Time) []int {
	upper := strings.ToUpper(rrule)
	if strings.Contains(upper, "FREQ=WEEKLY") {
		if byday := icsParam(upper, "BYDAY"); byday != "" {
			seen := map[int]bool{}
			var days []int
			for _, code := range strings.Split(byday, ",") {
				if d, ok := icsDayCode(code); ok && !seen[d] {
					seen[d] = true
					days = append(days, d)
				}
			}
			if len(days) > 0 {
				sort.Ints(days)
				return days
			}
		}
	}
	return []int{int(start.Weekday()+6)%7 + 1}
}

// icsParam 取 RRULE 分号列表里的某个参数值。
func icsParam(rrule, name string) string {
	for _, part := range strings.Split(rrule, ";") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 && strings.EqualFold(strings.TrimSpace(kv[0]), name) {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}

// icsDayCode 解析 "MO" / "1MO" / "-1FR" 这种 BYDAY 项。
func icsDayCode(code string) (int, bool) {
	code = strings.ToUpper(strings.TrimSpace(code))
	i := 0
	for i < len(code) && (code[i] == '+' || code[i] == '-' || code[i] >= '0' && code[i] <= '9') {
		i++
	}
	d, ok := icsDay[code[i:]]
	return d, ok
}

// parseICSDateTime 解析 ICS 的日期时间值。
//
// 支持 YYYYMMDDTHHMMSS / YYYYMMDDTHHMM / 带 Z 的 UTC；
// TZID= 参数被忽略——按墙上时间处理（与浮动本地时间一致），这是课表导入的常见预期。
func parseICSDateTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("时间为空")
	}
	utc := strings.HasSuffix(strings.ToUpper(s), "Z")
	if utc {
		s = s[:len(s)-1]
	}

	var (
		layout string
		loc    = time.Local
	)
	switch len(s) {
	case 8:
		return time.Time{}, errors.New("不支持全天事件（只有日期没有时间）")
	case 13: // YYYYMMDDTHHMM
		layout = "20060102T1504"
	case 15: // YYYYMMDDTHHMMSS
		layout = "20060102T150405"
	default:
		return time.Time{}, fmt.Errorf("无法识别的日期时间：%q", s)
	}
	if utc {
		loc = time.UTC
	}
	t, err := time.ParseInLocation(layout, s, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("无法识别的日期时间：%q", s)
	}
	if utc {
		t = t.In(time.Local)
	}
	return t, nil
}

// parseICSDuration 解析 ISO 8601 时长（PT1H30M / P1DT2H），只支持到「天/小时/分钟」。
func parseICSDuration(s string) (time.Duration, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if !strings.HasPrefix(s, "P") {
		return 0, errors.New("没有时长")
	}
	rest := s[1:]
	var days, hours, mins int
	for rest != "" {
		// P 之后、日期与时间之间可以有设计符 T（PT1H30M）：跳过它。
		if rest[0] == 'T' {
			rest = rest[1:]
			continue
		}
		i := 0
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		if i == 0 || i == len(rest) {
			return 0, fmt.Errorf("无法识别的时长：%q", s)
		}
		n := 0
		for _, c := range rest[:i] {
			n = n*10 + int(c-'0')
		}
		switch rest[i] {
		case 'D':
			days = n
		case 'H':
			hours = n
		case 'M':
			mins = n
		default:
			return 0, fmt.Errorf("无法识别的时长：%q", s)
		}
		rest = rest[i+1:]
	}
	d := time.Duration(days)*24*time.Hour + time.Duration(hours)*time.Hour + time.Duration(mins)*time.Minute
	if d <= 0 {
		return 0, errors.New("没有时长")
	}
	return d, nil
}

// sameISCDate 判断两个时间是否同一天（本地时区）。
func sameISCDate(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// unescapeICS 还原 SUMMARY 里的 ICS 转义（\, \; \\ \n）。
func unescapeICS(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n', 'N':
				b.WriteByte(' ')
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

package timetable

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// cleanCell 归一化一个单元格：去 BOM/零宽字符、全角 → 半角、去首尾空白。
//
// 中文课表最常见的两种脏数据是「全角冒号/逗号」（：，；、）和 Excel 带出来的
// 不换行空格（U+00A0），这里统一收掉，后面的解析就不用到处跑同样的替换。
func cleanCell(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(s, "\uFEFF"))
	s = strings.ReplaceAll(s, "\u00A0", " ")
	s = strings.TrimSpace(s)

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= '０' && r <= '９': // 全角数字
			b.WriteRune(r - '０' + '0')
		case r == '：':
			b.WriteByte(':')
		case r == '；':
			b.WriteByte(';')
		case r == '，':
			b.WriteByte(',')
		case r == '、':
			b.WriteByte(',')
		case r == '－' || r == '—' || r == '–' || r == '~' || r == '～':
			b.WriteByte('-')
		case r == '　': // 全角空格
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// ---------- 星期 ----------

// cnDay 是中文数字/星期的映射（"七"与"天/日"都表示周日）。
var cnDay = map[string]int{
	"一": 1, "二": 2, "三": 3, "四": 4, "五": 5, "六": 6, "七": 7, "日": 7, "天": 7,
}

// enDay 是英文星期（含常见缩写）。
var enDay = map[string]int{
	"mon": 1, "monday": 1,
	"tue": 2, "tues": 2, "tuesday": 2,
	"wed": 3, "weds": 3, "wednesday": 3,
	"thu": 4, "thur": 4, "thurs": 4, "thursday": 4,
	"fri": 5, "friday": 5,
	"sat": 6, "saturday": 6,
	"sun": 7, "sunday": 7,
}

// dayPrefixes 是「周一 / 星期一 / 礼拜一」这类写法要剥掉的前缀。
// 不能放单字母 "w"：它会把 "Wed" 剥成 "ed"（实测踩过）。
var dayPrefixes = []string{"星期", "礼拜", "周", "week"}

// parseDays 解析星期列，支持：
//
//	1,3,5   1 3 5   1;3;5   1、3、5   1-5（区间）
//	一,三,五   周一;周三   星期一、星期三   礼拜天
//	Mon,Wed   Monday Wednesday
//
// 空值报错（不猜默认值），非法值报错，重复去掉、结果升序。
func parseDays(s string) ([]int, error) {
	s = cleanCell(s)
	if s == "" {
		return nil, fmt.Errorf("星期不能为空")
	}
	// 区间写法先按 至/到 归一成 -
	for _, sep := range []string{"至", "到"} {
		s = strings.ReplaceAll(s, sep, "-")
	}
	tokens := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '/' || r == '|'
	})

	seen := make(map[int]bool, 7)
	var days []int
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		// 区间：1-5 / 一-五
		if lo, hi, ok := splitDayRange(tok); ok {
			for d := lo; d <= hi; d++ {
				if !seen[d] {
					seen[d] = true
					days = append(days, d)
				}
			}
			continue
		}
		d, err := parseDay(tok)
		if err != nil {
			return nil, err
		}
		if !seen[d] {
			seen[d] = true
			days = append(days, d)
		}
	}
	if len(days) == 0 {
		return nil, fmt.Errorf("星期不能为空")
	}
	sort.Ints(days)
	return days, nil
}

// splitDayRange 把 "1-5" / "一-五" 拆成起止（两端都必须是单个星期）。
func splitDayRange(tok string) (int, int, bool) {
	if !strings.Contains(tok, "-") {
		return 0, 0, false
	}
	parts := strings.SplitN(tok, "-", 2)
	lo, err1 := parseDay(strings.TrimSpace(parts[0]))
	hi, err2 := parseDay(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || lo > hi {
		return 0, 0, false
	}
	return lo, hi, true
}

// parseDay 解析单个星期项：数字 / 中文 / 英文（大小写不敏感）。
func parseDay(tok string) (int, error) {
	tok = strings.ToLower(strings.TrimSpace(tok))
	if tok == "" {
		return 0, fmt.Errorf("星期不能为空")
	}
	if n, err := strconv.Atoi(tok); err == nil {
		if n < 1 || n > 7 {
			return 0, fmt.Errorf("星期必须是 1..7：%q", tok)
		}
		return n, nil
	}
	// 去掉「周 / 星期 / 礼拜 / week」前缀；注意 "周日" 剥完是 "日"。
	for _, p := range dayPrefixes {
		if strings.HasPrefix(tok, p) && len(tok) > len(p) {
			tok = strings.TrimSpace(strings.TrimPrefix(tok, p))
			break
		}
	}
	if d, ok := cnDay[tok]; ok {
		return d, nil
	}
	if d, ok := enDay[tok]; ok {
		return d, nil
	}
	return 0, fmt.Errorf("无法识别的星期：%q", tok)
}

// ---------- 时间 ----------

// parseClockValue 解析时间单元格，返回分钟数（0..1440）与规范化的 "HH:MM"。
//
// 接受：HH:MM / H:MM / HH:MM:SS（秒忽略）、8:00 AM / 11:30 PM、
// 以及 Excel 的时间序列号 0.458333（xlsx/CSV 里常见，1.0 = 24:00）。
// allow24 决定 24:00 是否合法（只有结束时间允许）。
func parseClockValue(s string, allow24 bool) (int, string, error) {
	s = cleanCell(s)
	if s == "" {
		return 0, "", fmt.Errorf("时间不能为空")
	}

	// Excel 时间序列号：0..1 之间的小数（1.0 等于 24:00）。
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		if f < 0 || f > 1 {
			return 0, "", fmt.Errorf("时间必须是 HH:MM（Excel 时间序列号需在 0..1 之间）：%q", s)
		}
		mins := int(math.Round(f * 24 * 60))
		if mins == 24*60 && !allow24 {
			return 0, "", fmt.Errorf("开始时间必须早于 24:00")
		}
		if mins < 0 || mins > 24*60 {
			return 0, "", fmt.Errorf("时间超范围：%q", s)
		}
		return mins, formatMinutes(mins), nil
	}

	// 12 小时制后缀。
	upper := strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	pm := strings.HasSuffix(upper, "PM")
	am := strings.HasSuffix(upper, "AM")
	if pm || am {
		upper = strings.TrimSuffix(strings.TrimSuffix(upper, "PM"), "AM")
	}

	parts := strings.Split(upper, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, "", fmt.Errorf("时间必须是 HH:MM：%q", s)
	}
	h, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, "", fmt.Errorf("时间必须是 HH:MM：%q", s)
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 0 || m > 59 {
		return 0, "", fmt.Errorf("分钟非法：%q", s)
	}
	if pm && h < 12 {
		h += 12
	}
	if am && h == 12 {
		h = 0
	}
	if h < 0 || h > 24 {
		return 0, "", fmt.Errorf("小时非法：%q", s)
	}
	if h == 24 && m != 0 {
		return 0, "", fmt.Errorf("24 点只能是 24:00：%q", s)
	}
	mins := h*60 + m
	if mins == 24*60 && !allow24 {
		return 0, "", fmt.Errorf("开始时间必须早于 24:00")
	}
	return mins, formatMinutes(mins), nil
}

// formatMinutes 把分钟数格式化成 "HH:MM"（1440 → "24:00"）。
func formatMinutes(mins int) string {
	return fmt.Sprintf("%02d:%02d", mins/60, mins%60)
}

// ---------- 周次 ----------

// parseWeeks 解析可选的周次范围；两端都空表示「不限周次」。
//
// 只给一端视为不完整（报错而不是猜一个），保证导入结果可解释。
func parseWeeks(from, to string) (core.WeekSet, error) {
	from = cleanCell(from)
	to = cleanCell(to)
	if from == "" && to == "" {
		return core.WeekSet{}, nil
	}
	if from == "" || to == "" {
		return core.WeekSet{}, fmt.Errorf("起始周与结束周必须同时填写")
	}
	lo, err := parseWeekNo(from, "起始周")
	if err != nil {
		return core.WeekSet{}, err
	}
	hi, err := parseWeekNo(to, "结束周")
	if err != nil {
		return core.WeekSet{}, err
	}
	if lo > hi {
		return core.WeekSet{}, fmt.Errorf("起始周不能大于结束周（%d > %d）", lo, hi)
	}
	return core.WeekSpec(fmt.Sprintf("%d-%d", lo, hi)), nil
}

// parseWeeksCell 解析单独的「周次」列（可选，优先于起始周/结束周）。
//
// 接受 "1-16"、"1,3,5"、"单周"、"双周"、"odd"、"even" —— v1 的 WeekSet 原生支持这些规则。
func parseWeeksCell(s string) (core.WeekSet, error) {
	s = cleanCell(s)
	if s == "" {
		return core.WeekSet{}, nil
	}
	lower := strings.ToLower(s)
	switch lower {
	case "单周", "odd":
		return core.WeekSpec("单周"), nil
	case "双周", "even":
		return core.WeekSpec("双周"), nil
	}
	// 逐段校验，免得把 "abc" 这种脏值写进课表。
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			se := strings.SplitN(part, "-", 2)
			if _, err := parseWeekNo(se[0], "周次"); err != nil {
				return core.WeekSet{}, err
			}
			if _, err := parseWeekNo(se[1], "周次"); err != nil {
				return core.WeekSet{}, err
			}
			continue
		}
		if _, err := parseWeekNo(part, "周次"); err != nil {
			return core.WeekSet{}, err
		}
	}
	// 归一成 v1 认的规则串（去空格、统一英文逗号）
	norm := strings.Join(strings.Split(strings.ReplaceAll(s, " ", ""), ","), ",")
	return core.WeekSpec(norm), nil
}

// parseWeekNo 校验单个周次：1..60 的整数。
func parseWeekNo(s, what string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > 60 {
		return 0, fmt.Errorf("%s必须是 1..60 的整数：%q", what, s)
	}
	return n, nil
}

// ---------- 颜色 ----------

// parseColor 解析可选的底色列：只接受 #rrggbb（大小写都行），其它内容按备注忽略。
//
// 备注与颜色共用一列（很多课表模板就叫「备注/颜色」），而 core.Block 没有备注字段，
// 所以非颜色文字直接丢弃、不报错——报错会让一张正常的表整列被判坏。
func parseColor(s string) string {
	s = strings.ToLower(cleanCell(s))
	if len(s) != 7 || s[0] != '#' {
		return ""
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return s
}

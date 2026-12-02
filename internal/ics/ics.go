// Package ics 生成 RFC 5545（iCalendar）文本，供 GET /api/ics 只读订阅使用。
//
// 只做一件事：把已经算好时间的事件渲染成合法的 .ics 文本。它**不读状态、不碰
// 网络、不碰文件** —— 状态到事件的映射留在 internal/api/ics（HTTP 层），这里只有
// 纯函数，便于把转义 / 折行 / 时区这类容易出错、又必须逐字节正确的规则单独测。
//
// 时间一律以 UTC（DTSTART;...:YYYYMMDDTHHMMSSZ 的 Z 形式）输出：这样不需要
// VTIMEZONE，任何订阅端（Google 日历 / Apple 日历 / Thunderbird）都能直接解析；
// 本地时区的换算由调用方在构造 time.Time 时完成（time.Time 自带位置）。
package ics

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// LineMaxOctets 是 RFC 5545 §3.1 的内容行上限（75 octets，不含 CRLF）。
	LineMaxOctets = 75
	// continuationPrefix 是折行续行的前缀（一个空格，算在 75 octets 之内）。
	continuationPrefix = " "
	// crlf 是 iCalendar 唯一允许的换行。
	crlf = "\r\n"
	// timeFormatUTC 是 UTC 日期时间格式（RFC 5545 DATE-TIME, UTC form）。
	timeFormatUTC = "20060102T150405Z"
	// TimeFormatUTC 导出给调用方/测试构造查询区间时复用（与线上输出同一格式）。
	TimeFormatUTC = timeFormatUTC
	// prodID 是 iCalendar 产品标识；订阅端用它区分日历来源。
	prodID = "-//task-arbiter//Calendar Feed//EN"
)

// Event 是一个 VEVENT 的渲染输入。
//
// 时间必须是有效区间（End 晚于 Start）；Build 会跳过无效事件而不是输出半个日历，
// 调用方应保证事件来自可信的时间换算（见 internal/api/ics 的事件组装）。
type Event struct {
	// UID 在日历内必须唯一且稳定（重复拉取时订阅端靠它去重/更新）。
	// 允许任意字符串；Build 会清掉换行等控制字符。
	UID string
	// Summary 是日历条目标题（会按 text 类型转义）。
	Summary string
	// Description 是说明（可含换行，会转义成字面量 \n）。
	Description string
	// Location 可选。
	Location string
	// Start / End 是事件起止时间（任意时区，输出时统一转 UTC）。
	Start time.Time
	End   time.Time
	// Status 可选：CONFIRMED（默认）/ TENTATIVE / CANCELLED。
	Status string
	// Categories 可选（逗号分隔的类别字符串由本包转义并拼接，不在这里拆）。
	Categories []string
	// Transparent=true 输出 TRANSP:TRANSPARENT（不影响忙闲），默认 OPAQUE。
	Transparent bool
}

// Options 是 VCALENDAR 级属性。
type Options struct {
	// Name 是日历名（X-WR-CALNAME），订阅端显示的日历标题。
	Name string
	// Timezone 是 X-WR-TIMEZONE 提示（事件时间仍是 UTC，这里只是给订阅端一个
	// 用户可读的本地时区名；为空则省略该属性）。
	Timezone string
	// RefreshHint 是订阅端建议的刷新间隔（REFRESH-INTERVAL / X-PUBLISHED-TTL 都
	// 用它，PT1H 之类）；<=0 时默认 1 小时。
	RefreshHint time.Duration
	// Now 是 DTSTAMP 的时刻；零值用创建时的本地当前时间（仅测试会传固定值）。
	Now time.Time
}

// EscapeText 按 RFC 5545 §3.3.11 转义 TEXT 值：
// 反斜杠 → \\、分号 → \;、逗号 → \,、换行 → 字面量 \n（反斜杠 + n）。
// 回车直接丢弃（\r\n 归一化），其它控制字符（< 0x20）也丢弃，避免生成的
// 内容里出现 illegal 字节。UTF-8 非控制字符原样保留。
func EscapeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case ';':
			b.WriteString(`\;`)
		case ',':
			b.WriteString(`\,`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			// 丢弃：换行已经由 \n 表达，再写一个会变成两个空行
		default:
			if r < 0x20 || r == 0x7f {
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sanitizeUID 只做最小清洗：UID 不是 TEXT 类型，不做 \\ / \; 转义，但换行会破坏
// 行结构，必须去掉；也顺手去掉其它控制字符。
func sanitizeUID(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\r' || r == '\n' || r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// FoldLine 按 RFC 5545 §3.1 折行：每行不超过 75 octets（字节，不是字符），
// 续行以单个空格开头（该空格也计入 75）。不会把一个 UTF-8 字符切成两半 ——
// 中文标题折行必须按 rune 边界，否则订阅端会显示乱码。
func FoldLine(line string) string {
	line = strings.ReplaceAll(line, "\r", "")
	line = strings.ReplaceAll(line, "\n", "")
	if len(line) <= LineMaxOctets {
		return line
	}
	var b strings.Builder
	b.Grow(len(line) + len(line)/LineMaxOctets*3)
	limit := LineMaxOctets
	count := 0
	for _, r := range line {
		size := utf8.RuneLen(r)
		if size < 0 { // 非法字节：按 1 字节写出，避免丢内容
			size = 1
		}
		if count+size > limit {
			b.WriteString(crlf)
			b.WriteString(continuationPrefix)
			count = len(continuationPrefix)
			limit = LineMaxOctets
		}
		b.WriteRune(r)
		count += size
	}
	return b.String()
}

// FormatUTCTime 把时间格式化成 iCalendar 的 UTC 形式（20261202T010203Z）。
func FormatUTCTime(t time.Time) string { return t.UTC().Format(timeFormatUTC) }

// Build 把事件渲染成完整 VCALENDAR 文本（CRLF 结尾，含尾部空行）。
//
// 无效事件（UID 为空 / End 不晚于 Start / 时间零值）会被跳过：订阅端遇到半个
// 事件会报错，宁可少一条也不能生成坏日历。返回的文本即使 events 为空也是合法的
// 空日历（订阅端应显示「暂无日程」）。
func Build(events []Event, opts Options) string {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = "task-arbiter"
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	refresh := opts.RefreshHint
	if refresh <= 0 {
		refresh = time.Hour
	}

	header := []string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:" + prodID,
		"CALSCALE:GREGORIAN",
		"METHOD:PUBLISH",
		"X-WR-CALNAME:" + EscapeText(name),
		"X-WR-TIMEZONE:" + EscapeText(strings.TrimSpace(opts.Timezone)),
		"REFRESH-INTERVAL;VALUE=DURATION:" + durationValue(refresh),
		"X-PUBLISHED-TTL:" + durationValue(refresh),
	}
	if strings.TrimSpace(opts.Timezone) == "" {
		// 空时区不输出（会变成 X-WR-TIMEZONE: 这种订阅端可能报错的空值）
		header = append(header[:6], header[7:]...)
	}

	var b strings.Builder
	for _, line := range header {
		b.WriteString(FoldLine(line))
		b.WriteString(crlf)
	}

	stamp := FormatUTCTime(now)
	for _, ev := range events {
		if !ev.valid() {
			continue
		}
		lines := []string{
			"BEGIN:VEVENT",
			"UID:" + sanitizeUID(ev.UID),
			"DTSTAMP:" + stamp,
			"DTSTART:" + FormatUTCTime(ev.Start),
			"DTEND:" + FormatUTCTime(ev.End),
			"SUMMARY:" + EscapeText(ev.Summary),
		}
		if desc := strings.TrimSpace(ev.Description); desc != "" {
			lines = append(lines, "DESCRIPTION:"+EscapeText(desc))
		}
		if loc := strings.TrimSpace(ev.Location); loc != "" {
			lines = append(lines, "LOCATION:"+EscapeText(loc))
		}
		if status := normalizeStatus(ev.Status); status != "" {
			lines = append(lines, "STATUS:"+status)
		}
		if len(ev.Categories) > 0 {
			cats := make([]string, 0, len(ev.Categories))
			for _, c := range ev.Categories {
				c = strings.TrimSpace(c)
				if c == "" {
					continue
				}
				cats = append(cats, EscapeText(c))
			}
			if len(cats) > 0 {
				lines = append(lines, "CATEGORIES:"+strings.Join(cats, ","))
			}
		}
		if ev.Transparent {
			lines = append(lines, "TRANSP:TRANSPARENT")
		} else {
			lines = append(lines, "TRANSP:OPAQUE")
		}
		lines = append(lines, "END:VEVENT")
		for _, line := range lines {
			b.WriteString(FoldLine(line))
			b.WriteString(crlf)
		}
	}

	b.WriteString("END:VCALENDAR")
	b.WriteString(crlf)
	return b.String()
}

// valid 判断事件能否渲染：UID 非空、时间非零、End 严格晚于 Start。
func (ev Event) valid() bool {
	if strings.TrimSpace(sanitizeUID(ev.UID)) == "" {
		return false
	}
	if ev.Start.IsZero() || ev.End.IsZero() {
		return false
	}
	return ev.End.After(ev.Start)
}

// normalizeStatus 归一化 STATUS；未知/空返回空串（不输出该行）。
func normalizeStatus(s string) string {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "CONFIRMED", "TENTATIVE", "CANCELLED":
		return strings.ToUpper(strings.TrimSpace(s))
	}
	return ""
}

// durationValue 把时长渲染成 RFC 5545 DURATION（只支持小时/分钟，够订阅提示用）。
func durationValue(d time.Duration) string {
	if d < time.Minute {
		d = time.Minute
	}
	// 按分钟取整，避免 PT1H0M59S 这种噪音；订阅提示不需要秒级
	mins := int(d / time.Minute)
	h := mins / 60
	m := mins % 60
	var b strings.Builder
	b.WriteString("PT")
	if h > 0 {
		b.WriteString(strconv.Itoa(h))
		b.WriteString("H")
	}
	if m > 0 {
		b.WriteString(strconv.Itoa(m))
		b.WriteString("M")
	}
	if h == 0 && m == 0 {
		b.WriteString("1M")
	}
	return b.String()
}

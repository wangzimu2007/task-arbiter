package ics

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// shanghai 固定东八区，避免测试依赖机器时区（服务器与 CI 可能不同）。
func shanghai(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("加载 Asia/Shanghai 失败：%v", err)
	}
	return loc
}

func fixedNow() time.Time {
	return time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC)
}

// joinLines 把 VCALENDAR 拆成逻辑行（去掉折行续行的前导空格），便于断言。
func logicalLines(text string) []string {
	raw := strings.Split(strings.TrimSuffix(text, "\r\n"), "\r\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if strings.HasPrefix(line, " ") && len(out) > 0 {
			out[len(out)-1] += strings.TrimPrefix(line, " ")
			continue
		}
		out = append(out, line)
	}
	return out
}

func hasLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

// ---------- 转义（RFC 5545 §3.3.11）----------

func TestEscapeText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"普通标题", "普通标题"},
		{`反斜杠 \`, `反斜杠 \\`},
		{`分号;逗号,`, `分号\;逗号\,`},
		{"换行\n第二行", `换行\n第二行`},
		{"回车\r\n混合\n", `回车\n混合\n`},
		{"控制字符\x01\x02", "控制字符"},
		{"制表\t保留", "制表\t保留"}, // 0x09 不是「< 0x20 且非换行」要丢的？制表符是 0x09 < 0x20，会被丢弃
	}
	// 修正制表符用例：EscapeText 丢弃所有 <0x20 的控制字符，制表符也丢
	cases[len(cases)-1].want = "制表保留"
	for _, c := range cases {
		if got := EscapeText(c.in); got != c.want {
			t.Errorf("EscapeText(%q) = %q，want %q", c.in, got, c.want)
		}
	}
}

// 转义顺序必须正确：先处理反斜杠，再处理分号/逗号，否则 `\;` 会被二次转义。
func TestEscapeTextDoesNotDoubleEscape(t *testing.T) {
	if got, want := EscapeText(`a\;b`), `a\\\;b`; got != want {
		t.Fatalf("EscapeText(%q) = %q，want %q", `a\;b`, got, want)
	}
}

// ---------- 折行（RFC 5545 §3.1：75 octets，按字节不按字符）----------

func TestFoldLineShortUnchanged(t *testing.T) {
	line := "SUMMARY:短标题"
	if got := FoldLine(line); got != line {
		t.Fatalf("短行不该折：%q", got)
	}
}

func TestFoldLineSortByOctets(t *testing.T) {
	line := "SUMMARY:" + strings.Repeat("a", 100)
	folded := FoldLine(line)
	parts := strings.Split(folded, "\r\n")
	if len(parts) < 2 {
		t.Fatalf("长行应折成多行：%q", folded)
	}
	for i, p := range parts {
		if i > 0 && !strings.HasPrefix(p, " ") {
			t.Fatalf("续行必须以空格开头：%q", p)
		}
		if len(p) > LineMaxOctets {
			t.Fatalf("第 %d 行 %d octets 超过上限 %d：%q", i, len(p), LineMaxOctets, p)
		}
	}
	if got := strings.ReplaceAll(strings.ReplaceAll(folded, "\r\n ", ""), "\r\n", ""); got != line {
		t.Fatalf("折行后内容必须可无损还原：got %q want %q", got, line)
	}
}

// 中文按 rune 边界折：每行都不超过 75 字节，且不能出现半个 UTF-8 字符
// （utf8.RuneCountInString 之外再逐行 ValidString 一遍，防"看起来对但字节被切"）。
func TestFoldLineUTF8Boundary(t *testing.T) {
	line := "SUMMARY:" + strings.Repeat("高等代数与自动排期", 12)
	folded := FoldLine(line)
	parts := strings.Split(folded, "\r\n")
	for i, p := range parts {
		if len(p) > LineMaxOctets {
			t.Fatalf("第 %d 行 %d octets 超限：%q", i, len(p), p)
		}
		if !utf8.ValidString(p) {
			t.Fatalf("第 %d 行不是合法 UTF-8（字符被切开）：%q", i, p)
		}
	}
	restored := strings.ReplaceAll(strings.ReplaceAll(folded, "\r\n ", ""), "\r\n", "")
	if restored != line {
		t.Fatalf("中文折行还原失败：got %q", restored)
	}
}

// ---------- Build：头部 / CRLF / 空日历 ----------

func TestBuildEmptyCalendarIsValid(t *testing.T) {
	text := Build(nil, Options{Name: "我的日程", Timezone: "Asia/Shanghai", Now: fixedNow()})
	if !strings.HasPrefix(text, "BEGIN:VCALENDAR\r\n") {
		t.Fatalf("缺 VCALENDAR 头：%q", text)
	}
	if !strings.HasSuffix(text, "END:VCALENDAR\r\n") {
		t.Fatalf("缺 VCALENDAR 尾：%q", text)
	}
	if strings.Contains(strings.ReplaceAll(text, "\r\n", ""), "\n") {
		t.Fatalf("iCalendar 只允许 CRLF，出现了裸 LF")
	}
	lines := logicalLines(text)
	for _, want := range []string{
		"VERSION:2.0",
		"PRODID:" + prodID,
		"CALSCALE:GREGORIAN",
		"METHOD:PUBLISH",
		"X-WR-CALNAME:我的日程",
		"X-WR-TIMEZONE:Asia/Shanghai",
		"REFRESH-INTERVAL;VALUE=DURATION:PT1H",
		"X-PUBLISHED-TTL:PT1H",
	} {
		if !hasLine(lines, want) {
			t.Errorf("缺头部行 %q；实际：%v", want, lines)
		}
	}
}

func TestBuildEmptyTimezoneOmitted(t *testing.T) {
	text := Build(nil, Options{Now: fixedNow()})
	if strings.Contains(text, "X-WR-TIMEZONE:") {
		t.Fatalf("空时区不该输出 X-WR-TIMEZONE：%q", text)
	}
	if !strings.Contains(text, "X-WR-CALNAME:task-arbiter") {
		t.Fatalf("空日历名应有默认值：%q", text)
	}
}

// 非零 Now 用于 DTSTAMP；同一批事件两次构建字节完全一致（订阅端可做 ETag 式比较）。
func TestBuildDeterministic(t *testing.T) {
	loc := shanghai(t)
	ev := Event{UID: "u1", Summary: "高数", Start: time.Date(2026, 12, 2, 8, 0, 0, 0, loc), End: time.Date(2026, 12, 2, 9, 40, 0, 0, loc)}
	opts := Options{Name: "t", Now: fixedNow()}
	a := Build([]Event{ev}, opts)
	b := Build([]Event{ev}, opts)
	if a != b {
		t.Fatalf("同一输入两次构建结果不同")
	}
	if !strings.Contains(a, "DTSTAMP:20261202T093000Z\r\n") {
		t.Fatalf("DTSTAMP 应为固定 Now 的 UTC 形式：%q", a)
	}
}

// ---------- 时区：本地时间 → UTC ----------

func TestBuildConvertsToUTC(t *testing.T) {
	loc := shanghai(t)
	start := time.Date(2026, 12, 2, 8, 0, 0, 0, loc) // 08:00+08:00 = 00:00Z
	end := time.Date(2026, 12, 2, 9, 40, 0, 0, loc)  // 09:40+08:00 = 01:40Z
	text := Build([]Event{{UID: "c1", Summary: "课", Start: start, End: end}}, Options{Now: fixedNow()})
	if !strings.Contains(text, "DTSTART:20261202T000000Z\r\n") {
		t.Fatalf("DTSTART 必须换算成 UTC：%q", text)
	}
	if !strings.Contains(text, "DTEND:20261202T014000Z\r\n") {
		t.Fatalf("DTEND 必须换算成 UTC：%q", text)
	}
}

// ---------- 跨天 ----------

func TestBuildCrossDayEvent(t *testing.T) {
	loc := shanghai(t)
	start := time.Date(2026, 12, 2, 23, 0, 0, 0, loc)
	end := time.Date(2026, 12, 3, 1, 0, 0, 0, loc)
	text := Build([]Event{{UID: "night", Summary: "夜间任务", Start: start, End: end}}, Options{Now: fixedNow()})
	if !strings.Contains(text, "DTSTART:20261202T150000Z\r\n") {
		t.Fatalf("跨天事件 DTSTART 不对：%q", text)
	}
	// 次日 01:00+08:00 = 前一天 17:00Z —— 日期仍是 12-02，这是 UTC 换算正确的标志
	if !strings.Contains(text, "DTEND:20261202T170000Z\r\n") {
		t.Fatalf("跨天事件 DTEND 不对：%q", text)
	}
}

// ---------- 非法事件跳过 ----------

func TestBuildSkipsInvalidEvents(t *testing.T) {
	loc := shanghai(t)
	valid := Event{UID: "ok", Summary: "合法", Start: time.Date(2026, 12, 2, 8, 0, 0, 0, loc), End: time.Date(2026, 12, 2, 9, 0, 0, 0, loc)}
	events := []Event{
		{UID: "", Summary: "缺 UID", Start: valid.Start, End: valid.End},
		{UID: "empty", Summary: "空时间"},
		{UID: "reverse", Summary: "倒挂", Start: valid.End, End: valid.Start},
		{UID: "same", Summary: "零长度", Start: valid.Start, End: valid.Start},
		valid,
	}
	text := Build(events, Options{Now: fixedNow()})
	if got := strings.Count(text, "BEGIN:VEVENT"); got != 1 {
		t.Fatalf("只应输出 1 个合法事件，实际 %d：%q", got, text)
	}
	if !strings.Contains(text, "SUMMARY:合法") {
		t.Fatalf("合法事件丢了：%q", text)
	}
	// UID 里的换行必须清掉，否则会破坏行结构
	text = Build([]Event{{UID: "bad\r\nUID", Summary: "x", Start: valid.Start, End: valid.End}}, Options{Now: fixedNow()})
	if strings.Contains(text, "UID:bad\r\nUID") {
		t.Fatalf("UID 换行没清掉：%q", text)
	}
}

// ---------- 事件字段：STATUS / TRANSP / CATEGORIES / DESCRIPTION ----------

func TestBuildEventFields(t *testing.T) {
	loc := shanghai(t)
	start := time.Date(2026, 12, 2, 8, 0, 0, 0, loc)
	end := time.Date(2026, 12, 2, 9, 0, 0, 0, loc)
	text := Build([]Event{{
		UID:         "task-1",
		Summary:     "建议：每日一龙, 8:00; 开始",
		Description: "第 1 行\n第 2 行",
		Location:    "家",
		Start:       start,
		End:         end,
		Status:      "tentative",
		Categories:  []string{"建议", "排期"},
		Transparent: true,
	}}, Options{Now: fixedNow()})
	lines := logicalLines(text)
	for _, want := range []string{
		"UID:task-1",
		`SUMMARY:建议：每日一龙\, 8:00\; 开始`,
		`DESCRIPTION:第 1 行\n第 2 行`,
		"LOCATION:家",
		"STATUS:TENTATIVE",
		`CATEGORIES:建议,排期`,
		"TRANSP:TRANSPARENT",
	} {
		if !hasLine(lines, want) {
			t.Errorf("缺事件行 %q；实际：%v", want, lines)
		}
	}
}

// 未知 STATUS 不输出（订阅端不认识的自定义 STATUS 会被忽略，不如不写）。
func TestBuildUnknownStatusOmitted(t *testing.T) {
	loc := shanghai(t)
	text := Build([]Event{{UID: "u", Summary: "x", Status: "WEIRD",
		Start: time.Date(2026, 12, 2, 8, 0, 0, 0, loc), End: time.Date(2026, 12, 2, 9, 0, 0, 0, loc)}}, Options{Now: fixedNow()})
	if strings.Contains(text, "STATUS:WEIRD") {
		t.Fatalf("未知 STATUS 不该输出：%q", text)
	}
}

// ---------- 折行与转义叠加：超长中文标题仍能无损还原 ----------

func TestBuildLongChineseSummaryRoundTrips(t *testing.T) {
	loc := shanghai(t)
	title := strings.Repeat("高等代数与自动排期建议；含,特殊\\字符", 6)
	text := Build([]Event{{UID: "long", Summary: title,
		Start: time.Date(2026, 12, 2, 8, 0, 0, 0, loc), End: time.Date(2026, 12, 2, 9, 0, 0, 0, loc)}}, Options{Now: fixedNow()})
	lines := logicalLines(text)
	want := "SUMMARY:" + EscapeText(title)
	if !hasLine(lines, want) {
		t.Fatalf("超长标题折行后无法还原")
	}
	for _, l := range strings.Split(text, "\r\n") {
		if len(l) > LineMaxOctets {
			t.Fatalf("有行超过 75 octets：%q", l)
		}
	}
}

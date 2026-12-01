package timetable

import (
	"fmt"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 断言小工具 ----------

// mustParse 断言 Parse 没返回整份文件级错误。
func mustParse(t *testing.T, filename string, data []byte) ([]core.Block, []RowError) {
	t.Helper()
	blocks, errs, err := Parse(filename, data)
	if err != nil {
		t.Fatalf("Parse(%q) 整份失败：%v", filename, err)
	}
	return blocks, errs
}

// checkBlock 断言一个块的字段（ID/Weeks/Color 另外断言）。
func checkBlock(t *testing.T, b core.Block, label string, days []int, start, end string) {
	t.Helper()
	if b.Label != label {
		t.Fatalf("label=%q，期望 %q", b.Label, label)
	}
	if fmt.Sprint(b.Days) != fmt.Sprint(days) {
		t.Fatalf("days=%v，期望 %v", b.Days, days)
	}
	if b.Start != start || b.End != end {
		t.Fatalf("时间=%s-%s，期望 %s-%s", b.Start, b.End, start, end)
	}
	if b.Policy != core.PolicyFree {
		t.Fatalf("Policy 应为 free：%q", b.Policy)
	}
	if b.Source != "import" {
		t.Fatalf("Source 应为 import：%q", b.Source)
	}
	if b.ID != "" {
		t.Fatalf("解析层不该生成 ID（由调用方生成）：%q", b.ID)
	}
}

// ---------- CSV ----------

// 正常用例：表头别名 + 分号分隔星期 + 中英文混排 + 周次/颜色。
func TestParseCSVNormal(t *testing.T) {
	csv := "\uFEFF名称,星期,开始,结束,起始周,结束周,颜色\n" +
		"高等数学,1;3;5,08:00,09:40,1,16,#4F7CFF\n" +
		"大学英语,周二,14:00,15:40,,\n"
	blocks, errs := mustParse(t, "课表.csv", []byte(csv))
	if len(errs) != 0 {
		t.Fatalf("不该有错误行：%v", errs)
	}
	if len(blocks) != 2 {
		t.Fatalf("应解析出 2 块，实际 %d", len(blocks))
	}
	checkBlock(t, blocks[0], "高等数学", []int{1, 3, 5}, "08:00", "09:40")
	if got := blocks[0].Weeks.Spec; got != "1-16" {
		t.Fatalf("周次应为 1-16，实际 %q", got)
	}
	if blocks[0].Color != "#4f7cff" {
		t.Fatalf("颜色应归一成小写 #4f7cff，实际 %q", blocks[0].Color)
	}
	checkBlock(t, blocks[1], "大学英语", []int{2}, "14:00", "15:40")
	if !blocks[1].Weeks.IsEmpty() {
		t.Fatalf("没填周次时应留空，实际 %+v", blocks[1].Weeks)
	}
}

// 坏行用例：有一行缺开始时间 → 跳过该行、其它行照常导入，行号对得上。
func TestParseCSVBadRowMissingStart(t *testing.T) {
	csv := "名称,星期,开始,结束\n" +
		"高等数学,1,08:00,09:40\n" +
		"大学英语,2,,15:40\n"
	blocks, errs := mustParse(t, "课表.csv", []byte(csv))
	if len(blocks) != 1 {
		t.Fatalf("应只导入 1 块，实际 %d", len(blocks))
	}
	if len(errs) != 1 {
		t.Fatalf("应有 1 条错误行，实际 %v", errs)
	}
	if errs[0].Row != 3 {
		t.Fatalf("错误行号应为 3（含表头），实际 %d", errs[0].Row)
	}
	if !strings.Contains(errs[0].Msg, "开始时间") {
		t.Fatalf("错误文案应提到开始时间：%q", errs[0].Msg)
	}
}

// 缺必需列是整份文件级错误，不能当成「0 块」静默通过。
func TestParseCSVMissingHeaderColumn(t *testing.T) {
	csv := "名称,星期,开始\n高等数学,1,08:00\n"
	if _, _, err := Parse("课表.csv", []byte(csv)); err == nil ||
		!strings.Contains(err.Error(), "结束") {
		t.Fatalf("缺「结束」列应返回文件级错误，实际 %v", err)
	}
}

// ---------- TSV ----------

func TestParseTSVNormal(t *testing.T) {
	tsv := "课程\t星期\t开始\t结束\n" +
		"线性代数\t1 3\t10:00\t11:40\n"
	blocks, errs := mustParse(t, "课表.tsv", []byte(tsv))
	if len(errs) != 0 || len(blocks) != 1 {
		t.Fatalf("TSV 正常用例不对：blocks=%d errs=%v", len(blocks), errs)
	}
	checkBlock(t, blocks[0], "线性代数", []int{1, 3}, "10:00", "11:40")
}

// 坏行用例：25:00 不是合法时间。
func TestParseTSVBadTime(t *testing.T) {
	tsv := "名称\t星期\t开始\t结束\n" +
		"线性代数\t1\t25:00\t11:40\n"
	blocks, errs := mustParse(t, "课表.tsv", []byte(tsv))
	if len(blocks) != 0 {
		t.Fatalf("时间非法不该出块，实际 %d", len(blocks))
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Msg, "开始时间") {
		t.Fatalf("应报 1 条开始时间错误，实际 %v", errs)
	}
}

// ---------- JSON ----------

func TestParseJSONNormal(t *testing.T) {
	doc := `[
		{"名称":"高数","days":[1,3],"start":"08:00","end":"09:40"},
		{"title":"英语","weekday":"Mon","begin":"14:00","end":"15:40","weeks":"1-16","color":"#FFAA00"}
	]`
	blocks, errs := mustParse(t, "课表.json", []byte(doc))
	if len(errs) != 0 || len(blocks) != 2 {
		t.Fatalf("JSON 正常用例不对：blocks=%d errs=%v", len(blocks), errs)
	}
	checkBlock(t, blocks[0], "高数", []int{1, 3}, "08:00", "09:40")
	checkBlock(t, blocks[1], "英语", []int{1}, "14:00", "15:40")
	if got := blocks[1].Weeks.Spec; got != "1-16" {
		t.Fatalf("weeks 应为 1-16，实际 %q", got)
	}
	if blocks[1].Color != "#ffaa00" {
		t.Fatalf("颜色应归一成小写，实际 %q", blocks[1].Color)
	}
}

// 坏行用例：days 写成对象（类型错）→ 只坏这一行。
func TestParseJSONBadType(t *testing.T) {
	doc := `[
		{"name":"高数","days":{"mon":1},"start":"08:00","end":"09:40"},
		{"name":"英语","days":[2],"start":"14:00","end":"15:40"}
	]`
	blocks, errs := mustParse(t, "课表.json", []byte(doc))
	if len(blocks) != 1 {
		t.Fatalf("应只导入 1 块，实际 %d", len(blocks))
	}
	if len(errs) != 1 || errs[0].Row != 1 {
		t.Fatalf("第 1 行应报类型错误，实际 %v", errs)
	}
	if !strings.Contains(errs[0].Msg, "类型不对") {
		t.Fatalf("错误文案应说明类型不对：%q", errs[0].Msg)
	}
}

// {"blocks": [...]} 包装形态也要认。
func TestParseJSONWrappedObject(t *testing.T) {
	doc := `{"blocks":[{"label":"体育","days":5,"start":"16:00","end":"17:40"}]}`
	blocks, errs := mustParse(t, "课表.json", []byte(doc))
	if len(errs) != 0 || len(blocks) != 1 {
		t.Fatalf("包装对象应能解析：blocks=%d errs=%v", len(blocks), errs)
	}
	checkBlock(t, blocks[0], "体育", []int{5}, "16:00", "17:40")
}

// ---------- ICS ----------

func TestParseICSNormal(t *testing.T) {
	ics := "BEGIN:VCALENDAR\r\n" +
		"VERSION:2.0\r\n" +
		"BEGIN:VEVENT\r\n" +
		"SUMMARY:高等数学\\, 上\r\n" +
		"DTSTART;TZID=Asia/Shanghai:20260901T080000\r\n" +
		"DTEND;TZID=Asia/Shanghai:20260901T094000\r\n" +
		"RRULE:FREQ=WEEKLY;BYDAY=MO,WE\r\n" +
		"END:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
	blocks, errs := mustParse(t, "课表.ics", []byte(ics))
	if len(errs) != 0 || len(blocks) != 1 {
		t.Fatalf("ICS 正常用例不对：blocks=%d errs=%v", len(blocks), errs)
	}
	checkBlock(t, blocks[0], "高等数学, 上", []int{1, 3}, "08:00", "09:40")
}

// 坏行用例：DTSTART/DTEND 跨午夜 → 报错误行跳过。
func TestParseICSCrossMidnight(t *testing.T) {
	ics := "BEGIN:VCALENDAR\n" +
		"BEGIN:VEVENT\n" +
		"SUMMARY:夜课\n" +
		"DTSTART:20260901T230000\n" +
		"DTEND:20260902T003000\n" +
		"END:VEVENT\n" +
		"END:VCALENDAR\n"
	blocks, errs := mustParse(t, "课表.ics", []byte(ics))
	if len(blocks) != 0 {
		t.Fatalf("跨午夜不该出块，实际 %d", len(blocks))
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Msg, "跨午夜") {
		t.Fatalf("应报跨午夜错误，实际 %v", errs)
	}
}

// 没有 RRULE 时用 DTSTART 的星期几；DURATION 兜底 DTEND。
func TestParseICSFallbackWeekdayAndDuration(t *testing.T) {
	ics := "BEGIN:VCALENDAR\n" +
		"BEGIN:VEVENT\n" +
		"SUMMARY:单次讲座\n" +
		"DTSTART:20260903T140000\n" + // 2026-09-03 是周四
		"DURATION:PT1H30M\n" +
		"END:VEVENT\n" +
		"END:VCALENDAR\n"
	blocks, errs := mustParse(t, "课表.ics", []byte(ics))
	if len(errs) != 0 || len(blocks) != 1 {
		t.Fatalf("DURATION 兜底失败：blocks=%d errs=%v", len(blocks), errs)
	}
	checkBlock(t, blocks[0], "单次讲座", []int{4}, "14:00", "15:30")
}

// ---------- XLSX ----------

// newXLSX 用 excelize 现场生成一个工作表（第一张）并返回字节。
func newXLSX(t *testing.T, rows [][]any) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	sheet := f.GetSheetName(0)
	for i, row := range rows {
		cell, err := excelize.CoordinatesToCellName(1, i+1)
		if err != nil {
			t.Fatalf("算单元格失败：%v", err)
		}
		if err := f.SetSheetRow(sheet, cell, &row); err != nil {
			t.Fatalf("写单元格失败：%v", err)
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("生成 XLSX 失败：%v", err)
	}
	return buf.Bytes()
}

func TestParseXLSXNormal(t *testing.T) {
	// 第二行故意用 Excel 时间序列号（0.333333 = 08:00，0.402777… = 09:40），
	// 覆盖「xlsx 里时间是数字」的常见形态。
	rows := [][]any{
		{"名称", "星期", "开始", "结束"},
		{"高数", "1,3", "08:00", "09:40"},
		{"英语", "周二", 8.0 / 24.0, 580.0 / 1440.0},
	}
	blocks, errs := mustParse(t, "课表.xlsx", newXLSX(t, rows))
	if len(errs) != 0 {
		t.Fatalf("不该有错误行：%v", errs)
	}
	if len(blocks) != 2 {
		t.Fatalf("应解析出 2 块，实际 %d", len(blocks))
	}
	checkBlock(t, blocks[0], "高数", []int{1, 3}, "08:00", "09:40")
	checkBlock(t, blocks[1], "英语", []int{2}, "08:00", "09:40")
}

// 坏行用例：结束早于开始。
func TestParseXLSXBadRow(t *testing.T) {
	rows := [][]any{
		{"名称", "星期", "开始", "结束"},
		{"高数", "1", "09:00", "08:00"},
		{"英语", "2", "14:00", "15:40"},
	}
	blocks, errs := mustParse(t, "课表.xlsx", newXLSX(t, rows))
	if len(blocks) != 1 {
		t.Fatalf("应只导入 1 块，实际 %d", len(blocks))
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Msg, "结束时间必须晚于开始时间") {
		t.Fatalf("应报结束早于开始，实际 %v", errs)
	}
}

// ---------- 格式嗅探 / 上限 / 取值解析 ----------

// 未知扩展名按内容猜格式。
func TestDetectFormatByContent(t *testing.T) {
	cases := []struct {
		name string
		data string
		want Format
	}{
		{"no-ext-json", `[{"name":"x","days":1,"start":"08:00","end":"09:00"}]`, FormatJSON},
		{"no-ext-ics", "BEGIN:VCALENDAR\nEND:VCALENDAR\n", FormatICS},
		{"no-ext-tsv", "名称\t星期\n", FormatTSV},
		{"no-ext-csv", "名称,星期\n", FormatCSV},
		{"ext-csv", "a,b", FormatCSV}, // 扩展名优先，内容再像 JSON 也不改判
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filename := ""
			if strings.HasPrefix(tc.name, "ext-csv") {
				filename = "x.csv"
			}
			if got := detectFormat(filename, []byte(tc.data)); got != tc.want {
				t.Fatalf("detectFormat=%q，期望 %q", got, tc.want)
			}
		})
	}
}

// 单文件超过 1000 块：保留前 1000，多出来的报一次错。
func TestParseCSVMaxBlocks(t *testing.T) {
	var b strings.Builder
	b.WriteString("名称,星期,开始,结束\n")
	for i := 0; i < MaxBlocks+5; i++ {
		fmt.Fprintf(&b, "课程%d,1,08:00,09:40\n", i)
	}
	blocks, errs := mustParse(t, "课表.csv", []byte(b.String()))
	if len(blocks) != MaxBlocks {
		t.Fatalf("应截断到 %d 块，实际 %d", MaxBlocks, len(blocks))
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Msg, "上限") {
		t.Fatalf("应有 1 条上限错误，实际 %v", errs)
	}
}

// 星期/时间的兼容写法矩阵（「尽量兼容」的核心在这里）。
func TestParseDaysVariants(t *testing.T) {
	cases := []struct {
		in   string
		want []int
	}{
		{"1,3,5", []int{1, 3, 5}},
		{"1 3 5", []int{1, 3, 5}},
		{"一,三,五", []int{1, 3, 5}},
		{"周一;周三", []int{1, 3}},
		{"星期一、星期三", []int{1, 3}},
		{"Mon,Wed", []int{1, 3}},
		{"Sunday", []int{7}},
		{"1-5", []int{1, 2, 3, 4, 5}},
		{"周一至周五", []int{1, 2, 3, 4, 5}},
		{"５", []int{5}}, // 全角数字
	}
	for _, tc := range cases {
		got, err := parseDays(tc.in)
		if err != nil {
			t.Fatalf("parseDays(%q) 失败：%v", tc.in, err)
		}
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Fatalf("parseDays(%q)=%v，期望 %v", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"", "8", "周八", "abc"} {
		if _, err := parseDays(bad); err == nil {
			t.Fatalf("parseDays(%q) 应该报错", bad)
		}
	}
}

func TestParseClockValueVariants(t *testing.T) {
	cases := []struct {
		in     string
		allow  bool
		mins   int
		pretty string
	}{
		{"08:00", false, 480, "08:00"},
		{"8:5", false, 485, "08:05"},
		{"09:40:30", false, 580, "09:40"},
		{"11:30 AM", false, 690, "11:30"},
		{"11:30 PM", false, 1410, "23:30"},
		{"0.458333", false, 660, "11:00"}, // Excel 时间序列号
		{"24:00", true, 1440, "24:00"},
	}
	for _, tc := range cases {
		mins, pretty, err := parseClockValue(tc.in, tc.allow)
		if err != nil {
			t.Fatalf("parseClockValue(%q) 失败：%v", tc.in, err)
		}
		if mins != tc.mins || pretty != tc.pretty {
			t.Fatalf("parseClockValue(%q)=%d/%s，期望 %d/%s", tc.in, mins, pretty, tc.mins, tc.pretty)
		}
	}
	// 开始时间不允许 24:00；非法值必须报错（不能静默变 0:00）。
	for _, bad := range []string{"24:00", "25:00", "abc", "12", "0.5x"} {
		if _, _, err := parseClockValue(bad, false); err == nil {
			t.Fatalf("parseClockValue(%q) 应该报错", bad)
		}
	}
}

// 空文件与不可识别内容要返回整份文件级错误，而不是「0 块」。
func TestParseEmptyAndGarbage(t *testing.T) {
	if _, _, err := Parse("x.csv", []byte("  \n\t ")); err == nil {
		t.Fatal("空文件应报错")
	}
	if _, _, err := Parse("x.csv", []byte("只有一行没有表头")); err == nil {
		t.Fatal("缺表头应报整份文件级错误")
	}
}

// ---------- 模板自洽 ----------

// 模板必须能被自己的解析器读回来（表头就是别名表里的列名，示例行必须合法）：
// 否则「下载模板 → 填 → 导入」这条闭环会在第一步就失败。
func TestTemplateRoundTrip(t *testing.T) {
	for _, format := range []string{"csv", "xlsx"} {
		t.Run(format, func(t *testing.T) {
			file, err := Template(format)
			if err != nil {
				t.Fatalf("生成 %s 模板失败：%v", format, err)
			}
			blocks, errs, err := Parse(file.Filename, file.Data)
			if err != nil {
				t.Fatalf("%s 模板自己解析不了：%v", format, err)
			}
			if len(errs) != 0 {
				t.Fatalf("%s 模板有坏行：%v", format, errs)
			}
			// 表头 + 2 行示例
			if len(blocks) != 2 {
				t.Fatalf("%s 模板应有 2 行示例，实际 %d 块", format, len(blocks))
			}
			checkBlock(t, blocks[0], "高等数学", []int{1, 3, 5}, "08:00", "09:40")
		})
	}
	if _, err := Template("pdf"); err == nil {
		t.Fatal("不支持的模板格式应报错")
	}
}
